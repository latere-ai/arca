// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package files

import (
	"context"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"latere.ai/x/pkg/authz"

	"latere.ai/x/arca/internal/auth"

	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// The metadata store of the unit tier: the query sets of spec 004 over maps
// rather than over Postgres, with the same answers. What the SQL means is
// the store tier's to prove; what the handlers do with the answers is this
// tier's, and it runs with no services at all.
//
// A transaction here is a snapshot and a swap: the body works on a copy, and
// a body that returns an error leaves the store as it was. That is the one
// property of a transaction a handler test depends on, which is that a
// refused write leaves no row.

// memory is the metadata store of the unit tier.
type memory struct {
	mu       sync.Mutex
	files    map[string]store.File
	versions map[string]store.Version
	stars    map[string]store.Star
	sessions map[string]store.Session
	usage    map[string]int64
	events   []Event
	// failTx is the fault a test injects between the bucket write and the
	// commit, which is what leaves bytes with no row. failGet is the one a
	// read meets, which has to reach the caller as an outage and never as a
	// missing object.
	failTx, failGet, failWrite error
	// failAll is the fault every statement but a read of one path meets, so
	// one case drives every handler against a database that answers nothing
	// and none of them reads an outage as a verdict.
	failAll error
	// failRename is the fault one statement of a folder move meets, keyed
	// by the table it renames in, so a case reaches each one's own failure
	// after the reads before it answered.
	failRename map[string]error
	// nextID counts the rows the store has written, so an id is stable and
	// a test can read one.
	nextID int
}

// newMemory answers an empty store.
func newMemory() *memory {
	return &memory{
		files: map[string]store.File{}, versions: map[string]store.Version{},
		stars: map[string]store.Star{}, sessions: map[string]store.Session{},
		usage: map[string]int64{},
	}
}

// fault is the failure every statement but a read of one path answers,
// which lets a case break the writes of a handler and leave its reads.
func (m *memory) fault() error {
	if m.failAll != nil {
		return m.failAll
	}
	return m.failWrite
}

// key is how a row of one table is addressed.
func key(parts ...string) string { return strings.Join(parts, "\x00") }

// Querier answers the store itself, which every query set of this file
// reads through.
func (m *memory) Querier() store.Querier { return nil }

// Tx runs fn against a copy and keeps it only when fn returns nil.
func (m *memory) Tx(_ context.Context, fn func(store.Querier) error) error {
	if m.failTx != nil {
		return m.failTx
	}
	m.mu.Lock()
	files := maps.Clone(m.files)
	versions := maps.Clone(m.versions)
	stars := maps.Clone(m.stars)
	sessions := maps.Clone(m.sessions)
	usage := maps.Clone(m.usage)
	m.mu.Unlock()

	if err := fn(nil); err != nil {
		m.mu.Lock()
		m.files, m.versions, m.stars = files, versions, stars
		m.sessions, m.usage = sessions, usage
		m.mu.Unlock()
		return err
	}
	return nil
}

// mint answers the next row id.
func (m *memory) mint() string {
	m.nextID++
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", m.nextID)
}

// Get reads one path, live or trashed.
func (m *memory) Get(_ context.Context, _ store.Querier, owner, path string) (store.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failGet != nil {
		return store.File{}, m.failGet
	}
	if m.failAll != nil {
		return store.File{}, m.failAll
	}
	f, ok := m.files[key(owner, path)]
	if !ok {
		return store.File{}, fmt.Errorf("memory: read %q: %w", path, pgx.ErrNoRows)
	}
	return f, nil
}

// GetForUpdate reads one path; the lock is the mutex above.
func (m *memory) GetForUpdate(ctx context.Context, q store.Querier, owner, path string) (store.File, error) {
	return m.Get(ctx, q, owner, path)
}

// Insert writes a path nothing holds.
func (m *memory) Insert(_ context.Context, _ store.Querier, f store.File) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	if _, taken := m.files[key(f.Owner, f.Path)]; taken {
		return false, nil
	}
	m.write(f, "")
	return true, nil
}

