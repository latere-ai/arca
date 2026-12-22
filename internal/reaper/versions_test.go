// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package reaper

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/object"
)

// pruning is an installation that has turned the limit on versions on.
func pruning(o *Options) { o.PruneVersions = true }

// version puts one superseded content of a path in both stores, charged to
// its space, and answers its key.
func (i *installation) version(t *testing.T, path string, no int, age time.Duration) string {
	t.Helper()
	id, superseded := object.NewID(), i.now.Add(-age)
	i.world.versions = append(i.world.versions,
		fileRow{owner: aSpace, path: path, id: id, size: 9, no: no, superseded: &superseded})
	i.world.usage[aSpace] += 9
	return i.put(t, id)
}

// numbers answers the versions a path has left.
func (w *world) numbers(path string) []int {
	var out []int
	for _, v := range w.versions {
		if v.path == path {
			out = append(out, v.no)
		}
	}
	slices.Sort(out)
	return out
}

// TestPassTwelveKeepsTheNewestAndTheRecent: of one path the ten newest stay
// and none older than thirty days, and what goes leaves the rows, the bucket
// and the space's usage, with one event for the space.
func TestPassTwelveKeepsTheNewestAndTheRecent(t *testing.T) {
	m := &recordingMetrics{}
	i := an(t, func(o *Options) { pruning(o); o.Metrics = m })
	for no := 1; no <= VersionsKept+2; no++ {
		i.version(t, "files/often.md", no, time.Duration(20-no)*time.Hour)
	}
	i.version(t, "files/seldom.md", 1, VersionRetention+time.Second)
	kept := i.version(t, "files/seldom.md", 2, VersionRetention)

	f := i.run(t)
	if f.Count(KindVersionPruned, Found) != 3 || f.Count(KindVersionPruned, Repaired) != 3 || f.Count(KindVersionPruned, Deferred) != 0 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if got := i.world.numbers("files/often.md"); !slices.Equal(got, []int{3, 4, 5, 6, 7, 8, 9, 10, 11, 12}) {
		t.Errorf("the path written often keeps %v", got)
	}
	if got := i.world.numbers("files/seldom.md"); !slices.Equal(got, []int{2}) {
		t.Errorf("the path written seldom keeps %v", got)
	}
	if keys := i.memory.Keys(); len(keys) != 11 || !slices.Contains(keys, kept) {
		t.Errorf("the bucket holds %d objects, want the 11 that are kept", len(keys))
	}
	if got := i.world.usage[aSpace]; got != 11*9 || f.Total(KindUsageCorrected) != 0 {
		t.Errorf("the space is charged %d and the run reported %v", got, f.Rows())
	}
	if got := i.world.actions(); !slices.Equal(got, []string{"reap"}) {
		t.Errorf("the log holds %v", got)
	}
	if got := m.findings[finding{KindVersionPruned, Repaired}]; got != 3 {
		t.Errorf("the metric counted %d", got)
	}
	if f := i.run(t); f.Total(KindVersionPruned) != 0 {
		t.Errorf("a second run reported %v", f.Rows())
	}
}

// TestPassTwelveOnlyCountsUntilItIsTurnedOn: an installation that has not
// turned the limit on reads what it would delete, and loses nothing.
func TestPassTwelveOnlyCountsUntilItIsTurnedOn(t *testing.T) {
	i := an(t, nil)
	i.version(t, "files/plan.md", 1, 2*VersionRetention)
	i.version(t, "files/plan.md", 2, time.Hour)
	for range 2 {
		f := i.run(t)
		if f.Count(KindVersionPruned, Found) != 1 || f.Count(KindVersionPruned, Deferred) != 1 || f.Count(KindVersionPruned, Repaired) != 0 {
			t.Errorf("the run reported %v", f.Rows())
		}
	}
	if len(i.world.versions) != 2 || len(i.memory.Keys()) != 2 || i.world.usage[aSpace] != 18 {
		t.Errorf("the run left %d versions, %d objects and a charge of %d",
			len(i.world.versions), len(i.memory.Keys()), i.world.usage[aSpace])
	}
	for _, sql := range i.world.sent {
		if strings.Contains(sql, "file_versions d") || strings.Contains(sql, "SELECT FROM files WHERE owner") {
			t.Errorf("the run sent %q", sql)
		}
	}
	if len(i.world.events) != 0 {
		t.Errorf("the run appended %v", i.world.actions())
	}
}

// TestPassTwelveReadsTheRuleAgainUnderTheRow: a newer version was deleted
// after the run chose what to delete, so one it chose is among the ten newest
// again and stays.
func TestPassTwelveReadsTheRuleAgainUnderTheRow(t *testing.T) {
	i := an(t, pruning)
	for no := 1; no <= VersionsKept+1; no++ {
		i.version(t, "files/plan.md", no, time.Hour)
	}
	i.world.whenHeld = func(string) {
		i.world.versions = slices.DeleteFunc(i.world.versions, func(v fileRow) bool { return v.no == 7 })
		i.world.usage[aSpace] -= 9
	}
	f := i.run(t)
	if f.Count(KindVersionPruned, Repaired) != 0 || len(i.world.versions) != VersionsKept || i.world.usage[aSpace] != VersionsKept*9 {
		t.Errorf("the run reported %v and left %v", f.Rows(), i.world.numbers("files/plan.md"))
	}
	if len(i.world.events) != 0 {
		t.Errorf("a run that deleted nothing appended %v", i.world.actions())
	}
}

