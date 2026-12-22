// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package reaper

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/object"
)

// aclBucket is a store whose object ACLs a case refuses or lands something
// ahead of.
type aclBucket struct {
	blob.Store
	refuse error
	before func(key string, public bool)
	calls  atomic.Int32
}

func (b *aclBucket) SetPublic(ctx context.Context, key string, public bool) error {
	b.calls.Add(1)
	if before := b.before; before != nil {
		before(key, public)
	}
	if b.refuse != nil {
		return b.refuse
	}
	return b.Store.SetPublic(ctx, key, public)
}

// queued puts one object in the bucket and in the queue, with or without the
// ACL, and answers its id.
func (i *installation) queued(t *testing.T, public bool) object.ID {
	t.Helper()
	id := object.NewID()
	if err := i.memory.SetPublic(t.Context(), i.put(t, id), public); err != nil {
		t.Fatal(err)
	}
	i.world.unsettled = append(i.world.unsettled, id)
	return id
}

// TestPassElevenSettlesEveryMarkByTheRows: an object is public when a live,
// public path names it and at no other time, and a settled one leaves the
// queue.
func TestPassElevenSettlesEveryMarkByTheRows(t *testing.T) {
	i := an(t, nil)
	version, current, both, private := i.queued(t, true), i.queued(t, false), i.queued(t, true), i.queued(t, true)
	i.world.files = []fileRow{
		{owner: aSpace, path: "files/current", id: current, public: true},
		{owner: aSpace, path: "files/both", id: both, public: true},
		{owner: aSpace, path: "files/private", id: private},
	}
	i.world.versions = []fileRow{
		{owner: aSpace, path: "files/current", id: version},
		{owner: aSpace, path: "files/earlier", id: both},
	}
	// An object that is gone, from the rows and the bucket, has no mark.
	i.world.unsettled = append(i.world.unsettled, object.NewID())

	f := i.run(t)
	if f.Count(KindUnsettledMark, Found) != 5 || f.Count(KindUnsettledMark, Repaired) != 5 || f.Count(KindUnsettledMark, Deferred) != 0 {
		t.Errorf("the run reported %v", f.Rows())
	}
	for id, want := range map[object.ID]bool{version: false, current: true, both: true, private: false} {
		if got := i.memory.Public(id.Key(aPrefix)); got != want {
			t.Errorf("the ACL of %s is %v, want %v", id, got, want)
		}
	}
	if len(i.world.unsettled) != 0 {
		t.Errorf("the queue still holds %v", i.world.unsettled)
	}
	calls := i.bucket.Calls(blob.MethodSetPublic)
	if f := i.run(t); f.Total(KindUnsettledMark) != 0 || i.bucket.Calls(blob.MethodSetPublic) != calls {
		t.Errorf("a second run reported %v", f.Rows())
	}
}

// TestPassElevenLeavesWhatAnotherStepDecides: the mark of an object in the
// trash stays as it is until the path is restored or gone, an expired link's
// is pass 7's, and an object another reconciler holds is that one's.
func TestPassElevenLeavesWhatAnotherStepDecides(t *testing.T) {
	i := an(t, nil)
	trashed, lapsed, held := i.queued(t, true), i.queued(t, true), i.queued(t, true)
	i.world.files = []fileRow{
		{owner: aSpace, path: "files/trashed", id: trashed, public: true, deleted: &i.now},
		{owner: aSpace, path: "files/lapsed", id: lapsed, public: true},
		{owner: aSpace, path: "files/held", id: held},
	}
	i.world.lapsed, i.world.claimed = []string{"files/lapsed"}, []object.ID{held}

	f := i.run(t)
	if f.Count(KindUnsettledMark, Deferred) != 3 || f.Count(KindUnsettledMark, Repaired) != 0 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if got := i.bucket.Calls(blob.MethodSetPublic); got != 0 {
		t.Errorf("the run set %d marks", got)
	}

	// Restored, cleared and released, each is settled by what its row says.
	i.world.files[0].deleted, i.world.files[1].public = nil, false
	i.world.lapsed, i.world.claimed = nil, nil
	if f := i.run(t); f.Count(KindUnsettledMark, Repaired) != 3 {
		t.Errorf("the run after it reported %v", f.Rows())
	}
	for id, want := range map[object.ID]bool{trashed: true, lapsed: false, held: false} {
		if got := i.memory.Public(id.Key(aPrefix)); got != want {
			t.Errorf("the ACL of %s is %v, want %v", id, got, want)
		}
	}
}