// write stores one row, keeping the creator and the publicity of the row it
// replaces, which is what the statement of spec 005 does.
func (m *memory) write(f store.File, id string) {
	now := time.Now()
	if held, ok := m.files[key(f.Owner, f.Path)]; ok {
		f.ID, f.CreatedBy, f.IsPublic, f.CreatedAt = held.ID, held.CreatedBy, held.IsPublic, held.CreatedAt
	} else {
		f.ID, f.CreatedAt = m.mint(), now
	}
	if id != "" {
		f.ID = id
	}
	f.DeletedAt = nil
	f.UpdatedAt = now
	m.files[key(f.Owner, f.Path)] = f
}

// Upsert writes the content of a path, whatever is there.
func (m *memory) Upsert(_ context.Context, _ store.Querier, f store.File) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return err
	}
	m.write(f, "")
	return nil
}

// CreateOnly writes a path no live row holds.
func (m *memory) CreateOnly(_ context.Context, _ store.Querier, f store.File) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	if held, ok := m.files[key(f.Owner, f.Path)]; ok && held.DeletedAt == nil {
		return false, nil
	}
	m.write(f, "")
	return true, nil
}

// UpdateIfChecksum replaces the content of a live path holding the checksum.
func (m *memory) UpdateIfChecksum(_ context.Context, _ store.Querier, f store.File, ifMatch string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	held, ok := m.files[key(f.Owner, f.Path)]
	if !ok || held.DeletedAt != nil || held.Checksum != ifMatch {
		return false, nil
	}
	m.write(f, held.ID)
	return true, nil
}

// SoftDelete trashes a live path.
func (m *memory) SoftDelete(_ context.Context, _ store.Querier, owner, path string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	held, ok := m.files[key(owner, path)]
	if !ok || held.DeletedAt != nil {
		return false, nil
	}
	at := time.Now()
	held.DeletedAt, held.UpdatedAt = &at, at
	m.files[key(owner, path)] = held
	return true, nil
}

// HardDelete removes a row and answers it.
func (m *memory) HardDelete(_ context.Context, _ store.Querier, owner, path string) (store.File, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.File{}, false, err
	}
	held, ok := m.files[key(owner, path)]
	if !ok {
		return store.File{}, false, nil
	}
	delete(m.files, key(owner, path))
	return held, true, nil
}

// Restore clears the trash flag of a row inside the window.
func (m *memory) Restore(_ context.Context, _ store.Querier, owner, path string, since time.Time) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	held, ok := m.files[key(owner, path)]
	if !ok || held.DeletedAt == nil || !held.DeletedAt.After(since) {
		return false, nil
	}
	held.DeletedAt = nil
	m.files[key(owner, path)] = held
	return true, nil
}

// RestoreByID answers the id-addressed arm of the restore.
func (m *memory) RestoreByID(_ context.Context, _ store.Querier, owner, id string, since time.Time) (store.File, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.File{}, false, err
	}
	for k, held := range m.files {
		if held.Owner != owner || held.ID != id {
			continue
		}
		if held.DeletedAt == nil || !held.DeletedAt.After(since) {
			return store.File{}, false, nil
		}
		held.DeletedAt = nil
		m.files[k] = held
		return held, true, nil
	}
	return store.File{}, false, nil
}

