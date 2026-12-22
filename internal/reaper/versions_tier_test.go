// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

//go:build tiers

// Pass 12 against a real Postgres: the rule of spec 005 as its statement
// reads it, the ledger beside the rows, and a restore, a delete and a second
// reconciler on the path the pass is at.
package reaper

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"latere.ai/x/arca/internal/events"
	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// versionsTier is one installation, with the limit on versions on or off,
// on a clock Postgres can hold exactly.
func versionsTier(t *testing.T, on bool) *marksRun {
	t.Helper()
	r := marksTier(t, func(o *Options) { o.PruneVersions = on })
	r.now = r.now.Truncate(time.Microsecond)
	return r
}

// current puts one live file of 9 bytes in both stores, charged.
func (r *marksRun) current(t *testing.T, path string) object.ID {
	t.Helper()
	id := object.NewID()
	r.put(t, id)
	r.row(t, path, id, 9)
	r.charge(t, 9)
	return id
}

// version puts one earlier content of 9 bytes in both stores, charged, that
// stopped being current that long ago.
func (r *marksRun) version(t *testing.T, path string, no int, age time.Duration) object.ID {
	t.Helper()
	id := object.NewID()
	r.put(t, id)
	r.versionOf(t, path, no, id, age)
	return id
}

// versionOf writes the row of one earlier content and charges it.
func (r *marksRun) versionOf(t *testing.T, path string, no int, id object.ID, age time.Duration) {
	t.Helper()
	if _, err := r.db.Querier().Exec(t.Context(), `
		INSERT INTO file_versions (owner, path, version_no, object_id, size_bytes, checksum, created_by, superseded_at)
		VALUES ($1, $2, $3, $4, 9, $5, $1, $6)`,
		tierSpace, path, no, id, strings.Repeat("a", 64), r.now.Add(-age)); err != nil {
		t.Fatal(err)
	}
	r.charge(t, 9)
}

func (r *marksRun) charge(t *testing.T, bytes int64) {
	t.Helper()
	if _, err := events.NewLedger().Charge(t.Context(), r.db.Querier(), tierSpace, bytes, events.Unlimited()); err != nil {
		t.Fatal(err)
	}
}

// numbers answers the versions a path has, oldest first.
func (r *marksRun) numbers(t *testing.T, path string) []int {
	t.Helper()
	page, err := store.NewVersions().List(t.Context(), r.db.Querier(), tierSpace, path, 0, 2000)
	if err != nil {
		t.Fatal(err)
	}
	out := make([]int, 0, len(page))
	for _, v := range page {
		out = append(out, v.VersionNo)
	}
	return out
}

// settled fails the test unless the space is charged what its rows hold, and
// that is what the case expects.
func (r *marksRun) settled(t *testing.T, want int64) {
	t.Helper()
	ledger := events.NewLedger()
	charged, err := ledger.Read(t.Context(), r.db.Querier(), tierSpace)
	if err != nil {
		t.Fatal(err)
	}
	held, err := ledger.Recompute(t.Context(), r.db.Querier(), tierSpace)
	if err != nil {
		t.Fatal(err)
	}
	if charged != want || held != want {
		t.Errorf("the space is charged %d and its rows hold %d, want %d", charged, held, want)
	}
}

// uncorrected fails the test when the pass over the ledger had something to
// repair: the pass that deleted the versions lowered the usage itself.
func uncorrected(t *testing.T, f Findings) {
	t.Helper()
	if f.Total(KindUsageCorrected) != 0 {
		t.Errorf("the usage was left for the ledger's own pass to correct: %v", f.Rows())
	}
}

// restore makes one version current, as the route does: the path's row is
// held, the version read, the current content captured, and the version's row
// removed. held runs once the version was read.
func (r *marksRun) restore(ctx context.Context, path string, no int, held func()) error {
	files, versions := store.NewFiles(), store.NewVersions()
	return r.db.Tx(ctx, func(q store.Querier) error {
		row, err := files.GetForUpdate(ctx, q, tierSpace, path)
		if err != nil {
			return err
		}
		v, err := versions.Get(ctx, q, tierSpace, path, no)
		if err != nil {
			return err
		}
		if held != nil {
			held()
		}
		if _, err := versions.Capture(ctx, q, tierSpace, path, ""); err != nil {
			return err
		}
		row.ObjectID, row.SizeBytes, row.Checksum = v.ObjectID, v.SizeBytes, v.Checksum
		if err := files.Upsert(ctx, q, row); err != nil {
			return err
		}
		_, removed, err := versions.Delete(ctx, q, tierSpace, path, no)
		if err == nil && !removed {
			return pgx.ErrNoRows
		}
		return err
	})
}

