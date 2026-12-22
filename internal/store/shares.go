// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package store

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"latere.ai/x/pkg/statemachine"
)

// Grant is one row of the shares table: one grantee holding one permission
// on one subtree of one space (spec 008). A grant is data and not a
// decision. Nothing here reads a claim, and nothing here decides anything;
// the decision is spec 006's, and it reads these rows through the seams of
// internal/auth.
type Grant struct {
	// ID is the grant's identity, the handle a revoke names.
	ID string
	// Owner is the space the grant is on, the subject <issuer>|<sub>.
	Owner string
	// PathPrefix is the subtree the grant covers, a plane rooted path with
	// no trailing slash. It is matched by segment: files/reports covers
	// files/reports and files/reports/q3.pdf and does not cover
	// files/reports-archive.
	PathPrefix string
	// GranteeKind is GranteeSubject, GranteeLink, or GranteePublic.
	GranteeKind string
	// Grantee is the grantee subject, set on a subject grant and empty on a
	// token grant.
	Grantee string
	// Permission is the rung of the ladder the grant carries: read, write,
	// or manage. A token grant carries read.
	Permission string
	// Token is the capability, set on a link or public grant and empty on a
	// subject grant. It is a bearer secret: it is answered once, at
	// creation, and never listed (spec 015).
	Token string
	// Status is GrantActive or GrantRevoked.
	Status GrantStatus
	// ExpiresAt is when the grant stops counting, nil for no expiry.
	ExpiresAt *time.Time
	// CreatedBy is the subject that created the grant.
	CreatedBy string
	// CreatedAt is when.
	CreatedAt time.Time
}

// The grantee kinds of spec 008. A subject is a person, a service, or an
// organization, all one subject string the authorizer names; a link and the
// public are nobody, and the token is the grantee. The kinds the predecessor
// carried for a role, a team, an organization, and an invited address are
// gone with the claims that produced them (spec 019).
const (
	GranteeSubject = "subject"
	GranteeLink    = "link"
	GranteePublic  = "public"
)

// The statuses of spec 008 are GrantStatus, in lifecycles.go. A revoked row
// is kept so an audit can see the grant existed; the pending and denied
// statuses of the approval queue the predecessor held do not arrive (spec
// 019).