// ListTrash answers the trashed rows inside the window, newest first.
func (m *memory) ListTrash(_ context.Context, _ store.Querier, owner string, cursor store.TrashCursor, limit int, since time.Time, omit []string) ([]store.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return nil, err
	}
	var out []store.File
	for _, f := range m.files {
		if f.Owner != owner || f.DeletedAt == nil || !f.DeletedAt.After(since) || store.Omitted(omit, f.Path) {
			continue
		}
		if !cursor.DeletedAt.IsZero() && !f.DeletedAt.Before(cursor.DeletedAt) &&
			(!f.DeletedAt.Equal(cursor.DeletedAt) || f.Path >= cursor.Path) {
			continue
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b store.File) int {
		if !a.DeletedAt.Equal(*b.DeletedAt) {
			return b.DeletedAt.Compare(*a.DeletedAt)
		}
		return strings.Compare(b.Path, a.Path)
	})
	return page(out, limit), nil
}

// PurgeTrash removes trashed rows and answers them. A purge of the whole
// trash leaves an omitted subtree where it is; a purge of one path reads no
// omission.
func (m *memory) PurgeTrash(_ context.Context, _ store.Querier, owner, path string, omit []string) ([]store.File, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return nil, err
	}
	var out []store.File
	for k, f := range m.files {
		if f.Owner != owner || f.DeletedAt == nil || (path != "" && f.Path != path) {
			continue
		}
		if path == "" && store.Omitted(omit, f.Path) {
			continue
		}
		out = append(out, f)
		delete(m.files, k)
	}
	slices.SortFunc(out, func(a, b store.File) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

// Move renames a live path.
func (m *memory) Move(_ context.Context, _ store.Querier, owner, from, to string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	held, ok := m.files[key(owner, from)]
	if !ok || held.DeletedAt != nil {
		return false, nil
	}
	if _, taken := m.files[key(owner, to)]; taken {
		return false, fmt.Errorf("memory: %q is taken: %w", to, store.ErrConflict)
	}
	delete(m.files, key(owner, from))
	held.Path = to
	m.files[key(owner, to)] = held
	return true, nil
}

// Taken answers the first of the paths, in path order, that a row holds,
// live or trashed.
func (m *memory) Taken(_ context.Context, _ store.Querier, owner string, paths []string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return "", false, err
	}
	sorted := slices.Sorted(slices.Values(paths))
	for _, path := range sorted {
		if _, held := m.files[key(owner, path)]; held {
			return path, true, nil
		}
	}
	return "", false, nil
}

// MoveMany renames every live row at a source path to its destination, all
// or none, as one statement does: a destination a row holds is a conflict
// and nothing is renamed.
func (m *memory) MoveMany(_ context.Context, _ store.Querier, owner string, moves []store.Rename) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return 0, err
	}
	if err := m.failRename["files"]; err != nil {
		return 0, err
	}
	var live []store.Rename
	for _, mv := range moves {
		if held, ok := m.files[key(owner, mv.From)]; ok && held.DeletedAt == nil {
			live = append(live, mv)
		}
	}
	for _, mv := range live {
		if _, taken := m.files[key(owner, mv.To)]; taken {
			return 0, fmt.Errorf("memory: %q is taken: %w", mv.To, store.ErrConflict)
		}
	}
	now := time.Now()
	for _, mv := range live {
		row := m.files[key(owner, mv.From)]
		delete(m.files, key(owner, mv.From))
		row.Path, row.UpdatedAt = mv.To, now
		m.files[key(owner, mv.To)] = row
	}
	return int64(len(live)), nil
}

// ListPrefix answers the live rows under a prefix, ordered by path, without
// the subtrees the answer left out.
func (m *memory) ListPrefix(_ context.Context, _ store.Querier, owner, prefix, cursor string, limit int, omit []string) ([]store.File, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return nil, "", err
	}
	var out []store.File
	for _, f := range m.files {
		if f.Owner != owner || f.DeletedAt != nil || !strings.HasPrefix(f.Path, prefix) || f.Path <= cursor ||
			store.Omitted(omit, f.Path) {
			continue
		}
		out = append(out, f)
	}
	slices.SortFunc(out, func(a, b store.File) int { return strings.Compare(a.Path, b.Path) })
	return page(out, limit), "", nil
}

