// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package shares

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"latere.ai/x/pkg/httpjson"

	"latere.ai/x/arca/authorizer"
	"latere.ai/x/arca/internal/api"
	"latere.ai/x/arca/internal/auth"
	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// HeaderReferrerPolicy and NoReferrer keep a token out of the next request a
// browser makes. The token is a path segment, so a page that a link served
// would otherwise hand it to every host it fetches from (spec 015).
const (
	HeaderReferrerPolicy = "Referrer-Policy"
	NoReferrer           = "no-referrer"
)

// createLink is the body of POST /v1/shares/links.
type createLink struct {
	Owner      string `json:"owner"`
	PathPrefix string `json:"path_prefix"`
	// Kind is "link" or "public", and "link" when absent. A public grant
	// differs in two respects and no more: meta says so, and a prefix that
	// names one object marks that object public in the bucket.
	Kind string `json:"kind"`
	// Permission is read or absent. A token grant carries read, and a
	// create that asks for more is link_read_only.
	Permission string `json:"permission"`
	ExpiresAt  string `json:"expires_at"`
}

// Link is what a create answers: the grant, with the token beside it. It is
// the one shape that carries a token, and it carries it once.
type Link struct {
	Grant
	// URL is the path the token is redeemed at, so a caller pastes what it
	// reads rather than assembling a route. It is relative to the
	// installation's own base, which the caller already knows.
	URL string `json:"url"`
}

// CreateLink answers POST /v1/shares/links: mint a token grant on a subtree.
//
// The token is answered here and nowhere else. Every listing drops it, so a
// caller that loses it revokes the grant and mints another; there is no
// route that reads a token back out of the database.
func (s *Service) CreateLink(w http.ResponseWriter, r *http.Request) {
	body, err := api.DecodeBody[createLink](r)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	owner, err := api.Owner(r.Context(), body.Owner)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	prefix, err := cleanPrefix(body.PathPrefix)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	kind, err := tokenKind(body.Kind)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	if err := readOnly(body.Permission); err != nil {
		api.WriteError(w, r, err)
		return
	}
	expires, err := s.expiry(body.ExpiresAt)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}

	res := authorizer.Link{Owner: owner, Path: prefix}.Resource()
	if _, err := s.authorizer.Decide(r.Context(), authorizer.ActionLinkCreate, res); err != nil {
		api.WriteError(w, r, api.FromAuth(err))
		return
	}

	token := newToken()
	written, err := s.mint(r.Context(), store.Grant{
		Owner: owner, PathPrefix: prefix, GranteeKind: kind,
		Permission: string(auth.PermissionRead), Token: token,
		CreatedBy: auth.CallerFrom(r.Context()).Subject, ExpiresAt: expires,
	})
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	view := view(written)
	view.Token = token
	httpjson.Write(w, http.StatusCreated, Link{Grant: view, URL: s.basePath + "/shares/links/" + token})
}

// mint writes one token grant, its event, and, for a public grant whose
// prefix names one object, the public flag on that object's row. The bucket
// is stamped after the transaction commits, because a transaction holds no
// bucket call (spec 004), and never before it: an ACL on an object no grant
// covers would be a leak.
//
// The row is held first, so the public grants on one object are decided one
// transaction at a time. Only the first public link on an object marks and
// stamps it: a row already marked has its ACL from the link that marked it,
// and a second link changes neither, so it makes no bucket call.
//
// A stamp the bucket refuses is answered as an unavailable store, and the
// transaction's work is taken back first (unmint). The caller was given no
// token, so a grant left live would be one nobody holds, and a row left
// marked would redirect every read of an object the bucket does not serve.
func (s *Service) mint(ctx context.Context, g store.Grant) (store.Grant, error) {
	var written store.Grant
	var object store.File
	err := s.db.Tx(ctx, func(q store.Querier) error {
		held, err := s.hold(ctx, q, g)
		if err != nil {
			return err
		}
		if written, err = s.store.Create(ctx, q, g); err != nil {
			return err
		}
		if _, err = s.ledger.Append(ctx, q, Event{
			Owner: written.Owner, Path: written.PathPrefix, Action: ActionShareCreated,
			Actor: written.CreatedBy, Detail: map[string]any{
				"share_id":     written.ID,
				"grantee_kind": written.GranteeKind,
				"permission":   written.Permission,
				"path_prefix":  written.PathPrefix,
			},
		}); err != nil {
			return err
		}
		if held.IsPublic {
			return nil
		}
		object, err = s.publicRow(ctx, q, written, true)
		return err
	})
	if err != nil {
		return store.Grant{}, fmt.Errorf("shares: mint the link: %w", err)
	}
	if err := s.stamp(ctx, object, true); err != nil {
		s.unmint(ctx, written)
		s.recheck(ctx, object)
		return store.Grant{}, err
	}
	s.recheck(ctx, object)
	return written, nil
}

