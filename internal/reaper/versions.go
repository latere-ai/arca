// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package reaper

import (
	"context"
	"errors"
	"time"

	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// The bounds of pass 12. The first two are spec 005's rule and are constants
// there: an installation turns the rule on or leaves it off, and does not
// choose another.
const (
	// VersionsKept is how many superseded contents of one path are kept, the
	// newest ones.
	VersionsKept = 10
	// VersionRetention is how long one is kept after it was superseded.
	VersionRetention = 30 * 24 * time.Hour
	// versionsPerRun is how many one run deletes, which is one call to the
	// bucket.
	versionsPerRun = page
)

// ranked is every superseded content with its place in its path's history,
// where 1 is the newest. The number is what orders a history, because two
// rows of one path never share it.
const ranked = `(
	SELECT id, owner, path, superseded_at,
	       row_number() OVER (PARTITION BY owner, path ORDER BY version_no DESC) AS place
	  FROM file_versions) v`

// surplus is the condition on a row of ranked that the rule does not keep.
// The first parameter is VersionsKept and the second the moment before which
// a content was superseded too long ago.
const surplus = `(v.place > $1 OR v.superseded_at < $2)`

// pruneVersions is pass 12: the superseded contents spec 005's rule does not
// keep leave the history, the ledger and the bucket. A path in the trash is
// held to the rule as a live one is, and so is a history whose file is gone.
//
// It deletes only where ARCA_PRUNE_VERSIONS is on, because nothing brings a
// version back. Where it is off the pass still counts, and answers what it
// found as deferred, so an operator reads what turning it on would delete.
func (r *Reconciler) pruneVersions(ctx context.Context, q store.Querier, f *Findings, changed spaces) error {
	cutoff := r.opts.Now().Add(-VersionRetention)
	found, err := count(ctx, q, `SELECT count(*) FROM `+ranked+` WHERE `+surplus, VersionsKept, cutoff)
	if err != nil {
		return err
	}
	f.Add(KindVersionPruned, Found, found)
	switch {
	case found == 0:
		return nil
	case !r.opts.PruneVersions:
		f.Add(KindVersionPruned, Deferred, found)
		return nil
	case r.opts.DryRun:
		return nil
	}

	histories, err := r.oldestSurplus(ctx, q, cutoff)
	if err != nil {
		return err
	}
	var (
		gone  []object.ID
		fault error
	)
	for _, h := range histories {
		removed, err := r.pruneHistory(ctx, h, cutoff)
		if err != nil {
			fault = err
			break
		}
		gone = append(gone, removed...)
		changed.touch(h.owner, KindVersionPruned, len(removed))
	}
	f.Add(KindVersionPruned, Repaired, len(gone))
	f.Add(KindVersionPruned, Deferred, found-len(gone))

	// The rows are gone, so the bytes go whatever stopped the run.
	unnamed, err := r.files.Unreferenced(ctx, q, gone)
	if err != nil {
		return errors.Join(fault, err)
	}
	keys := make([]string, 0, len(unnamed))
	for _, id := range unnamed {
		keys = append(keys, id.Key(r.opts.Prefix))
	}
	return errors.Join(fault, r.deleteKeys(ctx, keys, f))
}

// history is the part of one path's superseded contents a run takes.
type history struct {
	owner, path string
	// rows are the ids of the version rows, never their numbers: a number
	// that was removed is given to a later content.
	rows []string
}

// oldestSurplus answers one run's share of what the rule does not keep, the
// contents superseded longest ago first, collected by path.
func (r *Reconciler) oldestSurplus(ctx context.Context, q store.Querier, cutoff time.Time) ([]*history, error) {
	rows, err := q.Query(ctx, `
		SELECT v.id, v.owner, v.path FROM `+ranked+`
		 WHERE `+surplus+`
		 ORDER BY v.superseded_at, v.id LIMIT $3`, VersionsKept, cutoff, versionsPerRun)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*history
	at := map[[2]string]*history{}
	for rows.Next() {
		var id, owner, path string
		if err := rows.Scan(&id, &owner, &path); err != nil {
			return nil, err
		}
		h := at[[2]string{owner, path}]
		if h == nil {
			h = &history{owner: owner, path: path}
			at[[2]string{owner, path}] = h
			out = append(out, h)
		}
		h.rows = append(h.rows, id)
	}
	return out, rows.Err()
}

// pruneHistory deletes one path's share in one transaction and answers the
// objects its rows named. The space's usage falls by what was deleted in the
// same transaction.
//
// The file's row is held first, as every write of the path holds it, so a
// write, a restore and a delete wait for the pass or the pass for them, and
// the rule is then read again: a version a restore made current has left the
// history, and one that is among the newest again because a newer one was
// deleted stays. A path with no file row has nothing to hold, and no route
// changes its history until a file is there again.
func (r *Reconciler) pruneHistory(ctx context.Context, h *history, cutoff time.Time) ([]object.ID, error) {
	var gone []object.ID
	err := r.opts.DB.Tx(ctx, func(q store.Querier) error {
		if _, err := q.Exec(ctx,
			`SELECT FROM files WHERE owner = $1 AND path = $2 FOR UPDATE`, h.owner, h.path); err != nil {
			return err
		}
		rows, err := q.Query(ctx, `
			DELETE FROM file_versions d USING `+ranked+`
			 WHERE d.id = v.id AND `+surplus+`
			   AND v.owner = $3 AND v.path = $4 AND d.id = ANY($5::uuid[])
			RETURNING d.object_id, d.size_bytes`, VersionsKept, cutoff, h.owner, h.path, h.rows)
		if err != nil {
			return err
		}
		defer rows.Close()
		var freed int64
		for rows.Next() {
			var (
				id   object.ID
				size int64
			)
			if err := rows.Scan(&id, &size); err != nil {
				return err
			}
			gone = append(gone, id)
			freed += size
		}
		if err := rows.Err(); err != nil || len(gone) == 0 {
			return err
		}
		_, err = r.ledger.Release(ctx, q, h.owner, freed)
		return err
	})
	if err != nil {
		return nil, err
	}
	return gone, nil
}