// SearchPrefix is ListPrefix narrowed to the names holding the text, with
// the fold Go makes. What Postgres folds is the store tier's to prove.
func (m *memory) SearchPrefix(ctx context.Context, q store.Querier, owner, prefix, text, cursor string, limit int, omit []string) ([]store.File, string, error) {
	rows, _, err := m.ListPrefix(ctx, q, owner, prefix, cursor, math.MaxInt, omit)
	if err != nil {
		return nil, "", err
	}
	out := slices.DeleteFunc(rows, func(f store.File) bool { return !named(f, text) })
	return page(out, limit), "", nil
}

// RecentPrefix answers the live rows under a prefix, newest first and ties
// in path order, narrowed as SearchPrefix is.
func (m *memory) RecentPrefix(ctx context.Context, q store.Querier, owner, prefix, text string, limit int, omit []string) ([]store.File, error) {
	rows, _, err := m.ListPrefix(ctx, q, owner, prefix, "", math.MaxInt, omit)
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(rows, func(f store.File) bool { return !named(f, text) })
	slices.SortStableFunc(out, func(a, b store.File) int { return b.UpdatedAt.Compare(a.UpdatedAt) })
	return page(out, limit), nil
}

// named reports whether a row's last segment holds the text, ignoring
// case; an empty text names every row.
func named(f store.File, text string) bool {
	name := f.Path[strings.LastIndex(f.Path, "/")+1:]
	return strings.Contains(strings.ToLower(name), strings.ToLower(text))
}

// inFolder reports whether a row is under a folder and not left out, which
// is the selection every statement over a folder makes: the folder's own
// path and a sibling whose name begins with it are outside.
func inFolder(f store.File, owner, folder string, omit []string) bool {
	return f.Owner == owner && strings.HasPrefix(f.Path, folder+"/") && !store.Omitted(omit, f.Path)
}

// StatSubtree counts the live rows under a folder and their bytes.
func (m *memory) StatSubtree(_ context.Context, _ store.Querier, owner, folder string, omit []string) (store.Subtree, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.Subtree{}, err
	}
	var out store.Subtree
	for _, f := range m.files {
		if inFolder(f, owner, folder, omit) && f.DeletedAt == nil {
			out.Files++
			out.Bytes += f.SizeBytes
		}
	}
	return out, nil
}

// TrashSubtree trashes every live row under a folder.
func (m *memory) TrashSubtree(_ context.Context, _ store.Querier, owner, folder string, omit []string) (store.Subtree, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.Subtree{}, err
	}
	var out store.Subtree
	now := time.Now()
	for k, f := range m.files {
		if !inFolder(f, owner, folder, omit) || f.DeletedAt != nil {
			continue
		}
		f.DeletedAt = &now
		m.files[k] = f
		out.Files++
		out.Bytes += f.SizeBytes
	}
	return out, nil
}

// DropSubtree removes every row under a folder, live and trashed, with the
// history of each.
func (m *memory) DropSubtree(_ context.Context, _ store.Querier, owner, folder string, omit []string) (store.Subtree, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.Subtree{}, err
	}
	var out store.Subtree
	for k, f := range m.files {
		if !inFolder(f, owner, folder, omit) {
			continue
		}
		delete(m.files, k)
		out.Files++
		out.Bytes += f.SizeBytes
		out.Objects = append(out.Objects, f.ObjectID)
	}
	for k, v := range m.versions {
		if !inFolder(store.File{Owner: v.Owner, Path: v.Path}, owner, folder, omit) {
			continue
		}
		delete(m.versions, k)
		out.Bytes += v.SizeBytes
		out.Objects = append(out.Objects, v.ObjectID)
	}
	return out, nil
}

