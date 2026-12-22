// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package reaper

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// The bounds of pass 11.
const (
	// marksPerRun is how many queued objects one run takes. Each is a
	// transaction with a bucket call inside it, so a long queue is worked
	// through over many runs and never holds one of them for long.
	marksPerRun = 500
	// markTimeout bounds that bucket call, because the row of the file it is
	// about is held for as long as it takes.
	markTimeout = 10 * time.Second
	// markRefusals is how many calls the bucket may refuse in one run before
	// the run stops asking. A refused object goes behind the ones not tried
	// yet, so a few that are always refused keep none of the others waiting.
	markRefusals = 10
)

// settleMarks is pass 11: the public-read ACL of every object queued in
// unsettled_marks is made to say what the rows say, and the object leaves
// the queue. It has work until the queue migration 0007 filled is empty, and
// nothing adds to it.
//
// The counts are the queue's: found is what it held, repaired what this run
// settled, and deferred what is left for the runs after it.
//
// It appends no event, as pass 7 appends none: who may read a file is what
// its links say, and this brings the bucket to it.
func (r *Reconciler) settleMarks(ctx context.Context, q store.Querier, f *Findings, _ spaces) error {
	const queued = `SELECT count(*) FROM unsettled_marks`
	held, err := count(ctx, q, queued)
	if err != nil {
		return err
	}
	f.Add(KindUnsettledMark, Found, held)
	if held == 0 || r.opts.DryRun {
		return nil
	}
	settled, err := r.settleBatch(ctx, q)
	f.Add(KindUnsettledMark, Repaired, settled)
	left, countErr := count(ctx, q, queued)
	f.Add(KindUnsettledMark, Deferred, left)
	return errors.Join(err, countErr)
}

