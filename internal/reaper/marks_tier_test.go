// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

//go:build tiers

// Pass 11 against a real Postgres. What it proves is what a fake cannot: that
// a link, a restore and a second reconciler wait for the object being
// settled, or the pass for them, and that the bucket ends saying what the
// rows say whichever of the two was first.
//
// The bucket is the one in memory. The MinIO of the stack holds no object
// ACLs, so the mark a case is about would never be on it.
package reaper

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// marksRun is one installation over Postgres and a bucket with object ACLs.
type marksRun struct {
	*tierRun
	memory *blob.Memory
	acl    *aclBucket
}

func marksTier(t *testing.T, over func(*Options)) *marksRun {
	t.Helper()
	url := os.Getenv("E2E_DATABASE_URL")
	if url == "" {
		t.Skip("set E2E_DATABASE_URL and E2E_S3_ENDPOINT (make up)")
	}
	run := &marksRun{tierRun: &tierRun{now: time.Now(), prefix: aPrefix}, memory: blob.NewMemory()}
	run.acl = &aclBucket{Store: run.memory}
	run.db, run.bucket = tierDatabase(t, url), run.acl
	o := Options{
		DB: run.db, Bucket: run.bucket, Prefix: run.prefix, TrashRetention: 720 * time.Hour,
		Now: func() time.Time { return run.now },
		Log: slog.New(slog.DiscardHandler),
	}
	if over != nil {
		over(&o)
	}
	r, err := New(o)
	if err != nil {
		t.Fatal(err)
	}
	run.Reconciler = r
	return run
}

// marked puts one queued object in the bucket, with or without the ACL.
func (r *marksRun) marked(t *testing.T, public bool) object.ID {
	t.Helper()
	id := object.NewID()
	r.stamp(t, r.put(t, id), public)
	if _, err := r.db.Querier().Exec(t.Context(), `INSERT INTO unsettled_marks (object) VALUES ($1)`, id); err != nil {
		t.Fatal(err)
	}
	return id
}

// stamp sets one key's ACL the way a request does, past the pass's bucket.
func (r *marksRun) stamp(t *testing.T, key string, public bool) {
	t.Helper()
	if err := r.memory.SetPublic(t.Context(), key, public); err != nil {
		t.Error(err)
	}
}

// at writes a live row naming the object, marked public or not.
func (r *marksRun) at(t *testing.T, path string, id object.ID, public bool) {
	t.Helper()
	r.row(t, path, id, 9)
	if _, err := store.NewShares().MarkPublic(t.Context(), r.db.Querier(), tierSpace, path, public); err != nil {
		t.Fatal(err)
	}
}