// Unreferenced narrows a set of objects to the ones no row still names.
func (m *memory) Unreferenced(ctx context.Context, q store.Querier, ids []object.ID) ([]object.ID, error) {
	if err := m.fault(); err != nil {
		return nil, err
	}
	var out []object.ID
	for _, id := range ids {
		referenced, err := m.Referenced(ctx, q, id)
		if err != nil {
			return nil, err
		}
		if !referenced {
			out = append(out, id)
		}
	}
	return out, nil
}

// Capture moves the current content of a path into its history.
func (m *memory) Capture(_ context.Context, _ store.Querier, owner, path, ifMatch string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return false, err
	}
	held, ok := m.files[key(owner, path)]
	if !ok || (ifMatch != "" && held.Checksum != ifMatch) {
		return false, nil
	}
	n := 0
	for _, v := range m.versions {
		if v.Owner == owner && v.Path == path && v.VersionNo > n {
			n = v.VersionNo
		}
	}
	n++
	m.versions[key(owner, path, fmt.Sprint(n))] = store.Version{
		ID: m.mint(), Owner: owner, Path: path, VersionNo: n, ObjectID: held.ObjectID,
		ContentType: held.ContentType, SizeBytes: held.SizeBytes, Checksum: held.Checksum,
		ChecksumKind: held.ChecksumKind, CreatedBy: held.CreatedBy, SupersededAt: time.Now(),
	}
	return true, nil
}

// versionGet reads one version.
func (m *memory) versionGet(owner, path string, n int) (store.Version, bool) {
	v, ok := m.versions[key(owner, path, fmt.Sprint(n))]
	return v, ok
}

// Get reads one version by its number. The receiver is the versions view, so
// the name does not collide with the files one.
func (m *memory) GetVersion(_ context.Context, _ store.Querier, owner, path string, n int) (store.Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.Version{}, err
	}
	v, ok := m.versionGet(owner, path, n)
	if !ok {
		return store.Version{}, fmt.Errorf("memory: read version %d: %w", n, pgx.ErrNoRows)
	}
	return v, nil
}

// ListVersions answers one page of a path's history, oldest first.
func (m *memory) ListVersions(_ context.Context, _ store.Querier, owner, path string, after, limit int) ([]store.Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return nil, err
	}
	var out []store.Version
	for _, v := range m.versions {
		if v.Owner == owner && v.Path == path && v.VersionNo > after {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b store.Version) int { return a.VersionNo - b.VersionNo })
	return page(out, limit), nil
}

// DeleteVersion removes one version.
func (m *memory) DeleteVersion(_ context.Context, _ store.Querier, owner, path string, n int) (store.Version, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return store.Version{}, false, err
	}
	v, ok := m.versionGet(owner, path, n)
	if !ok {
		return store.Version{}, false, nil
	}
	delete(m.versions, key(owner, path, fmt.Sprint(n)))
	return v, true, nil
}

// DeletePath removes every version of a path.
func (m *memory) DeletePath(_ context.Context, _ store.Querier, owner, path string) ([]store.Version, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return nil, err
	}
	var out []store.Version
	for k, v := range m.versions {
		if v.Owner == owner && v.Path == path {
			out = append(out, v)
			delete(m.versions, k)
		}
	}
	return out, nil
}

// MoveVersions carries a path's history to a new path.
func (m *memory) MoveVersions(_ context.Context, _ store.Querier, owner, from, to string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return 0, err
	}
	moved := int64(0)
	for k, v := range m.versions {
		if v.Owner != owner || v.Path != from {
			continue
		}
		delete(m.versions, k)
		v.Path = to
		m.versions[key(owner, to, fmt.Sprint(v.VersionNo))] = v
		moved++
	}
	return moved, nil
}