// recheck takes the ACL a create put on back off when the row it marked no
// longer names that object as public: a write replaced the object, or a
// revoke cleared the mark, between the commit and the stamp. Both leave the
// ACL of the object they found off, and the stamp may have landed after
// them. It runs after a create that was taken back as well: the bucket may
// have done what it did not answer for, and pass 11 of the reconciler puts
// the ACL on for a row it finds marked. A row that cannot be read takes it
// off too, which grants less than the link and never more. A bucket that
// refuses is logged by stamp. A client that left does not end the check.
func (s *Service) recheck(ctx context.Context, object store.File) {
	if object.ObjectID == "" {
		return
	}
	ctx = context.WithoutCancel(ctx)
	held, err := s.store.Hold(ctx, s.db.Querier(), object.Owner, object.Path)
	if err == nil && held.IsPublic && held.ObjectID == object.ObjectID {
		return
	}
	if err != nil && !missing(err) {
		slog.ErrorContext(ctx, "shares: read a public object back", "object_id", object.ObjectID, "error", err)
	}
	_ = s.stamp(ctx, object, false)
}

// unmint takes back a public grant whose stamp the bucket refused, in one
// transaction: the grant is revoked, the revoke is recorded beside the
// create under the same id, and the row's flag is cleared. The create marked
// the row only because it was not marked, so the row then reads as it did
// before the request, which is what the bucket that was not stamped holds.
//
// A link another create made in between, on the row this one marked, is
// left live over a row that is not marked: it grants less than was asked
// until the next public link on the object stamps it, and never more.
//
// It runs on a context that outlives the request, because a client that left
// is one way the stamp fails.
//
// A database that will not take it back is logged and the caller still reads
// the unavailable store. What it leaves is a grant whose token nobody was
// given and a row marked over an object the bucket does not serve, which
// grants less than was asked and never more.
func (s *Service) unmint(ctx context.Context, g store.Grant) {
	ctx = context.WithoutCancel(ctx)
	err := s.db.Tx(ctx, func(q store.Querier) error {
		if _, err := s.hold(ctx, q, g); err != nil {
			return err
		}
		if err := s.revokeIn(ctx, q, g); err != nil {
			return err
		}
		_, err := s.publicRow(ctx, q, g, false)
		return err
	})
	if err != nil {
		slog.ErrorContext(ctx, "shares: take back a public link the bucket did not stamp",
			"share_id", g.ID, "error", err)
	}
}

// publicity is what a public grant's object is decided through: the grants
// table, which holds the object's row and reads the other grants on it, and
// the bucket, which carries the ACL. The service's routes and pass 7 share
// it, so a revoke and an expiry read one rule for when an object stops
// being public.
type publicity struct {
	store        store.Shares
	publisher    Publisher
	bucketPrefix string
}

// hold locks the row a public grant's prefix names, until the transaction
// ends, and answers it. Every write of a public grant takes it before it
// reads the other grants on the object, so two of them on one object wait
// for each other and the second reads what the first committed. A grant
// that is not public, and a prefix that names no row, hold nothing.
func (p publicity) hold(ctx context.Context, q store.Querier, g store.Grant) (store.File, error) {
	if g.GranteeKind != store.GranteePublic {
		return store.File{}, nil
	}
	f, err := p.store.Hold(ctx, q, g.Owner, g.PathPrefix)
	if missing(err) {
		return store.File{}, nil
	}
	if err != nil {
		return store.File{}, err
	}
	return f, nil
}