// superseded writes a version row naming the object.
func (r *marksRun) superseded(t *testing.T, path string, id object.ID) {
	t.Helper()
	if _, err := r.db.Querier().Exec(t.Context(), `
		INSERT INTO file_versions (owner, path, version_no, object_id, size_bytes, checksum, created_by)
		VALUES ($1, $2, 1, $3, 9, $4, $1)`, tierSpace, path, id, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
}

// linked writes one public link on a path, with the expiry it has.
func (r *marksRun) linked(t *testing.T, path string, expires *time.Time) {
	t.Helper()
	if _, err := store.NewShares().Create(t.Context(), r.db.Querier(), store.Grant{
		Owner: tierSpace, PathPrefix: path, GranteeKind: store.GranteePublic, Permission: "read",
		Token: string(object.NewID()), CreatedBy: tierSpace, ExpiresAt: expires,
	}); err != nil {
		t.Fatal(err)
	}
}

// public reports whether the bucket serves the object without a token.
func (r *marksRun) public(id object.ID) bool { return r.memory.Public(id.Key(r.prefix)) }

// queue is how many objects are left in the queue.
func (r *marksRun) queue(t *testing.T) int {
	t.Helper()
	n, err := count(t.Context(), r.db.Querier(), `SELECT count(*) FROM unsettled_marks`)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// relink is what a public link made on a path, or the last one taken back,
// does to it: the row is held and marked in one transaction, and the bucket
// is stamped once that has committed.
func (r *marksRun) relink(ctx context.Context, path string, public bool, held func()) error {
	var f store.File
	err := r.db.Tx(ctx, func(q store.Querier) error {
		shares := store.NewShares()
		if _, err := shares.Hold(ctx, q, tierSpace, path); err != nil {
			return err
		}
		var err error
		f, err = shares.MarkPublic(ctx, q, tierSpace, path, public)
		if held != nil {
			held()
		}
		return err
	})
	if err != nil {
		return err
	}
	return r.memory.SetPublic(ctx, f.ObjectID.Key(r.prefix), public)
}

// waits starts one thing while another holds a row, and reports a failure
// unless it is still waiting a moment later. The answer is what it returned
// once it could go on.
func waits(t *testing.T, what string, run func() error) (answer func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- run() }()
	select {
	case err := <-done:
		t.Errorf("%s did not wait", what)
		done <- err
	case <-time.After(300 * time.Millisecond):
	}
	return func() error { return <-done }
}

// TestStoreTheQueueSettlesEveryMark: an object is public when a live, public
// path names it and at no other time. The object of a path whose last public
// link has expired waits for the pass that clears the path.
func TestStoreTheQueueSettlesEveryMark(t *testing.T) {
	r := marksTier(t, nil)
	past, later := time.Now().Add(-time.Hour), time.Now().Add(time.Hour)
	want := map[object.ID]bool{}

	version, current := r.marked(t, true), r.marked(t, false)
	r.at(t, "files/overwritten", current, true)
	r.superseded(t, "files/overwritten", version)
	want[version], want[current] = false, true

	both := r.marked(t, true)
	r.at(t, "files/both", both, true)
	r.superseded(t, "files/both", both)
	want[both] = true

	private := r.marked(t, true)
	r.at(t, "files/private", private, false)
	want[private] = false

	relinked, forever := r.marked(t, false), r.marked(t, false)
	r.at(t, "files/relinked", relinked, true)
	r.linked(t, "files/relinked", &past)
	r.linked(t, "files/relinked", &later)
	r.at(t, "files/forever", forever, true)
	r.linked(t, "files/forever", &past)
	r.linked(t, "files/forever", nil)
	want[relinked], want[forever] = true, true

	lapsed := r.marked(t, false)
	r.at(t, "files/lapsed", lapsed, true)
	r.linked(t, "files/lapsed", &past)
	want[lapsed] = false

	f := r.sweep(t)
	if f.Count(KindUnsettledMark, Found) != 7 || f.Count(KindUnsettledMark, Repaired) != 6 || f.Count(KindUnsettledMark, Deferred) != 1 {
		t.Errorf("the run reported %v", f.Rows())
	}
	for id, public := range want {
		if got := r.public(id); got != public {
			t.Errorf("the ACL of %s is %v, want %v", id, got, public)
		}
	}

	if _, err := store.NewShares().MarkPublic(t.Context(), r.db.Querier(), tierSpace, "files/lapsed", false); err != nil {
		t.Fatal(err)
	}
	if f := r.sweep(t); f.Count(KindUnsettledMark, Repaired) != 1 || r.queue(t) != 0 {
		t.Errorf("the run after the link was cleared reported %v", f.Rows())
	}
	if f := r.sweep(t); f.Total(KindUnsettledMark) != 0 {
		t.Errorf("a run over an empty queue reported %v", f.Rows())
	}
}

// TestStoreAnObjectInTheTrashWaitsForItsPath: the mark of an object a public
// path in the trash names stays as it is, and is settled once the path is
// restored or gone.
func TestStoreAnObjectInTheTrashWaitsForItsPath(t *testing.T) {
	r := marksTier(t, nil)
	files := store.NewFiles()
	restored, purged := r.marked(t, false), r.marked(t, true)
	r.at(t, "files/restored", restored, true)
	r.at(t, "files/purged", purged, true)
	for _, path := range []string{"files/restored", "files/purged"} {
		if ok, err := files.SoftDelete(t.Context(), r.db.Querier(), tierSpace, path); err != nil || !ok {
			t.Fatalf("trash %s: %v, %v", path, ok, err)
		}
	}
	if f := r.sweep(t); f.Count(KindUnsettledMark, Deferred) != 2 || r.acl.calls.Load() != 0 {
		t.Errorf("the run reported %v after %d bucket calls", f.Rows(), r.acl.calls.Load())
	}

	if ok, err := files.Restore(t.Context(), r.db.Querier(), tierSpace, "files/restored", time.Now().Add(-time.Hour)); err != nil || !ok {
		t.Fatalf("restore: %v, %v", ok, err)
	}
	if _, _, err := files.HardDelete(t.Context(), r.db.Querier(), tierSpace, "files/purged"); err != nil {
		t.Fatal(err)
	}
	if f := r.sweep(t); f.Count(KindUnsettledMark, Repaired) != 2 || r.queue(t) != 0 {
		t.Errorf("the run after it reported %v", f.Rows())
	}
	if !r.public(restored) || r.public(purged) {
		t.Errorf("the restored object's ACL is %v and the purged one's %v", r.public(restored), r.public(purged))
	}
}

// TestStoreALinkWaitsForTheObjectBeingSettled: a link made or taken back
// while the pass sets an object's ACL waits until it has, so the link's own
// change to the bucket is the last.
func TestStoreALinkWaitsForTheObjectBeingSettled(t *testing.T) {
	for name, public := range map[string]bool{"made": true, "taken back": false} {
		t.Run(name, func(t *testing.T) {
			r := marksTier(t, nil)
			id := r.marked(t, public)
			r.at(t, "files/q3.pdf", id, !public)
			var answer func() error
			r.acl.before = func(string, bool) {
				r.acl.before = nil
				answer = waits(t, "the link", func() error { return r.relink(t.Context(), "files/q3.pdf", public, nil) })
			}
			f := r.sweep(t)
			if err := answer(); err != nil {
				t.Fatal(err)
			}
			if got := r.public(id); got != public || f.Count(KindUnsettledMark, Repaired) != 1 || r.queue(t) != 0 {
				t.Errorf("the ACL is %v and the run reported %v", got, f.Rows())
			}
		})
	}
}

// TestStoreTheRunWaitsForALinkBeingMadeOrTakenBack is the other order: the
// link has the row, so the pass waits and settles by what the link wrote.
func TestStoreTheRunWaitsForALinkBeingMadeOrTakenBack(t *testing.T) {
	for name, public := range map[string]bool{"made": true, "taken back": false} {
		t.Run(name, func(t *testing.T) {
			r := marksTier(t, nil)
			id := r.marked(t, !public)
			r.at(t, "files/q3.pdf", id, !public)
			var asked bool
			r.acl.before = func(_ string, on bool) { asked = on }
			var answer func() error
			if err := r.relink(t.Context(), "files/q3.pdf", public, func() {
				answer = waits(t, "the run", func() error {
					_, err := r.Run(t.Context())
					return err
				})
			}); err != nil {
				t.Fatal(err)
			}
			if err := answer(); err != nil {
				t.Fatal(err)
			}
			if asked != public || r.public(id) != public || r.queue(t) != 0 {
				t.Errorf("the run set the ACL to %v and it is %v, want %v", asked, r.public(id), public)
			}
		})
	}
}

// TestStoreAnObjectBeingRestoredIsLeftForTheNextRun: a version is becoming
// current while the pass reads what names it. The pass waits for the restore,
// finds the object on a row it does not hold, and leaves it to the next run,
// which marks it for the public path that names it now.
func TestStoreAnObjectBeingRestoredIsLeftForTheNextRun(t *testing.T) {
	const path = "files/q3.pdf"
	r := marksTier(t, nil)
	earlier, current := r.marked(t, false), object.NewID()
	r.put(t, current)
	r.at(t, path, current, true)
	r.superseded(t, path, earlier)

	files, versions := store.NewFiles(), store.NewVersions()
	var answer func() error
	err := r.db.Tx(t.Context(), func(q store.Querier) error {
		row, err := files.GetForUpdate(t.Context(), q, tierSpace, path)
		if err != nil {
			return err
		}
		if _, err := versions.Capture(t.Context(), q, tierSpace, path, ""); err != nil {
			return err
		}
		row.ObjectID = earlier
		if err := files.Upsert(t.Context(), q, row); err != nil {
			return err
		}
		if _, _, err := versions.Delete(t.Context(), q, tierSpace, path, 1); err != nil {
			return err
		}
		answer = waits(t, "the run", func() error {
			_, err := r.Run(t.Context())
			return err
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := answer(); err != nil {
		t.Fatal(err)
	}
	if r.acl.calls.Load() != 0 || r.queue(t) != 1 {
		t.Errorf("the run made %d bucket calls and left %d objects", r.acl.calls.Load(), r.queue(t))
	}
	if f := r.sweep(t); f.Count(KindUnsettledMark, Repaired) != 1 || !r.public(earlier) {
		t.Errorf("the next run reported %v and the ACL is %v", f.Rows(), r.public(earlier))
	}
}

// TestStoreTwoRunsShareTheQueue: two reconcilers at once settle every object
// once between them, and neither waits for or fails on the other.
func TestStoreTwoRunsShareTheQueue(t *testing.T) {
	r := marksTier(t, nil)
	const objects = 40
	for range objects {
		r.marked(t, true)
	}
	settled := make(chan int, 2)
	for range 2 {
		go func() {
			f, err := r.Run(t.Context())
			if err != nil {
				t.Error(err)
			}
			settled <- f.Count(KindUnsettledMark, Repaired)
		}()
	}
	if got := <-settled + <-settled; got != objects || r.acl.calls.Load() != objects || r.queue(t) != 0 {
		t.Errorf("two runs settled %d objects with %d bucket calls and left %d", got, r.acl.calls.Load(), r.queue(t))
	}
}

// TestStoreARefusedMarkStaysQueued: a bucket that refuses changes nothing
// and does not fail the run, and the object goes behind the ones not tried.
func TestStoreARefusedMarkStaysQueued(t *testing.T) {
	r := marksTier(t, nil)
	id := r.marked(t, true)
	r.acl.refuse = errors.New("the bucket is not answering")
	if f := r.sweep(t); f.Count(KindUnsettledMark, Repaired) != 0 || f.Count(KindUnsettledMark, Deferred) != 1 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if !r.public(id) || r.queue(t) != 1 {
		t.Errorf("the ACL is %v and the queue holds %d", r.public(id), r.queue(t))
	}

	r.acl.refuse = nil
	next := r.marked(t, true)
	var order []string
	r.acl.before = func(key string, _ bool) { order = append(order, key) }
	if f := r.sweep(t); f.Count(KindUnsettledMark, Repaired) != 2 || r.public(id) || r.public(next) {
		t.Errorf("the run the bucket answered reported %v", f.Rows())
	}
	if len(order) != 2 || order[0] != next.Key(r.prefix) {
		t.Errorf("the objects were settled as %v, want the one not tried yet first", order)
	}
}

// TestStoreADryRunLeavesTheQueue: a dry run counts the queue and changes
// neither store.
func TestStoreADryRunLeavesTheQueue(t *testing.T) {
	r := marksTier(t, func(o *Options) { o.DryRun = true })
	id := r.marked(t, true)
	if f := r.sweep(t); f.Count(KindUnsettledMark, Found) != 1 || f.Total(KindUnsettledMark) != 1 {
		t.Errorf("the dry run reported %v", f.Rows())
	}
	if !r.public(id) || r.acl.calls.Load() != 0 || r.queue(t) != 1 {
		t.Error("the dry run settled an object")
	}
}

// TestStoreABucketWithoutObjectACLsEmptiesTheQueue runs against the MinIO of
// the stack, which holds none.
func TestStoreABucketWithoutObjectACLsEmptiesTheQueue(t *testing.T) {
	r := tier(t)
	for _, path := range []string{"files/one.pdf", "files/two.pdf"} {
		id := object.NewID()
		r.put(t, id)
		r.row(t, path, id, 9)
	}
	if _, err := r.db.Querier().Exec(t.Context(),
		`INSERT INTO unsettled_marks (object) SELECT object_id FROM files`); err != nil {
		t.Fatal(err)
	}
	if f := r.sweep(t); f.Count(KindUnsettledMark, Repaired) != 2 || f.Count(KindUnsettledMark, Deferred) != 0 {
		t.Errorf("the run reported %v", f.Rows())
	}
}