// MoveManyVersions carries the history of many paths to their new paths. A
// destination whose history holds the same number is a conflict.
func (m *memory) MoveManyVersions(_ context.Context, _ store.Querier, owner string, moves []store.Rename) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return 0, err
	}
	if err := m.failRename["versions"]; err != nil {
		return 0, err
	}
	to := map[string]string{}
	for _, mv := range moves {
		to[mv.From] = mv.To
	}
	moved := map[string]store.Version{}
	for k, v := range m.versions {
		if dst, ok := to[v.Path]; ok && v.Owner == owner {
			v.Path = dst
			moved[k] = v
		}
	}
	for k, v := range moved {
		if _, taken := m.versions[key(owner, v.Path, fmt.Sprint(v.VersionNo))]; taken {
			return 0, fmt.Errorf("memory: version %d of %q is taken: %w", v.VersionNo, v.Path, store.ErrConflict)
		}
		delete(m.versions, k)
	}
	for _, v := range moved {
		m.versions[key(owner, v.Path, fmt.Sprint(v.VersionNo))] = v
	}
	return int64(len(moved)), nil
}

// Add stars a path.
func (m *memory) Add(_ context.Context, _ store.Querier, subject, owner, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return err
	}
	m.stars[key(subject, owner, path)] = store.Star{
		Subject: subject, Owner: owner, Path: path, CreatedAt: time.Now(),
	}
	return nil
}

// Remove unstars a path.
func (m *memory) Remove(_ context.Context, _ store.Querier, subject, owner, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return err
	}
	delete(m.stars, key(subject, owner, path))
	return nil
}

// ListStars answers a subject's stars joined with live rows, narrowed to
// the owners when it names any.
func (m *memory) ListStars(_ context.Context, _ store.Querier, subject string, owners []string, cursor store.StarCursor, limit int, omit []string) ([]store.Star, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return nil, err
	}
	var out []store.Star
	for _, s := range m.stars {
		if s.Subject != subject || (len(owners) > 0 && !slices.Contains(owners, s.Owner)) || store.Omitted(omit, s.Path) {
			continue
		}
		if s.Owner < cursor.Owner || (s.Owner == cursor.Owner && s.Path <= cursor.Path) {
			continue
		}
		f, ok := m.files[key(s.Owner, s.Path)]
		if !ok || f.DeletedAt != nil {
			continue
		}
		s.File = f
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b store.Star) int {
		if a.Owner != b.Owner {
			return strings.Compare(a.Owner, b.Owner)
		}
		return strings.Compare(a.Path, b.Path)
	})
	return page(out, limit), nil
}

// MoveStars carries a path's bookmarks to a new path.
func (m *memory) MoveStars(_ context.Context, _ store.Querier, owner, from, to string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return 0, err
	}
	moved := int64(0)
	for k, s := range m.stars {
		if s.Owner != owner || s.Path != from {
			continue
		}
		delete(m.stars, k)
		s.Path = to
		m.stars[key(s.Subject, owner, to)] = s
		moved++
	}
	return moved, nil
}

// MoveManyStars carries the bookmarks of many paths to their new paths,
// leaving one per subject and path as MoveStars does.
func (m *memory) MoveManyStars(_ context.Context, _ store.Querier, owner string, moves []store.Rename) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.fault(); err != nil {
		return 0, err
	}
	if err := m.failRename["stars"]; err != nil {
		return 0, err
	}
	to := map[string]string{}
	for _, mv := range moves {
		to[mv.From] = mv.To
	}
	var moved []store.Star
	for k, s := range m.stars {
		if dst, ok := to[s.Path]; ok && s.Owner == owner {
			delete(m.stars, k)
			s.Path = dst
			moved = append(moved, s)
		}
	}
	for _, s := range moved {
		m.stars[key(s.Subject, owner, s.Path)] = s
	}
	return int64(len(moved)), nil
}

// Referenced answers the reference check of spec 004 over the maps: an
// object a file row or a version row still names may not be deleted. The
// third table of the union is the upload sessions of spec 007, which this
// store holds beside the others.
func (m *memory) Referenced(_ context.Context, _ store.Querier, id object.ID) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, f := range m.files {
		if f.ObjectID == id {
			return true, nil
		}
	}
	for _, v := range m.versions {
		if v.ObjectID == id {
			return true, nil
		}
	}
	for _, s := range m.sessions {
		if s.ObjectID == id {
			return true, nil
		}
	}
	return false, nil
}