// TestPassElevenKeepsWhatTheBucketRefuses: a refused object stays queued and
// goes behind the others, the run stops asking a bucket that refuses every
// call, and the next run that is answered settles them all.
func TestPassElevenKeepsWhatTheBucketRefuses(t *testing.T) {
	bucket := &aclBucket{refuse: errors.New("the bucket is not answering")}
	i := an(t, func(o *Options) { bucket.Store, o.Bucket = o.Bucket, bucket })
	for range markRefusals + 2 {
		i.queued(t, true)
	}
	first := slices.Clone(i.world.unsettled)

	f := i.run(t)
	if got := bucket.calls.Load(); got != markRefusals {
		t.Errorf("the run asked a bucket that refuses %d times, want %d", got, markRefusals)
	}
	if f.Count(KindUnsettledMark, Repaired) != 0 || f.Count(KindUnsettledMark, Deferred) != markRefusals+2 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if !strings.Contains(i.lines.String(), string(first[0])) {
		t.Errorf("the refusal reached no line: %q", i.lines)
	}
	if i.world.unsettled[0] != first[markRefusals] {
		t.Error("the refused objects are ahead of the ones not tried yet")
	}

	bucket.refuse = nil
	if f := i.run(t); f.Count(KindUnsettledMark, Repaired) != markRefusals+2 || len(i.world.unsettled) != 0 {
		t.Errorf("the run the bucket answered reported %v", f.Rows())
	}
}

// TestPassElevenHasNothingToSettleWithoutObjectACLs: a store that holds none
// empties the queue at the first object it says so for.
func TestPassElevenHasNothingToSettleWithoutObjectACLs(t *testing.T) {
	bucket := &aclBucket{refuse: fmt.Errorf("blob: set public: %w", blob.ErrNotSupported)}
	i := an(t, func(o *Options) { bucket.Store, o.Bucket = o.Bucket, bucket })
	for range 3 {
		i.queued(t, false)
	}
	f := i.run(t)
	if bucket.calls.Load() != 1 || f.Count(KindUnsettledMark, Repaired) != 3 || len(i.world.unsettled) != 0 {
		t.Errorf("after %d calls the run reported %v", bucket.calls.Load(), f.Rows())
	}
}

// TestPassElevenTakesABoundedShareOfTheQueue: one run settles at most
// marksPerRun objects and says how many are left, and the next continues.
func TestPassElevenTakesABoundedShareOfTheQueue(t *testing.T) {
	i := an(t, nil)
	for range marksPerRun + 1 {
		i.world.unsettled = append(i.world.unsettled, object.NewID())
	}
	f := i.run(t)
	if f.Count(KindUnsettledMark, Repaired) != marksPerRun || f.Count(KindUnsettledMark, Deferred) != 1 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if f := i.run(t); f.Count(KindUnsettledMark, Repaired) != 1 || f.Count(KindUnsettledMark, Deferred) != 0 {
		t.Errorf("the next run reported %v", f.Rows())
	}
}

// TestPassElevenReportsADatabaseThatFails: whichever statement fails, the run
// fails, the object stays queued and the next run settles it.
func TestPassElevenReportsADatabaseThatFails(t *testing.T) {
	for name, statement := range map[string]string{
		"the count":        "count(*) FROM unsettled_marks",
		"the batch":        "ORDER BY tried_at",
		"the claim":        "SKIP LOCKED",
		"the file's row":   "FROM files WHERE object_id = $1 FOR UPDATE",
		"the version row":  "SELECT FROM file_versions",
		"the references":   "EXISTS (SELECT 1 FROM files",
		"the object's end": "DELETE FROM unsettled_marks WHERE object",
	} {
		t.Run(name, func(t *testing.T) {
			i := an(t, nil)
			// No row and no bytes, so the sweep of pass 1 asks nothing first.
			i.world.unsettled = []object.ID{object.NewID()}
			i.world.faults[statement] = errors.New("the connection went away")
			if _, err := i.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "public marks") {
				t.Errorf("the run reported %v", err)
			}
			if len(i.world.unsettled) != 1 {
				t.Error("the object left the queue")
			}
			if f := i.run(t); f.Count(KindUnsettledMark, Repaired) != 1 {
				t.Errorf("the next run reported %v", f.Rows())
			}
		})
	}
}