// TestStoreTheNewestTenVersionsAreKept is the first half of the rule at its
// edge: a tenth version stays and an eleventh takes the oldest with it, per
// path.
func TestStoreTheNewestTenVersionsAreKept(t *testing.T) {
	r := versionsTier(t, true)
	for path, versions := range map[string]int{"files/ten.md": 10, "files/eleven.md": 11, "files/twelve.md": 12} {
		r.current(t, path)
		for no := 1; no <= versions; no++ {
			r.version(t, path, no, time.Hour)
		}
	}
	f := r.sweep(t)
	if f.Count(KindVersionPruned, Found) != 3 || f.Count(KindVersionPruned, Repaired) != 3 {
		t.Errorf("the run reported %v", f.Rows())
	}
	uncorrected(t, f)
	for path, first := range map[string]int{"files/ten.md": 1, "files/eleven.md": 2, "files/twelve.md": 3} {
		if got := r.numbers(t, path); len(got) != 10 || got[0] != first {
			t.Errorf("%s keeps %v", path, got)
		}
	}
	r.settled(t, 33*9)
	if got := len(r.memory.Keys()); got != 33 {
		t.Errorf("the bucket holds %d objects, want 33", got)
	}
}

// TestStoreAVersionIsKeptThirtyDays is the second half at its edge: one
// superseded exactly thirty days ago stays and one a microsecond older goes,
// also where it is the only one, in the trash, and where the file is gone.
func TestStoreAVersionIsKeptThirtyDays(t *testing.T) {
	r := versionsTier(t, true)
	current := r.current(t, "files/plan.md")
	r.version(t, "files/plan.md", 1, VersionRetention+time.Microsecond)
	r.version(t, "files/plan.md", 2, VersionRetention)
	only := r.current(t, "files/only.md")
	r.version(t, "files/only.md", 1, 2*VersionRetention)
	trashed := r.current(t, "files/trashed.md")
	r.version(t, "files/trashed.md", 1, 2*VersionRetention)
	if ok, err := store.NewFiles().SoftDelete(t.Context(), r.db.Querier(), tierSpace, "files/trashed.md"); err != nil || !ok {
		t.Fatalf("trash: %v, %v", ok, err)
	}
	r.version(t, "files/gone.md", 1, 2*VersionRetention)

	f := r.sweep(t)
	if f.Count(KindVersionPruned, Repaired) != 4 {
		t.Errorf("the run reported %v", f.Rows())
	}
	uncorrected(t, f)
	if got := r.numbers(t, "files/plan.md"); !slices.Equal(got, []int{2}) {
		t.Errorf("the path keeps %v", got)
	}
	for _, id := range []object.ID{current, only, trashed} {
		if !r.held(t, id.Key(r.prefix)) {
			t.Errorf("the current content %s is gone", id)
		}
	}
	r.settled(t, 4*9)
}