// TestPassTwelveTakesABoundedShareTheOldestFirst: one run deletes at most
// versionsPerRun, the ones superseded longest ago, says how many are left,
// and the next continues.
func TestPassTwelveTakesABoundedShareTheOldestFirst(t *testing.T) {
	i := an(t, pruning)
	const over = 3
	for no := 1; no <= versionsPerRun+over; no++ {
		superseded := i.now.Add(-2*VersionRetention + time.Duration(no)*time.Minute)
		i.world.versions = append(i.world.versions, fileRow{
			owner: aSpace, path: fmt.Sprintf("files/%d.md", no%7), id: object.NewID(), no: no, superseded: &superseded})
	}
	f := i.run(t)
	if f.Count(KindVersionPruned, Repaired) != versionsPerRun || f.Count(KindVersionPruned, Deferred) != over {
		t.Errorf("the run reported %v", f.Rows())
	}
	for _, v := range i.world.versions {
		if v.no <= versionsPerRun {
			t.Errorf("version %d is left and a later one is gone", v.no)
		}
	}
	if f := i.run(t); f.Count(KindVersionPruned, Repaired) != over || f.Count(KindVersionPruned, Deferred) != 0 {
		t.Errorf("the next run reported %v", f.Rows())
	}
}

// TestPassTwelveLeavesTheBytesABucketRefusesToTheFirstPass: the rows went
// first, so what a refused call leaves is an orphan and not a failed run.
func TestPassTwelveLeavesTheBytesABucketRefusesToTheFirstPass(t *testing.T) {
	i := an(t, pruning)
	i.version(t, "files/plan.md", 1, 2*VersionRetention)
	i.bucket.FailNth(blob.MethodDeleteMany, 1, errors.New("the bucket is not answering"))
	f := i.run(t)
	if f.Count(KindVersionPruned, Repaired) != 1 || f.Count(KindOrphanObject, Deferred) != 1 || len(i.memory.Keys()) != 1 {
		t.Errorf("the run reported %v and left %v", f.Rows(), i.memory.Keys())
	}
	i.now = i.now.Add(2 * OrphanGrace)
	if f := i.run(t); f.Count(KindOrphanObject, Repaired) != 1 || len(i.memory.Keys()) != 0 {
		t.Errorf("the next run reported %v and left %v", f.Rows(), i.memory.Keys())
	}
}

// TestPassTwelveReportsADatabaseThatFails: whichever statement fails, the
// run fails and names the pass.
func TestPassTwelveReportsADatabaseThatFails(t *testing.T) {
	for name, statement := range map[string]string{
		"the count":      "count(*) FROM (",
		"the share":      "ORDER BY v.superseded_at",
		"the file's row": "SELECT FROM files WHERE owner",
		"the delete":     "DELETE FROM file_versions d",
		"the ledger":     "INSERT INTO space_usage",
		"the references": "unnest($1::uuid[])",
	} {
		t.Run(name, func(t *testing.T) {
			i := an(t, pruning)
			i.version(t, "files/plan.md", 1, 2*VersionRetention)
			i.world.faults[statement] = errors.New("the connection went away")
			if _, err := i.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "old versions") {
				t.Errorf("the run reported %v", err)
			}
			if len(i.memory.Keys()) != 1 {
				t.Error("the bytes went although the run could not finish the version")
			}
		})
	}
}

// TestPassTwelveDeletesTheBytesOfWhatItFinishedBeforeAFailure: a path that
// fails ends the run's share, and the bytes of the paths before it go with
// their rows.
func TestPassTwelveDeletesTheBytesOfWhatItFinishedBeforeAFailure(t *testing.T) {
	i := an(t, pruning)
	i.version(t, "files/first.md", 1, 3*VersionRetention)
	second := i.version(t, "files/second.md", 1, 2*VersionRetention)
	i.world.whenHeld = func(path string) {
		if path == "files/second.md" {
			i.world.faults["DELETE FROM file_versions d"] = errors.New("the connection went away")
		}
	}
	f, err := i.Run(t.Context())
	if err == nil {
		t.Error("the run reported success")
	}
	if f.Count(KindVersionPruned, Repaired) != 1 || f.Count(KindVersionPruned, Deferred) != 1 {
		t.Errorf("the run reported %v", f.Rows())
	}
	if keys := i.memory.Keys(); !slices.Equal(keys, []string{second}) {
		t.Errorf("the bucket holds %v, want the second path's object alone", keys)
	}
}