// settleBatch settles one run's share of the queue and answers how many
// objects left it. The objects not tried yet go first, then the ones a run
// left longest ago.
//
// A bucket that holds no object ACLs has none to settle, so the first object
// it says so for empties the queue.
func (r *Reconciler) settleBatch(ctx context.Context, q store.Querier) (int, error) {
	rows, err := q.Query(ctx, `
		SELECT object FROM unsettled_marks
		 ORDER BY tried_at NULLS FIRST, object LIMIT $1`, marksPerRun)
	if err != nil {
		return 0, err
	}
	var batch []object.ID
	for rows.Next() {
		var id object.ID
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		batch = append(batch, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	settled, refused := 0, 0
	for _, id := range batch {
		done, refusal, err := r.settleMark(ctx, id)
		switch {
		case errors.Is(err, blob.ErrNotSupported):
			tag, err := q.Exec(ctx, `DELETE FROM unsettled_marks`)
			return settled + int(tag.RowsAffected()), err
		case err != nil:
			return settled, fmt.Errorf("settle the mark of %s: %w", id, err)
		case refusal != nil:
			r.opts.Log.WarnContext(ctx, "the public mark of an object was not settled",
				"object", string(id), "err", refusal)
			if refused++; refused == markRefusals {
				return settled, nil
			}
		case done:
			settled++
		}
	}
	return settled, nil
}

// settleMark settles one object in one transaction. It answers whether the
// object left the queue, and what the bucket said when it refused, which
// leaves the object for a later run. A bucket with no object ACLs is
// answered as the error, with nothing changed.
//
// The transaction holds the object's row in the queue, so two reconcilers
// never settle one object together, and the row that names the object, so a
// write, a restore or a link that would change the answer waits until the
// ACL is on or off. That is the one bucket call a transaction holds
// (spec 004): it is one call about one object, under markTimeout.
func (r *Reconciler) settleMark(ctx context.Context, id object.ID) (done bool, refusal, err error) {
	err = r.opts.DB.Tx(ctx, func(q store.Querier) error {
		var claimed object.ID
		err := q.QueryRow(ctx,
			`SELECT object FROM unsettled_marks WHERE object = $1 FOR UPDATE SKIP LOCKED`, id).Scan(&claimed)
		if errors.Is(err, pgx.ErrNoRows) {
			// Another reconciler has it, or had it.
			return nil
		}
		if err != nil {
			return err
		}
		public, decided, err := markOf(ctx, q, id)
		if err != nil {
			return err
		}
		if decided {
			refusal = r.mark(ctx, id, public)
			switch {
			case errors.Is(refusal, blob.ErrNotSupported):
				return refusal
			case refusal == nil:
				done = true
				_, err := q.Exec(ctx, `DELETE FROM unsettled_marks WHERE object = $1`, id)
				return err
			}
		}
		_, err = q.Exec(ctx, `UPDATE unsettled_marks SET tried_at = now() WHERE object = $1`, id)
		return err
	})
	if err != nil {
		return false, nil, err
	}
	return done, refusal, nil
}

// mark puts the public-read ACL on one object or takes it off. An object the
// bucket does not hold carries none, so there is none to take off.
func (r *Reconciler) mark(ctx context.Context, id object.ID, public bool) error {
	ctx, cancel := context.WithTimeout(ctx, markTimeout)
	defer cancel()
	err := r.opts.Bucket.SetPublic(ctx, id.Key(r.opts.Prefix), public)
	if !public && errors.Is(err, blob.ErrNotFound) {
		return nil
	}
	return err
}

// markOf holds the row that names an object and answers whether the object
// is public: it is when a live, public path names it, and at no other time.
//
// The file's row is held first and a version's after it, which is the order
// every write of a path takes them in. The file's row is what a write, a
// move and a public link wait for. A version is current again only once its
// row is deleted, so holding that row holds a restore.
//
// Three objects are left for a later run, which is decided false:
//
//   - one a public path in the trash names. Its mark stays as it is while it
//     is there (spec 008), and is settled once the path is restored or gone.
//   - one whose last public link has expired, which pass 7 clears.
//   - one that a restore made current between the two locks, whose file row
//     is then not held.
func markOf(ctx context.Context, q store.Querier, id object.ID) (public, decided bool, err error) {
	rows, err := q.Query(ctx, `
		SELECT owner, path, is_public, `+store.FileIn(store.FileTrashed)+`
		  FROM files WHERE object_id = $1 FOR UPDATE`, id)
	if err != nil {
		return false, false, err
	}
	type naming struct {
		owner, path     string
		public, trashed bool
	}
	var files []naming
	for rows.Next() {
		var f naming
		if err := rows.Scan(&f.owner, &f.path, &f.public, &f.trashed); err != nil {
			rows.Close()
			return false, false, err
		}
		files = append(files, f)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return false, false, err
	}
	for _, f := range files {
		switch {
		case !f.public:
			continue
		case f.trashed:
			return false, false, nil
		}
		lapsed, err := lastLinkExpired(ctx, q, f.owner, f.path)
		return true, !lapsed, err
	}
	if len(files) > 0 {
		return false, true, nil
	}

	versions, err := q.Exec(ctx, `SELECT FROM file_versions WHERE object_id = $1 FOR UPDATE`, id)
	if err != nil {
		return false, false, err
	}
	if versions.RowsAffected() > 0 {
		return false, true, nil
	}
	referenced, err := store.ObjectReferenced(ctx, q, id)
	return false, !referenced, err
}

// lastLinkExpired reports whether a path had public links and every one that
// was not revoked has expired. A public path with none at all is not such a
// one: its mark came with it from another service (spec 008).
func lastLinkExpired(ctx context.Context, q store.Querier, owner, path string) (bool, error) {
	var expired bool
	err := q.QueryRow(ctx, `
		SELECT COALESCE(bool_and(COALESCE(expires_at <= now(), false)), false)
		  FROM shares
		 WHERE owner = $1 AND path_prefix = $2 AND grantee_kind = $3 AND status = $4`,
		owner, path, store.GranteePublic, store.GrantActive).Scan(&expired)
	return expired, err
}