// markedElsewhere reports whether a live public grant other than g names the
// object g names, which then stays marked when g is revoked. A g with no id
// is no grant, so any live public grant on the object answers true.
func (p publicity) markedElsewhere(ctx context.Context, q store.Querier, g store.Grant) (bool, error) {
	held, err := p.store.Covering(ctx, q, g.Owner, g.PathPrefix)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(held, func(h store.Grant) bool {
		return h.ID != g.ID && h.GranteeKind == store.GranteePublic && h.PathPrefix == g.PathPrefix
	}), nil
}

// publicRow marks the object a public grant's prefix names, and answers the
// row it wrote. A prefix that names a subtree rather than one object, or
// names nothing yet, marks nothing: publicity is a property of an object's
// row, derived from a grant and never from a path (spec 008).
func (p publicity) publicRow(ctx context.Context, q store.Querier, g store.Grant, public bool) (store.File, error) {
	if g.GranteeKind != store.GranteePublic {
		return store.File{}, nil
	}
	f, err := p.store.MarkPublic(ctx, q, g.Owner, g.PathPrefix, public)
	if missing(err) {
		return store.File{}, nil
	}
	if err != nil {
		return store.File{}, err
	}
	return f, nil
}

// stamp puts the bucket's public-read ACL on the object a public grant
// covers, or takes it off. An object no row named, and a build with no
// bucket bound, stamp nothing.
//
// A store that holds no object ACLs answers ErrNotSupported, which spec 003
// has a caller carry on from: the row is marked, a read of the object is the
// presigned redirect, and whether the world reads it directly is the bucket
// policy's, which the operator sets and arcad does not. There is no ACL to
// put on, so there is none to take off either.
//
// A clear of a key the bucket does not hold is done: an object that is not
// there carries no ACL, and refusing would keep the last public grant on a
// row whose bytes are gone from ever clearing it.
func (p publicity) stamp(ctx context.Context, f store.File, public bool) error {
	if p.publisher == nil || f.ObjectID == "" {
		return nil
	}
	err := p.publisher.SetPublic(ctx, f.ObjectID.Key(p.bucketPrefix), public)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, blob.ErrNotSupported):
		slog.InfoContext(ctx, "shares: the store holds no object ACLs; the row is marked and the bucket is not",
			"object_id", f.ObjectID, "public", public)
		return nil
	case !public && errors.Is(err, blob.ErrNotFound):
		slog.WarnContext(ctx, "shares: the bucket does not hold the object whose public flag is cleared",
			"object_id", f.ObjectID)
		return nil
	default:
		slog.ErrorContext(ctx, "shares: stamp the object's public flag", "object_id", f.ObjectID, "public", public, "error", err)
		return api.Refuse(api.CodeStorageUnavailable, "the object's public flag was not stamped")
	}
}

// ListLinks answers GET /v1/shares/links: the token grants on a space.
//
// The Link kind has no list action in the vocabulary of spec 006, so a
// listing of a space's links asks link.read for the prefix it lists, which
// is the whole space.
func (s *Service) ListLinks(w http.ResponseWriter, r *http.Request) {
	owner, page, err := s.listing(r)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	res := authorizer.Link{Owner: owner}.Resource()
	decision, err := s.authorizer.Decide(r.Context(), authorizer.ActionLinkRead, res)
	if err != nil {
		api.WriteError(w, r, api.FromAuth(err))
		return
	}
	// The answer may leave subtrees out of the page (spec 028): a link
	// whose prefix is at or under one of them is not listed.
	omit, err := omitted(decision)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	rows, err := s.store.ListTokens(r.Context(), s.db.Querier(), owner, page.cursor, page.limit+1, omit)
	if err != nil {
		api.WriteError(w, r, fmt.Errorf("shares: the links of %q: %w", owner, err))
		return
	}
	trimmed, next := api.Paginate(rows, page.limit, func(g store.Grant) string { return g.ID })
	api.WritePage(w, views(trimmed), next)
}

