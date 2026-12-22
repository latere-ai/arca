// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

//go:build tiers

package store

import (
	"slices"
	"testing"
	"time"

	"latere.ai/x/arca/object"
)

// TestStoreTheQueueHoldsEveryObjectARowNames: 0007_unsettled_marks.up.sql
// queues every object a file or a version names once, whatever the file's
// state, and nothing an open upload names.
func TestStoreTheQueueHoldsEveryObjectARowNames(t *testing.T) {
	const owner = "https://issuer.example|alice"
	db, url := seededAt(t, "marks", 6)
	private := anObject(t, db, owner, "files/private", 1)
	public := anObject(t, db, owner, "files/public", 1)
	trashed := anObject(t, db, owner, "files/trashed", 1)
	exec(t, db, `UPDATE files SET is_public = true WHERE path IN ('files/public', 'files/trashed')`)
	exec(t, db, `UPDATE files SET deleted_at = now() WHERE path = 'files/trashed'`)
	earlier := object.NewID()
	for no, id := range []object.ID{earlier, public.ObjectID} {
		exec(t, db, `
			INSERT INTO file_versions (owner, path, version_no, object_id, size_bytes, checksum, created_by)
			VALUES ($1, 'files/public', $2, $3, 1, 'a', $1)`, owner, no+1, id)
	}
	exec(t, db, `
		INSERT INTO upload_sessions (owner, path, object_id, upload_id, declared_size, created_by, expires_at)
		VALUES ($1, 'files/open', $2, 'upload', 1, $1, now() + interval '1 hour')`, owner, object.NewID())

	if err := Migrate(url); err != nil {
		t.Fatal(err)
	}

	rows, err := db.Querier().Query(t.Context(), `SELECT object, tried_at FROM unsettled_marks`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []object.ID
	for rows.Next() {
		var (
			id    object.ID
			tried *time.Time
		)
		if err := rows.Scan(&id, &tried); err != nil {
			t.Fatal(err)
		}
		if tried != nil {
			t.Errorf("%s is queued as tried at %v", id, tried)
		}
		got = append(got, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []object.ID{private.ObjectID, public.ObjectID, trashed.ObjectID, earlier}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the queue holds %v, want %v", got, want)
	}
}