// page trims a slice to one page.
func page[T any](rows []T, limit int) []T {
	if len(rows) > limit {
		return rows[:limit]
	}
	return rows
}

// The three query sets, each a view of the store above, so one map serves
// every table a handler reaches.
type filesOf struct{ *memory }

type versionsOf struct{ *memory }

type starsOf struct{ *memory }

func (v versionsOf) Get(ctx context.Context, q store.Querier, owner, path string, n int) (store.Version, error) {
	return v.GetVersion(ctx, q, owner, path, n)
}

func (v versionsOf) List(ctx context.Context, q store.Querier, owner, path string, after, limit int) ([]store.Version, error) {
	return v.ListVersions(ctx, q, owner, path, after, limit)
}

func (v versionsOf) Delete(ctx context.Context, q store.Querier, owner, path string, n int) (store.Version, bool, error) {
	return v.DeleteVersion(ctx, q, owner, path, n)
}

func (v versionsOf) Move(ctx context.Context, q store.Querier, owner, from, to string) (int64, error) {
	return v.MoveVersions(ctx, q, owner, from, to)
}

func (v versionsOf) MoveMany(ctx context.Context, q store.Querier, owner string, moves []store.Rename) (int64, error) {
	return v.MoveManyVersions(ctx, q, owner, moves)
}

func (s starsOf) List(ctx context.Context, q store.Querier, subject string, owners []string, cursor store.StarCursor, limit int, omit []string) ([]store.Star, error) {
	return s.ListStars(ctx, q, subject, owners, cursor, limit, omit)
}

func (s starsOf) Move(ctx context.Context, q store.Querier, owner, from, to string) (int64, error) {
	return s.MoveStars(ctx, q, owner, from, to)
}

func (s starsOf) MoveMany(ctx context.Context, q store.Querier, owner string, moves []store.Rename) (int64, error) {
	return s.MoveManyStars(ctx, q, owner, moves)
}

// sharesOf is the grants table at the unit tier. Four statements are
// reached from this package: a move carries a grant on the exact path the
// object leaves, a folder move carries the grants under the folder, and a
// permanent delete removes the ones on a path or under a folder. What each was asked is what a case
// reads. The rest of the query set belongs to internal/shares, so the
// embedded interface is left nil and any other call panics rather than
// answering something invented.
type sharesOf struct {
	store.Shares
	moved      []string
	movedUnder []string
	removed    []string
	// ungranted is every path whose grants were removed.
	ungranted []string
	// failMoveUnder is the fault the folder move's statement meets.
	failMoveUnder error
}

func (s *sharesOf) MoveUnder(_ context.Context, _ store.Querier, owner, from, to string, omit, moved []string) (int64, error) {
	if s.failMoveUnder != nil {
		return 0, s.failMoveUnder
	}
	s.movedUnder = append(s.movedUnder, owner+" "+from+" -> "+to+" "+strings.Join(omit, ",")+" "+strings.Join(moved, ","))
	return 1, nil
}

func (s *sharesOf) DeletePath(_ context.Context, _ store.Querier, owner, path string) (int64, error) {
	s.ungranted = append(s.ungranted, owner+" "+path)
	return 1, nil
}

func (s *sharesOf) DeleteUnder(_ context.Context, _ store.Querier, owner, folder string, omit []string) (int64, error) {
	s.removed = append(s.removed, owner+" "+folder+" "+strings.Join(omit, ","))
	return 1, nil
}

func (s *sharesOf) Move(_ context.Context, _ store.Querier, owner, from, to string) (int64, error) {
	s.moved = append(s.moved, owner+" "+from+" -> "+to)
	return 1, nil
}