// TestStoreBothHalvesOfTheRuleTogether: whichever trims first. Eight of
// twelve are young enough, so eight stay; eleven young ones become ten; and a
// version outside both is counted once.
func TestStoreBothHalvesOfTheRuleTogether(t *testing.T) {
	r := versionsTier(t, true)
	r.current(t, "files/aged.md")
	for no := 1; no <= 12; no++ {
		age := time.Hour
		if no <= 4 {
			age = 2 * VersionRetention
		}
		r.version(t, "files/aged.md", no, age)
	}
	r.current(t, "files/busy.md")
	for no := 1; no <= 12; no++ {
		age := time.Hour
		if no == 1 {
			age = 2 * VersionRetention
		}
		r.version(t, "files/busy.md", no, age)
	}
	if f := r.sweep(t); f.Count(KindVersionPruned, Found) != 6 || f.Count(KindVersionPruned, Repaired) != 6 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if got := r.numbers(t, "files/aged.md"); len(got) != 8 || got[0] != 5 {
		t.Errorf("the aged path keeps %v", got)
	}
	if got := r.numbers(t, "files/busy.md"); len(got) != 10 || got[0] != 3 {
		t.Errorf("the busy path keeps %v", got)
	}
	r.settled(t, 20*9)
	if f := r.sweep(t); f.Total(KindVersionPruned) != 0 || f.Total(KindUsageCorrected) != 0 {
		t.Errorf("a second run reported %v", f.Rows())
	}

	page, err := events.NewLog().Tail(t.Context(), r.db.Querier(), events.Query{Owner: tierSpace, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Entries) != 1 || page.Entries[0].Action != events.ActionReap {
		t.Errorf("the log holds %+v, want one reap event for the space", page.Entries)
	}
}

// TestStoreBytesALiveFileNamesOutliveTheirVersion: the version's row and its
// charge go, and the bytes stay for the file that names them too.
func TestStoreBytesALiveFileNamesOutliveTheirVersion(t *testing.T) {
	r := versionsTier(t, true)
	shared := r.current(t, "files/plan.md")
	r.versionOf(t, "files/plan.md", 1, shared, 2*VersionRetention)
	alone := r.version(t, "files/plan.md", 2, 2*VersionRetention)

	f := r.sweep(t)
	if f.Count(KindVersionPruned, Repaired) != 2 || f.Total(KindMissingBytes) != 0 {
		t.Errorf("the run reported %v", f.Rows())
	}
	uncorrected(t, f)
	if !r.held(t, shared.Key(r.prefix)) || r.held(t, alone.Key(r.prefix)) {
		t.Errorf("the bucket holds the file's object: %v, and the version's: %v",
			r.held(t, shared.Key(r.prefix)), r.held(t, alone.Key(r.prefix)))
	}
	r.settled(t, 9)
	if f := r.sweep(t); f.Total(KindMissingBytes) != 0 {
		t.Errorf("the next run reported %v", f.Rows())
	}
}

// TestStoreTheLimitDeletesNothingWhileItIsOff: a run and a dry run both count
// what is outside the rule, and both stores and the usage stay as they were.
// A dry run with the limit on changes nothing either.
func TestStoreTheLimitDeletesNothingWhileItIsOff(t *testing.T) {
	for name, c := range map[string]struct {
		on, dry  bool
		deferred int
	}{
		"off": {deferred: 3}, "off and dry": {dry: true, deferred: 3}, "on and dry": {on: true, dry: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := marksTier(t, func(o *Options) { o.PruneVersions, o.DryRun = c.on, c.dry })
			r.current(t, "files/plan.md")
			r.version(t, "files/plan.md", 1, 2*VersionRetention)
			for no := 2; no <= 13; no++ {
				r.version(t, "files/plan.md", no, time.Hour)
			}
			f := r.sweep(t)
			if f.Count(KindVersionPruned, Found) != 3 || f.Count(KindVersionPruned, Deferred) != c.deferred || f.Count(KindVersionPruned, Repaired) != 0 {
				t.Errorf("the run reported %v", f.Rows())
			}
			if got := r.numbers(t, "files/plan.md"); len(got) != 13 || len(r.memory.Keys()) != 14 {
				t.Errorf("the run left %v and %d objects", got, len(r.memory.Keys()))
			}
			r.settled(t, 14*9)
		})
	}
}