// RevokeLink answers DELETE /v1/shares/links/{id}.
//
// The next redemption of the token is a not-found, with no sweep in
// between: the token read filters the status in its own statement.
func (s *Service) RevokeLink(w http.ResponseWriter, r *http.Request) {
	g, err := s.tokenGrant(r)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	res := authorizer.Link{ID: g.ID, Owner: g.Owner, Path: g.PathPrefix}.Resource()
	if _, err := s.authorizer.Lookup(r.Context(), authorizer.ActionLinkRevoke, res); err != nil {
		api.WriteError(w, r, api.Refused(err, noLink(r.PathValue("id"))))
		return
	}
	if err := s.withdraw(r.Context(), g); err != nil {
		api.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// withdraw revokes a public grant, and clears the publicity it stamped when
// it is the last live public grant on the object. While another names it,
// the object stays marked and stamped for that one, and the revoke is the
// only write, in the transaction that read the others.
//
// The last one clears the ACL before it revokes: a bucket that will not
// answer leaves the grant standing and the caller retrying, which grants no
// more than before, while revoking first and failing to clear would leave an
// object readable that no grant covers.
//
// The row is held before the others are read (hold), so two revokes of the
// last two links on one object do not both read the other as live and both
// leave the object public. The row's flag is cleared in that transaction,
// and a bucket that will not clear has it put back (remark): the row then
// says public for as long as the bucket's ACL does.
func (s *Service) withdraw(ctx context.Context, g store.Grant) error {
	if g.GranteeKind != store.GranteePublic {
		return s.revoke(ctx, g)
	}
	var object store.File
	last := false
	err := s.db.Tx(ctx, func(q store.Querier) error {
		if _, err := s.hold(ctx, q, g); err != nil {
			return err
		}
		marked, err := s.markedElsewhere(ctx, q, g)
		if err != nil {
			return err
		}
		if marked {
			return s.revokeIn(ctx, q, g)
		}
		last = true
		object, err = s.publicRow(ctx, q, g, false)
		return err
	})
	if err != nil {
		return fmt.Errorf("shares: withdraw the public link: %w", err)
	}
	if !last {
		return nil
	}
	if err := s.stamp(ctx, object, false); err != nil {
		s.remark(ctx, g)
		return err
	}
	return s.revoke(ctx, g)
}

// remark puts back the flag a revoke cleared when the bucket would not clear
// the ACL, on a context that outlives the request. A database that will not is
// logged; the caller still reads the unavailable store, and the retry clears
// both.
func (s *Service) remark(ctx context.Context, g store.Grant) {
	ctx = context.WithoutCancel(ctx)
	err := s.db.Tx(ctx, func(q store.Querier) error {
		_, err := s.publicRow(ctx, q, g, true)
		return err
	})
	if err != nil {
		slog.ErrorContext(ctx, "shares: put back the public flag the bucket did not clear",
			"share_id", g.ID, "error", err)
	}
}

// Counter answers the link count of spec 012's overview through that spec's
// seam. It is one method over one query, and it is here rather than in
// internal/admin because the token grants are this spec's table: a package
// that counted them from outside would carry a second reading of what a live
// link is.
type Counter struct{ store store.Shares }

// LinkCounts answers the counter the node binds.
func LinkCounts(queries store.Shares) Counter { return Counter{store: queries} }

// Counts answers the live link count of each space named, leaving out a
// space that holds none. The page's owners go together, so an overview of a
// hundred spaces costs one query.
func (c Counter) Counts(ctx context.Context, q store.Querier, owners []string) (map[string]int64, error) {
	return c.store.CountLinks(ctx, q, owners)
}

// noLink is the one answer a link that is not there and a link this caller
// may not see share, which is what keeps a denied revoke from saying that the
// id resolves (spec 015, criterion 25).
func noLink(id string) error {
	return api.Refuse(api.CodeNotFound, "there is no link %q", id)
}

// tokenGrant reads the grant a link route's {id} names, and refuses a
// subject grant with the answer a missing one gets: the two kinds ask two
// actions, and a grant reached through the wrong route is not one that route
// knows.
func (s *Service) tokenGrant(r *http.Request) (store.Grant, error) {
	g, err := s.store.Get(r.Context(), s.db.Querier(), r.PathValue("id"))
	switch {
	case missing(err):
		return store.Grant{}, noLink(r.PathValue("id"))
	case err != nil:
		return store.Grant{}, fmt.Errorf("shares: read the link: %w", err)
	case g.GranteeKind == store.GranteeSubject:
		return store.Grant{}, api.Refuse(api.CodeNotFound,
			"the grant %q is a subject's, and a grant is revoked at its own route", g.ID)
	}
	return g, nil
}

// meta is what a viewer needs before it fetches anything.
type meta struct {
	Kind       string `json:"kind"`
	Owner      string `json:"owner"`
	PathPrefix string `json:"path_prefix"`
}

// LinkMeta answers GET /v1/shares/links/{token}/meta.
func (s *Service) LinkMeta(w http.ResponseWriter, r *http.Request) {
	noReferrer(w)
	link, _, err := s.redeem(r, "")
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	httpjson.Write(w, http.StatusOK, meta{
		Kind: link.GranteeKind, Owner: link.Owner, PathPrefix: link.PathPrefix,
	})
}

// entry is one object of a link's listing. It is the object body of spec
// 013 without the fields a holder of a link has no use for.
type entry struct {
	Path         string `json:"path"`
	Size         int64  `json:"size"`
	Checksum     string `json:"checksum"`
	ChecksumKind string `json:"checksum_kind"`
	ContentType  string `json:"content_type"`
	Modified     string `json:"modified"`
}

// LinkList answers GET /v1/shares/links/{token}: the subtree the token
// names, paginated.
func (s *Service) LinkList(w http.ResponseWriter, r *http.Request) {
	noReferrer(w)
	page, err := pageOf(r)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	link, decision, err := s.redeem(r, "")
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	// The answer to link.read may leave subtrees out of the listing
	// (spec 028).
	omit, err := omitted(decision)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	rows, err := s.store.Subtree(r.Context(), s.db.Querier(), link.Owner, link.PathPrefix, page.cursor, page.limit+1, omit)
	if err != nil {
		api.WriteError(w, r, fmt.Errorf("shares: the subtree of a link: %w", err))
		return
	}
	trimmed, next := api.Paginate(rows, page.limit, func(f store.File) string { return f.Path })
	out := make([]entry, 0, len(trimmed))
	for _, f := range trimmed {
		out = append(out, entry{
			Path: f.Path, Size: f.SizeBytes, Checksum: f.Checksum,
			ChecksumKind: string(f.ChecksumKind), ContentType: f.ContentType,
			Modified: f.UpdatedAt.UTC().Format(time.RFC3339),
		})
	}
	api.WritePage(w, out, next)
}

// LinkFile answers GET /v1/shares/links/{token}/files/{path...}: one object
// under the subtree the token names.
//
// Serving is confined to the grant: only paths the prefix covers, and reads
// only, because a token grant carries read. What a read looks like once it
// is allowed is spec 005's, which this route reaches through ObjectReader.
func (s *Service) LinkFile(w http.ResponseWriter, r *http.Request) {
	noReferrer(w)
	path := r.PathValue("path")
	if err := object.CheckPath(path); err != nil {
		// A path this server does not accept names no object, and a link
		// route says nothing more than that about what it holds.
		api.WriteError(w, r, notFound())
		return
	}
	link, _, err := s.redeem(r, path)
	if err != nil {
		api.WriteError(w, r, err)
		return
	}
	if s.reader == nil {
		api.WriteError(w, r, api.Refuse(api.CodeNotImplemented,
			"the read path of spec 005 is not bound in this build"))
		return
	}
	if err := s.reader.ServeObject(w, r, link.Owner, path); err != nil {
		api.WriteError(w, r, err)
	}
}

// redeem is the order the three token routes work in, which is fixed.
//
// The token is resolved first, and a token that names nothing live is a
// not-found before any question is asked. A path outside the grant's prefix
// is the same answer. Only then is link.read asked, with the resolved
// grant's id, its owner and the path, and an empty subject, because these
// routes carry no bearer: that is the one exception to invariant 5 of spec
// 001, and the asking half still holds.
//
// A deny is a not-found rather than a refusal, so an operator that turned
// public reading off is indistinguishable from a token that never existed.
//
// It answers the decision beside the link, because the listing reads the
// answer's limits off it.
func (s *Service) redeem(r *http.Request, path string) (store.Grant, auth.Decision, error) {
	token := r.PathValue("token")
	if token == "" {
		return store.Grant{}, auth.Decision{}, notFound()
	}
	link, err := s.store.ByToken(r.Context(), s.db.Querier(), token)
	switch {
	case missing(err):
		return store.Grant{}, auth.Decision{}, notFound()
	case err != nil:
		return store.Grant{}, auth.Decision{}, fmt.Errorf("shares: resolve a link token: %w", err)
	}
	asked := link.PathPrefix
	if path != "" {
		if !covers(link.PathPrefix, path) {
			return store.Grant{}, auth.Decision{}, notFound()
		}
		asked = path
	}
	res := authorizer.Link{ID: link.ID, Owner: link.Owner, Path: asked}.Resource()
	decision, err := s.authorizer.Lookup(r.Context(), authorizer.ActionLinkRead, res)
	if err != nil {
		refusal := api.FromAuth(err)
		if refusal.Code == api.CodeNotFound {
			// A deny answers exactly what an unknown token answers, developer
			// detail included. The endpoint's reason is worth reading on every
			// other route, but here it would say that this token resolved,
			// which is the one fact these three routes withhold.
			return store.Grant{}, auth.Decision{}, notFound()
		}
		return store.Grant{}, auth.Decision{}, refusal
	}
	return link, decision, nil
}

// omitted reads limits.omit off the answer a listing was admitted by: the
// subtrees it leaves out (spec 028). Limits this server cannot read are no
// decision, which is the answer a byte limit it cannot read gets on a write.
func omitted(d auth.Decision) ([]string, error) {
	limits, err := auth.ReadLimits(d.Limits)
	if err != nil {
		slog.Error("shares: read the answer's limits", "error", err)
		return nil, api.Refuse(api.CodeStorageUnavailable, "could not read the answer's limits")
	}
	return limits.Omit, nil
}

// noReferrer keeps the token out of the next request a browser makes. The
// three link routes are the only ones whose URL carries a secret, so they
// are the only ones that set it.
func noReferrer(w http.ResponseWriter) { w.Header().Set(HeaderReferrerPolicy, NoReferrer) }

// notFound is the one answer every refusal of a link route gives: an unknown
// token, a revoked one, an expired one, a path outside the grant, and a
// denied link.read are indistinguishable, so a caller learns nothing about
// what the space holds by asking.
//
// It names neither the token nor the path it arrived on. The token is a path
// segment of these three routes, so a detail built from the URL would put the
// capability in the developer detail, which is the field an error log and a
// trace carry (spec 015).
func notFound() error {
	return api.Refuse(api.CodeNotFound, "this token names no link this server serves")
}

// tokenKind reads the kind a create asks for.
func tokenKind(kind string) (string, error) {
	switch kind {
	case "", store.GranteeLink:
		return store.GranteeLink, nil
	case store.GranteePublic:
		return store.GranteePublic, nil
	default:
		return "", api.Refuse(api.CodeInvalidField,
			"the kind is %q; a token grant is %q or %q", kind, store.GranteeLink, store.GranteePublic).About("kind")
	}
}

// readOnly refuses a token grant that would carry more than read. It is the
// one code of spec 013 written for this rule, because a link that granted a
// write would be a credential anyone who saw the URL could write with.
func readOnly(permission string) error {
	if permission == "" || auth.Permission(permission) == auth.PermissionRead {
		return nil
	}
	return api.Refuse(api.CodeLinkReadOnly,
		"the link asks for %q, and a token grant carries %q", permission, auth.PermissionRead).About("permission")
}