// Shares is the query set over the grants of every space, the token grants
// among them included. A handler takes the interface, so a test passes a
// fake; NewShares answers the one over Postgres.
//
// The token halves of the set are in links.go, beside the two reads of the
// files table a link's own routes need. They are one interface because they
// are one table: a link is a grant with a token instead of a grantee.
type Shares interface {
	// Create writes one grant and answers it with the id and the creation
	// time the database assigned.
	Create(ctx context.Context, q Querier, g Grant) (Grant, error)
	// Get reads one grant by its id, revoked ones included, so a revoke is
	// idempotent and an audit can read what was revoked. A grant that is not
	// there is pgx.ErrNoRows.
	Get(ctx context.Context, q Querier, id string) (Grant, error)
	// Revoke sets the status of one grant to revoked and stamps nothing
	// else. A grant that is not active, whether it is already revoked or
	// there is no such grant, changes nothing and is an error wrapping
	// statemachine.ErrIllegalTransition.
	Revoke(ctx context.Context, q Querier, id string) error
	// Move carries a grant on exactly this path to the path an object moved
	// to, inside the move's own transaction. A grant on an ancestor covers a
	// subtree and stays where it is.
	Move(ctx context.Context, q Querier, owner, from, to string) (int64, error)
	// DeletePath removes the grants and links on exactly this path once its
	// object is gone for good, so the next object written there inherits
	// none. One whose path is also a folder that still holds objects covers
	// them and stays.
	DeletePath(ctx context.Context, q Querier, owner, path string) (int64, error)
	// DeleteUnder removes every grant and link whose prefix is a folder or
	// under it, which a permanent folder delete of spec 028 runs so the next
	// object written there inherits none. A grant that still covers
	// something an omission left in place stays.
	DeleteUnder(ctx context.Context, q Querier, owner, folder string, omit []string) (int64, error)
	// MoveUnder carries every grant and link whose prefix is a folder or
	// under it to the same prefix below the folder's destination, which a
	// folder move of spec 030 runs after it renames the rows to the paths
	// in moved. One that still covers or names something the move left in
	// place stays, and so does one that would cover something it did not
	// cover before.
	MoveUnder(ctx context.Context, q Querier, owner, from, to string, omit, moved []string) (int64, error)
	// ListSpace answers one page of the grants on a space, ordered by id,
	// narrowed to one subtree when prefix is not empty. Revoked grants are
	// not answered.
	ListSpace(ctx context.Context, q Querier, owner, prefix, cursor string, limit int, omit []string) ([]Grant, error)
	// ListGrantee answers one page of the live grants whose grantee is the
	// subject, ordered by id. It is the one query shares/with-me runs, and
	// it reads no membership anywhere.
	ListGrantee(ctx context.Context, q Querier, grantee, cursor string, limit int, omit []string) ([]Grant, error)
	// Covering answers the active, unexpired grants on the space whose
	// prefix covers path, highest permission first. The prefixes of path are
	// the whole of the match, so files/reports does not cover
	// files/reports-archive by construction and not by a filter.
	Covering(ctx context.Context, q Querier, owner, path string) ([]Grant, error)
	// Holders answers each grantee subject holding an active, unexpired
	// subject grant on a prefix of path in owner's space, with the highest
	// permission it holds there, ordered by grantee in byte order, at most
	// limit of them. With from not empty a grantee is answered only when it
	// holds one on a prefix of each path, with the lower of its two
	// permissions. A token grant names no subject and is not answered.
	Holders(ctx context.Context, q Querier, owner, path, from string, limit int) ([]Holding, error)

	// ByToken resolves a token to its grant, live ones only (links.go).
	ByToken(ctx context.Context, q Querier, token string) (Grant, error)
	// Live reads one live token grant of a space by its id (links.go).
	Live(ctx context.Context, q Querier, id, owner string) (Grant, error)
	// ListTokens answers one page of a space's token grants (links.go).
	ListTokens(ctx context.Context, q Querier, owner, cursor string, limit int, omit []string) ([]Grant, error)
	// Subtree answers one page of the live paths a grant's prefix covers
	// (links.go).
	Subtree(ctx context.Context, q Querier, owner, prefix, cursor string, limit int, omit []string) ([]File, error)
	// CountLinks answers the live token grants each space named holds,
	// which is the link counter of spec 012's overview. It takes the page's
	// owners together, so a page of a hundred spaces is one query.
	CountLinks(ctx context.Context, q Querier, owners []string) (map[string]int64, error)
	// Expired answers how many grants expired before the cutoff, and
	// PurgeExpired removes them. They are the counting and the working
	// halves of pass 7 of spec 010.
	Expired(ctx context.Context, q Querier, before time.Time) (int64, error)
	PurgeExpired(ctx context.Context, q Querier, before time.Time) (int64, error)
	// Lapsed answers the objects whose last public grant has expired, which
	// pass 7 unmarks and unstamps before the grant may be purged.
	Lapsed(ctx context.Context, q Querier, limit int) ([]File, error)
	// MarkPublic stamps or clears the public flag on one path (links.go).
	MarkPublic(ctx context.Context, q Querier, owner, path string, public bool) (File, error)
	// Hold locks the row of one path until the transaction ends, so the
	// public grants on it are decided one transaction at a time (links.go).
	Hold(ctx context.Context, q Querier, owner, path string) (File, error)
}

// shares is the query set over Postgres.
type shares struct{}

// NewShares answers the query set over Postgres.
func NewShares() Shares { return shares{} }