// TestStoreTheRunWaitsForARestore: a restore is making the version current
// that the run chose. The run waits, finds it out of the history, and the
// content stays; what the restore made the eleventh goes on the next run.
func TestStoreTheRunWaitsForARestore(t *testing.T) {
	const path = "files/plan.md"
	r := versionsTier(t, true)
	r.current(t, path)
	first := r.version(t, path, 1, 2*VersionRetention)
	for no := 2; no <= 11; no++ {
		r.version(t, path, no, time.Hour)
	}
	var found Findings
	var answer func() error
	if err := r.restore(t.Context(), path, 1, func() {
		answer = waits(t, "the run", func() (err error) {
			found, err = r.Run(t.Context())
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := answer(); err != nil {
		t.Fatal(err)
	}
	if found.Count(KindVersionPruned, Repaired) != 0 || !r.held(t, first.Key(r.prefix)) {
		t.Errorf("the run reported %v and the restored content is there: %v", found.Rows(), r.held(t, first.Key(r.prefix)))
	}
	r.settled(t, 12*9)
	if f := r.sweep(t); f.Count(KindVersionPruned, Repaired) != 1 {
		t.Errorf("the next run reported %v", f.Rows())
	}
	if got := r.numbers(t, path); len(got) != 10 || got[0] != 3 || got[9] != 12 {
		t.Errorf("the path keeps %v", got)
	}
	r.settled(t, 11*9)
}

// TestStoreARestoreWaitsForTheRun is the other order: the run has the path,
// so the restore waits, finds no such version, and the path keeps the content
// it has.
func TestStoreARestoreWaitsForTheRun(t *testing.T) {
	const path = "files/plan.md"
	held := &heldDatabase{}
	r := marksTier(t, func(o *Options) { o.PruneVersions = true; held.Database, o.DB = o.DB, held })
	current := r.current(t, path)
	r.version(t, path, 1, 2*VersionRetention)
	var answer func() error
	held.before = func(q store.Querier) {
		if _, err := store.NewVersions().Get(t.Context(), q, tierSpace, path, 1); answer != nil || err == nil {
			// Not the transaction that deleted the version.
			return
		}
		answer = waits(t, "the restore", func() error { return r.restore(t.Context(), path, 1, nil) })
	}
	if f := r.sweep(t); f.Count(KindVersionPruned, Repaired) != 1 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if answer == nil {
		t.Fatal("no transaction of the run deleted the version")
	}
	if err := answer(); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the restore of a version that went answered %v", err)
	}
	row, err := store.NewFiles().Get(t.Context(), r.db.Querier(), tierSpace, path)
	if err != nil || row.ObjectID != current || !r.held(t, current.Key(r.prefix)) {
		t.Errorf("the path names %s, %v, want the content it had", row.ObjectID, err)
	}
	r.settled(t, 9)
}

// heldDatabase runs one function in each transaction of the run once it has
// done its work and has not committed.
type heldDatabase struct {
	Database
	before func(store.Querier)
}

func (d *heldDatabase) Tx(ctx context.Context, fn func(store.Querier) error) error {
	return d.Database.Tx(ctx, func(q store.Querier) error {
		err := fn(q)
		if err == nil {
			d.before(q)
		}
		return err
	})
}

// TestStoreTheRunWaitsForADeleteOfAVersion: a newer version is being deleted
// while the run is at the path. The run waits and reads the rule again, so
// the one it chose is the tenth now and stays.
func TestStoreTheRunWaitsForADeleteOfAVersion(t *testing.T) {
	const path = "files/plan.md"
	r := versionsTier(t, true)
	r.current(t, path)
	for no := 1; no <= 11; no++ {
		r.version(t, path, no, time.Hour)
	}
	var answer func() error
	if err := r.db.Tx(t.Context(), func(q store.Querier) error {
		if _, err := store.NewFiles().GetForUpdate(t.Context(), q, tierSpace, path); err != nil {
			return err
		}
		v, _, err := store.NewVersions().Delete(t.Context(), q, tierSpace, path, 7)
		if err != nil {
			return err
		}
		answer = waits(t, "the run", func() error {
			_, err := r.Run(t.Context())
			return err
		})
		_, err = events.NewLedger().Release(t.Context(), q, tierSpace, v.SizeBytes)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := answer(); err != nil {
		t.Fatal(err)
	}
	if got := r.numbers(t, path); len(got) != 10 || got[0] != 1 {
		t.Errorf("the path keeps %v, want the ten that are left", got)
	}
	r.settled(t, 11*9)
}

// TestStoreTwoRunsPruneAVersionOnce: two reconcilers at one time delete every
// version once between them, and the space's usage falls once.
func TestStoreTwoRunsPruneAVersionOnce(t *testing.T) {
	r := versionsTier(t, true)
	for _, path := range []string{"files/a.md", "files/b.md", "files/c.md", "files/d.md"} {
		r.current(t, path)
		for no := 1; no <= 15; no++ {
			r.version(t, path, no, time.Hour)
		}
	}
	pruned := make(chan int, 2)
	for range 2 {
		go func() {
			f, err := r.Run(t.Context())
			if err != nil {
				t.Error(err)
			}
			pruned <- f.Count(KindVersionPruned, Repaired)
		}()
	}
	if got := <-pruned + <-pruned; got != 4*5 {
		t.Errorf("two runs deleted %d versions, want 20", got)
	}
	r.settled(t, 44*9)
}

// TestStoreARunTakesTheVersionsSupersededLongestAgo: a backlog longer than
// one run's share goes oldest first, across paths, and the runs after it
// finish it.
func TestStoreARunTakesTheVersionsSupersededLongestAgo(t *testing.T) {
	r := versionsTier(t, true)
	const over = 4
	if _, err := r.db.Querier().Exec(t.Context(), `
		INSERT INTO file_versions (owner, path, version_no, object_id, size_bytes, checksum, created_by, superseded_at)
		SELECT $1, 'files/' || (n % 5) || '.md', n, gen_random_uuid(), 9, 'a', $1, $2::timestamptz + n * interval '1 second'
		  FROM generate_series(1, $3::int) n`,
		tierSpace, r.now.Add(-2*VersionRetention), versionsPerRun+over); err != nil {
		t.Fatal(err)
	}
	r.charge(t, (versionsPerRun+over)*9)
	f := r.sweep(t)
	if f.Count(KindVersionPruned, Found) != versionsPerRun+over || f.Count(KindVersionPruned, Repaired) != versionsPerRun || f.Count(KindVersionPruned, Deferred) != over {
		t.Errorf("the run reported %v", f.Rows())
	}
	left, err := count(t.Context(), r.db.Querier(), `SELECT count(*) FROM file_versions WHERE version_no <= $1`, versionsPerRun)
	if err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d versions superseded earlier are left and later ones are gone", left)
	}
	r.settled(t, over*9)
	if f := r.sweep(t); f.Count(KindVersionPruned, Repaired) != over {
		t.Errorf("the next run reported %v", f.Rows())
	}
	r.settled(t, 0)
}