// counted is the ledger of the unit tier: it records every charge and every
// event, and refuses a charge past the limit the answer carried, which is
// what internal/events does against Postgres.
type counted struct {
	memory *memory
	// refuse is a ledger that cannot be written, which is what has to take
	// the write down with it.
	refuse error
}

func (c *counted) Charge(_ context.Context, _ store.Querier, owner string, delta int64, limit Limit) (int64, error) {
	if c.refuse != nil {
		return 0, c.refuse
	}
	used := c.memory.usage[owner]
	total := max(used+delta, 0)
	if delta > 0 && limit.Set && total > limit.Bytes {
		return total, &OverLimit{Owner: owner, Used: used, Limit: limit.Bytes, Delta: delta}
	}
	c.memory.usage[owner] = total
	return total, nil
}

func (c *counted) Release(ctx context.Context, q store.Querier, owner string, bytes int64) (int64, error) {
	return c.Charge(ctx, q, owner, -bytes, Limit{})
}

func (c *counted) Append(_ context.Context, _ store.Querier, e Event) {
	c.memory.events = append(c.memory.events, e)
}

// Usage answers what the space holds the way the ledger over Postgres does:
// the bytes off the counter and the live paths off the rows.
func (c *counted) Usage(_ context.Context, _ store.Querier, owner string) (Usage, error) {
	if c.refuse != nil {
		return Usage{}, c.refuse
	}
	c.memory.mu.Lock()
	defer c.memory.mu.Unlock()
	held := Usage{Bytes: c.memory.usage[owner]}
	for _, f := range c.memory.files {
		if f.Owner == owner && f.DeletedAt == nil {
			held.Files++
		}
	}
	return held, nil
}

// actions answers the actions the log recorded, in order.
func (m *memory) actions() []string {
	var out []string
	for _, e := range m.events {
		out = append(out, e.Action)
	}
	return out
}

// question is one thing a handler asked the seam of spec 006.
type question struct {
	action string
	res    authz.Resource
	lookup bool
}

// recorder is the Decide seam with a record of every question in front of
// it. It wraps the real client, so an allow is the client's own answer and
// the cases that count questions see every one a handler asked, cached or
// not.
type recorder struct {
	inner Decider
	// refuse, when set, is the answer every question gets, so a case drives
	// a deny without the client's decision cache deciding which questions
	// reach the endpoint at all.
	refuse error
	asked  []question
	// limits, when set, is the limits object every allow carries, as an
	// authorizer's answer would. limitsFor carries one per caller, which is
	// how a case gives two subjects two answers to the same question.
	limits    string
	limitsFor map[string]string
}

func (r *recorder) Decide(ctx context.Context, action string, res authz.Resource) (auth.Decision, error) {
	return r.record(ctx, action, res, false)
}

func (r *recorder) Lookup(ctx context.Context, action string, res authz.Resource) (auth.Decision, error) {
	return r.record(ctx, action, res, true)
}

func (r *recorder) record(ctx context.Context, action string, res authz.Resource, lookup bool) (auth.Decision, error) {
	r.asked = append(r.asked, question{action: action, res: res, lookup: lookup})
	if r.refuse != nil {
		return auth.Decision{}, r.refuse
	}
	var (
		d   auth.Decision
		err error
	)
	if lookup {
		d, err = r.inner.Lookup(ctx, action, res)
	} else {
		d, err = r.inner.Decide(ctx, action, res)
	}
	if err != nil {
		return d, err
	}
	if limits, ok := r.limitsFor[auth.CallerFrom(ctx).Subject]; ok {
		d.Limits = []byte(limits)
	} else if r.limits != "" {
		d.Limits = []byte(r.limits)
	}
	return d, nil
}

// actions answers the actions a handler asked, in order.
func (r *recorder) actions() []string {
	var out []string
	for _, q := range r.asked {
		out = append(out, q.action)
	}
	return out
}