// grantColumns is the column list every read of a grant shares, so one scan
// function serves them all. The two nullable columns are read through
// coalesce, so a grant is one flat value and no caller handles a pointer to
// a string.
const grantColumns = `id, owner, path_prefix, grantee_kind, coalesce(grantee, ''),
	permission, coalesce(token, ''), status, expires_at, created_by, created_at`

// scanGrant reads one row of grantColumns.
func scanGrant(r pgx.Row) (Grant, error) {
	var g Grant
	err := r.Scan(&g.ID, &g.Owner, &g.PathPrefix, &g.GranteeKind, &g.Grantee,
		&g.Permission, &g.Token, &g.Status, &g.ExpiresAt, &g.CreatedBy, &g.CreatedAt)
	return g, err
}

// scanGrants reads a page of grants and closes the rows.
func scanGrants(ctx context.Context, q Querier, what, sql string, args ...any) ([]Grant, error) {
	rows, err := q.Query(ctx, sql, args...)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()

	var page []Grant
	for rows.Next() {
		g, err := scanGrant(rows)
		if err != nil {
			return nil, fmt.Errorf("store: %s: %w", what, err)
		}
		page = append(page, g)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return page, nil
}

// Create writes one grant.
func (shares) Create(ctx context.Context, q Querier, g Grant) (Grant, error) {
	err := q.QueryRow(ctx, `
		INSERT INTO shares (owner, path_prefix, grantee_kind, grantee, permission,
		                    token, status, created_by, expires_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
		RETURNING `+grantColumns,
		g.Owner, g.PathPrefix, g.GranteeKind, null(g.Grantee), g.Permission,
		null(g.Token), GrantActive, g.CreatedBy, g.ExpiresAt).Scan(
		&g.ID, &g.Owner, &g.PathPrefix, &g.GranteeKind, &g.Grantee,
		&g.Permission, &g.Token, &g.Status, &g.ExpiresAt, &g.CreatedBy, &g.CreatedAt)
	if err != nil {
		return Grant{}, classify(fmt.Sprintf("grant %q on %q of %q", g.Permission, g.PathPrefix, g.Owner), err)
	}
	return g, nil
}

// Get reads one grant by its id.
//
// A string that is not an identifier at all names no grant, which is the
// answer a wrong id gets (spec 001, invariant 6).
func (shares) Get(ctx context.Context, q Querier, id string) (Grant, error) {
	g, err := scanGrant(q.QueryRow(ctx, `SELECT `+grantColumns+` FROM shares WHERE id = $1`, id))
	if err != nil {
		return Grant{}, fmt.Errorf("store: read the grant %q: %w", id, noSuchID(err))
	}
	return g, nil
}

// Revoke sets one grant's status to revoked.
func (shares) Revoke(ctx context.Context, q Querier, id string) error {
	return MoveGrant(ctx, q, id, GrantRevoked)
}

// MoveGrant takes the grant id to the state to, the one writer of
// shares.status. The write is guarded on the states GrantTable lists before
// to, so a grant that is already revoked, or that no longer exists, is left
// as it is and the answer is an error wrapping
// statemachine.ErrIllegalTransition.
func MoveGrant(ctx context.Context, q Querier, id string, to GrantStatus) error {
	from := sources(GrantTable.Sources(to))
	if len(from) == 0 {
		return fmt.Errorf("store: move the grant %q to %s: no step leads there: %w", id, to, statemachine.ErrIllegalTransition)
	}
	tag, err := q.Exec(ctx, `UPDATE shares SET status = $2 WHERE id = $1 AND status = ANY($3)`,
		id, string(to), from)
	if err != nil {
		return classify(fmt.Sprintf("move the grant %q to %s", id, to), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("store: move the grant %q to %s: none in a state before it: %w", id, to, statemachine.ErrIllegalTransition)
	}
	return nil
}

// expiredGrants is the condition pass 7 of spec 010 works to: a grant whose
// expiry passed before the cutoff. The counting half and the working half
// read it once, so a dry run reports the rows the live run removes.
//
// A grant with no expiry is never here. It grants until somebody revokes it,
// and a revoked row is kept so an audit can see the grant existed (spec
// 008); what leaves is a grant that stopped granting on its own long enough
// ago that nothing will ask about it again.
//
// An expired public grant whose object is still lapsed stays, however long
// ago it expired: it is the only row that names an object the bucket may
// still serve to anyone, and the pass clears the object before the grant may
// leave (Lapsed).
const expiredGrants = `shares WHERE expires_at IS NOT NULL AND expires_at < $1
	AND NOT (grantee_kind = 'public' AND ` + activeGrant + ` AND EXISTS (
	    SELECT 1 FROM files f
	     WHERE f.owner = shares.owner AND f.path = shares.path_prefix AND ` + lapsedRow + `))`

// lapsedRow is the condition on a files row f that no live public grant
// holds it public any more: the row is live and marked, and no active,
// unexpired public grant names its path. The live half is the condition
// Covering reads, so the pass and a revoke agree on which grants still hold
// an object public.
const lapsedRow = `f.is_public AND f.deleted_at IS NULL
	AND NOT EXISTS (
	    SELECT 1 FROM shares l
	     WHERE l.owner = f.owner AND l.path_prefix = f.path
	       AND l.grantee_kind = 'public' AND l.` + activeGrant + `
	       AND (l.expires_at IS NULL OR l.expires_at > now()))`

// Expired counts the grants that expired before the cutoff.
func (shares) Expired(ctx context.Context, q Querier, before time.Time) (int64, error) {
	var n int64
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM `+expiredGrants, before).Scan(&n); err != nil {
		return 0, fmt.Errorf("store: count the expired grants: %w", err)
	}
	return n, nil
}

// PurgeExpired removes them and answers how many left.
//
// Expiry needs no sweep to take effect: every read of a grant filters on
// expires_at, so one of these rows has granted nothing since the moment it
// expired (spec 008). This statement is therefore housekeeping and never a
// change of who may act on a space, which is why it appends no event of its
// own.
func (shares) PurgeExpired(ctx context.Context, q Querier, before time.Time) (int64, error) {
	tag, err := q.Exec(ctx, `DELETE FROM `+expiredGrants, before)
	if err != nil {
		return 0, classify("purge the expired grants", err)
	}
	return tag.RowsAffected(), nil
}

// Lapsed answers up to limit objects whose last public grant has expired:
// a live row still marked public, named by an active public grant whose
// expiry has passed, and by no live one. A public grant stops granting the
// moment it expires, and the mark and the bucket's ACL it put on are what
// pass 7 clears (spec 008).
//
// It starts from the expired grants and never from the marked rows. A row
// can be marked with no grant behind it at all, such as one a migration
// carried over public, and publicity this server never derived from a grant
// is not this pass's to take away.
func (shares) Lapsed(ctx context.Context, q Querier, limit int) ([]File, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: the lapsed public objects: the page holds %d rows", limit)
	}
	return scanFiles(ctx, q, "read the lapsed public objects", `
		SELECT `+fileColumns+`
		  FROM files f
		 WHERE (f.owner, f.path) IN (
		        SELECT e.owner, e.path_prefix FROM shares e
		         WHERE e.grantee_kind = 'public' AND e.`+activeGrant+`
		           AND e.expires_at IS NOT NULL AND e.expires_at <= now())
		   AND `+lapsedRow+`
		 ORDER BY f.owner, f.path
		 LIMIT $1`, limit, limit)
}

// ListSpace answers one page of a space's grants.
//
// The page is keyset paginated on the id, which is the ordered column, so an
// insert during the walk shifts nothing. A prefix narrows the page to one
// subtree by exact match rather than by coverage: a caller listing the
// grants on a path asked about that path's own grants.
//
// The order and the cursor are both the id as text. A cursor is opaque text
// a client hands back, so the comparison that resumes a walk and the order
// that produced it have to be one comparison; ordering by the uuid and
// resuming by its text would be two, and they agree only under a collation
// nobody here chose.
//
// A grant whose prefix is at or under one of omit is left out (limits.omit
// of spec 028). A grant above an omitted subtree is listed: its own prefix
// is not inside what the answer left out.
func (shares) ListSpace(ctx context.Context, q Querier, owner, prefix, cursor string, limit int, omit []string) ([]Grant, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: list the grants of %q: the page holds %d rows", owner, limit)
	}
	return scanGrants(ctx, q, fmt.Sprintf("list the grants of %q", owner), `
		SELECT `+grantColumns+`
		  FROM shares
		 WHERE owner = $1 AND status = $2 AND ($3 = '' OR path_prefix = $3) AND id::text > $4
		   AND `+notOmitted("path_prefix", 6)+`
		 ORDER BY id::text
		 LIMIT $5`, owner, GrantActive, prefix, cursor, limit, omitted(omit))
}

// ListGrantee answers one page of the grants whose grantee is the subject.
// The page crosses spaces under one answer, so a prefix of omit is read
// against the prefix of every grant on it, whichever space granted it.
func (shares) ListGrantee(ctx context.Context, q Querier, grantee, cursor string, limit int, omit []string) ([]Grant, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: list what is shared with %q: the page holds %d rows", grantee, limit)
	}
	return scanGrants(ctx, q, fmt.Sprintf("list what is shared with %q", grantee), `
		SELECT `+grantColumns+`
		  FROM shares
		 WHERE grantee_kind = $1 AND grantee = $2 AND status = $3
		   AND (expires_at IS NULL OR expires_at > now())
		   AND id::text > $4
		   AND `+notOmitted("path_prefix", 6)+`
		 ORDER BY id::text
		 LIMIT $5`, GranteeSubject, grantee, GrantActive, cursor, limit, omitted(omit))
}

// Covering answers the grants on a space whose prefix covers path.
//
// One indexed statement fetches them: the prefixes of path are computed
// here and matched exactly, the filter on the status and the expiry is in
// the statement, and the order is the ladder, so the caller reads the
// highest permission first and stops.
func (shares) Covering(ctx context.Context, q Querier, owner, path string) ([]Grant, error) {
	prefixes := PrefixesOf(path)
	if len(prefixes) == 0 {
		return nil, nil
	}
	return scanGrants(ctx, q, fmt.Sprintf("the grants of %q covering %q", owner, path), `
		SELECT `+grantColumns+`
		  FROM shares
		 WHERE owner = $1 AND path_prefix = ANY($2) AND status = $3
		   AND (expires_at IS NULL OR expires_at > now())
		 ORDER BY CASE permission WHEN 'manage' THEN 3 WHEN 'write' THEN 2 ELSE 1 END DESC, id`,
		owner, prefixes, GrantActive)
}

// Holding is one grantee's highest permission on a path, a row of
// [Shares.Holders].
type Holding struct {
	// Grantee is the subject the grants name.
	Grantee string
	// Permission is the rung: read, write, or manage.
	Permission string
}

// Holders answers each grantee's highest permission on path, and on from
// beside it when the question names one.
//
// One statement over the subtree index answers it: the prefixes of both
// paths are computed here and matched exactly, each grantee's highest rung
// on each is aggregated, and a grantee missing from either path when there
// are two is dropped before the limit, so a grantee who holds both ends is
// never cut for one who holds one. The order is the grantee in the C
// collation, which is byte order and the order a caller sorts in.
func (shares) Holders(ctx context.Context, q Querier, owner, path, from string, limit int) ([]Holding, error) {
	if limit <= 0 {
		return nil, fmt.Errorf("store: the holders of %q in %q: the page holds %d rows", path, owner, limit)
	}
	onPath := PrefixesOf(path)
	if len(onPath) == 0 {
		return nil, nil
	}
	// An empty array and not a nil one: a nil slice is sent as NULL, which
	// no comparison matches and cardinality does not count.
	onFrom := []string{}
	if from != "" {
		if onFrom = PrefixesOf(from); len(onFrom) == 0 {
			return nil, nil
		}
	}
	what := fmt.Sprintf("the holders of %q in %q", path, owner)
	rows, err := q.Query(ctx, `
		SELECT grantee,
		       CASE LEAST(on_path, COALESCE(on_from, on_path)) WHEN 3 THEN 'manage' WHEN 2 THEN 'write' ELSE 'read' END
		  FROM (
		        SELECT grantee,
		               MAX(CASE permission WHEN 'manage' THEN 3 WHEN 'write' THEN 2 ELSE 1 END)
		                   FILTER (WHERE path_prefix = ANY($2::text[])) AS on_path,
		               MAX(CASE permission WHEN 'manage' THEN 3 WHEN 'write' THEN 2 ELSE 1 END)
		                   FILTER (WHERE path_prefix = ANY($3::text[])) AS on_from
		          FROM shares
		         WHERE owner = $1 AND grantee_kind = $4 AND status = $5
		           AND (expires_at IS NULL OR expires_at > now())
		           AND (path_prefix = ANY($2::text[]) OR path_prefix = ANY($3::text[]))
		         GROUP BY grantee
		       ) held
		 WHERE on_path IS NOT NULL AND (cardinality($3::text[]) = 0 OR on_from IS NOT NULL)
		 ORDER BY grantee COLLATE "C"
		 LIMIT $6`, owner, onPath, onFrom, GranteeSubject, GrantActive, limit)
	if err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	defer rows.Close()
	var out []Holding
	for rows.Next() {
		var h Holding
		if err := rows.Scan(&h.Grantee, &h.Permission); err != nil {
			return nil, fmt.Errorf("store: %s: %w", what, err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("store: %s: %w", what, err)
	}
	return out, nil
}

// Move carries a grant on exactly this path to the path the object moved to.
//
// A grant on an ancestor covers a subtree and stays where it is: the object
// left that subtree or stayed inside it, and either way the ancestor still
// means what it meant. A grant on the exact path means "this object", so it
// follows the object.
//
// Leaving it behind is not merely a lost grant. The old path becomes free,
// and the next object written there would be covered by a grant its owner
// gave for something else, which hands the grantee an object nobody shared
// with them (spec 005 criterion 8, spec 008's ladder).
func (shares) Move(ctx context.Context, q Querier, owner, from, to string) (int64, error) {
	tag, err := q.Exec(ctx,
		`UPDATE shares SET path_prefix = $3 WHERE owner = $1 AND path_prefix = $2`, owner, from, to)
	if err != nil {
		return 0, classify(fmt.Sprintf("move the grants on %q of %q", from, owner), err)
	}
	return tag.RowsAffected(), nil
}

// DeletePath removes every grant and link whose prefix is exactly a path,
// whatever its status, in the transaction that removed the path's row.
//
// A folder and an object can share one path, and a grant there covers both.
// While a row is left under the folder, live or trashed, the grant still
// means the folder and stays.
func (shares) DeletePath(ctx context.Context, q Querier, owner, path string) (int64, error) {
	tag, err := q.Exec(ctx, `
		DELETE FROM shares
		 WHERE owner = $1 AND path_prefix = $2
		   AND NOT EXISTS (SELECT 1 FROM files f WHERE f.owner = $1 AND f.path LIKE $3 ESCAPE '\')`,
		owner, path, under(path))
	if err != nil {
		return 0, classify(fmt.Sprintf("remove the grants on %q of %q", path, owner), err)
	}
	return tag.RowsAffected(), nil
}

// DeleteUnder removes every grant and link whose prefix is a folder or under
// it, whatever its status.
//
// A row whose prefix is at or under an omitted subtree stays, and so does a
// row whose prefix is above one: the folder delete left that subtree in
// place, and a grant that covers it still means what it meant.
func (shares) DeleteUnder(ctx context.Context, q Querier, owner, folder string, omit []string) (int64, error) {
	tag, err := q.Exec(ctx, `
		DELETE FROM shares
		 WHERE owner = $1 AND (path_prefix = $2 OR path_prefix LIKE $3 ESCAPE '\')
		   AND `+untouched("path_prefix", 4),
		owner, folder, under(folder), omitted(omit))
	if err != nil {
		return 0, classify(fmt.Sprintf("remove the grants under %q of %q", folder, owner), err)
	}
	return tag.RowsAffected(), nil
}

// MoveUnder carries the grants and links of a folder move: one whose prefix
// is the folder or under it moves to the same prefix below to, for the
// reason Move carries an exact-path grant. Left on a path the move freed, it
// would cover the next object written there, which its owner never shared.
//
// Three kinds stay. One at, under or above a subtree the omission covers,
// at either end of the move, still covers something the move left in place,
// as under DeleteUnder. One whose prefix is the path of an object still
// there goes on naming that object: a trashed one, or the one at the
// folder's own path, neither of which a folder move takes. And one whose
// new prefix would cover a row, live or trashed, that the move did not
// write: the destination may be a folder that already holds objects, or an
// ancestor of the source, and carried there the grant would hand its
// grantee what nobody shared with them. A move narrows what a grant covers
// and never widens it.
//
// The statement runs after the rows are renamed in the same transaction,
// so a path a moved object left is free by then, and every row at or under
// a new prefix is either one of moved or was there before.
func (shares) MoveUnder(ctx context.Context, q Querier, owner, from, to string, omit, moved []string) (int64, error) {
	target := `($3::text || substring(path_prefix FROM char_length($2::text) + 1))`
	tag, err := q.Exec(ctx, `
		UPDATE shares SET path_prefix = `+target+`
		 WHERE owner = $1 AND (path_prefix = $2 OR path_prefix LIKE $4 ESCAPE '\')
		   AND `+untouched("path_prefix", 5)+`
		   AND `+untouched(target, 5)+`
		   AND NOT EXISTS (SELECT 1 FROM files f WHERE f.owner = $1 AND f.path = shares.path_prefix)
		   AND NOT EXISTS (
		    SELECT 1 FROM files f
		     WHERE f.owner = $1 AND f.path <> ALL($6::text[])
		       AND (f.path = `+target+` OR starts_with(f.path, `+target+` || '/')))`,
		owner, from, to, under(from), omitted(omit), omitted(moved))
	if err != nil {
		return 0, classify(fmt.Sprintf("move the grants under %q of %q", from, owner), err)
	}
	return tag.RowsAffected(), nil
}

// PrefixesOf lists the prefixes a grant may carry that cover path: the path
// itself and every ancestor of it, longest first. It is the segment rule of
// spec 008 written as a list, which is what makes the covering query an
// equality: files/reports/q3.pdf is covered by files/reports and by files,
// and files/reports-archive is not covered by files/reports because it is
// not in the list.
func PrefixesOf(path string) []string {
	path = strings.Trim(path, "/")
	if path == "" {
		return nil
	}
	out := []string{path}
	for {
		cut := strings.LastIndex(path, "/")
		if cut <= 0 {
			return out
		}
		path = path[:cut]
		out = append(out, path)
	}
}

// null renders an empty string as the SQL NULL the column holds for an
// absent grantee and an absent token. A token is unique, so every subject
// grant writing an empty string would collide on the second one.
func null(s string) any {
	if s == "" {
		return nil
	}
	return s
}
