// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package shares_test

import (
	"context"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"latere.ai/x/pkg/authz/stub"

	"latere.ai/x/arca/authorizer"
	"latere.ai/x/arca/internal/api"
	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/shares"
	"latere.ai/x/arca/internal/store"
	"latere.ai/x/arca/object"
)

// mint asks for one token grant on a subtree.
func mint(t *testing.T, h *harness, prefix, kind string) shares.Link {
	t.Helper()
	body := map[string]any{"owner": "me", "path_prefix": prefix}
	if kind != "" {
		body["kind"] = kind
	}
	w := h.do(t, http.MethodPost, "/v1/shares/links", "alice", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST /v1/shares/links = %d: %s", w.Code, w.Body)
	}
	var link shares.Link
	if err := json.Unmarshal(w.Body.Bytes(), &link); err != nil {
		t.Fatalf("the body is not a link: %v\n%s", err, w.Body)
	}
	return link
}

// anObject writes one live path the link routes read.
func anObject(h *harness, path string) store.File {
	f := store.File{
		Owner: h.subject("alice"), Path: path, ObjectID: object.NewID(),
		CreatedBy: h.subject("alice"), ContentType: "application/pdf", SizeBytes: 48213,
		Checksum: strings.Repeat("9", 64), ChecksumKind: object.ChecksumSHA256,
		UpdatedAt: time.Date(2026, 9, 18, 10, 2, 11, 0, time.UTC),
	}
	h.table.file(f)
	return f
}

// TestTheLinkURLCarriesTheBasePath is criterion 8 of spec 027: the one URL
// the core writes is written under the base path the surface is served at,
// so a link minted by a hosted installation is redeemed at the prefix that
// installation answers under rather than at the root of the version.
//
// The redemption is driven as well as read, because a URL nothing answers at
// is the failure this test exists to catch.
func TestTheLinkURLCarriesTheBasePath(t *testing.T) {
	const base = "/v1/storage"
	h := newHarness(t, func(o *shares.Options) { o.BasePath = base })
	anObject(h, "files/reports/q3.pdf")

	body := map[string]any{"owner": "me", "path_prefix": "files/reports"}
	w := h.do(t, http.MethodPost, base+"/shares/links", "alice", body)
	if w.Code != http.StatusCreated {
		t.Fatalf("POST %s/shares/links = %d: %s", base, w.Code, w.Body)
	}
	var link shares.Link
	if err := json.Unmarshal(w.Body.Bytes(), &link); err != nil {
		t.Fatalf("the body is not a link: %v\n%s", err, w.Body)
	}
	if want := base + "/shares/links/" + link.Token; link.URL != want {
		t.Fatalf("the link is redeemed at %q, want %q", link.URL, want)
	}
	if redeemed := h.do(t, http.MethodGet, link.URL+"/meta", "", nil); redeemed.Code != http.StatusOK {
		t.Fatalf("the URL the mint answered is %s and reading it answered %d: %s",
			link.URL, redeemed.Code, redeemed.Body)
	}
}

// TestMintingALinkAnswersTheTokenOnce: the token is the capability, and this
// is the one shape that carries it.
func TestMintingALinkAnswersTheTokenOnce(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")

	if link.GranteeKind != store.GranteeLink || link.Permission != "read" {
		t.Errorf("the link is %+v", link.Grant)
	}
	if link.Grantee != "" {
		t.Errorf("a token grant names the grantee %q; the token is the grantee", link.Grantee)
	}
	if len(link.Token) != shares.TokenLength {
		t.Errorf("the token is %d characters, want %d", len(link.Token), shares.TokenLength)
	}
	if link.URL != "/v1/shares/links/"+link.Token {
		t.Errorf("the link is redeemed at %q", link.URL)
	}

	asked := h.asked()
	if len(asked) != 1 || asked[0].Action != authorizer.ActionLinkCreate {
		t.Fatalf("the route asked %v", asked)
	}
	if got := asked[0].Resource.String("path"); got != "files/reports" {
		t.Errorf("the question's path is %q", got)
	}
	if asked[0].Resource.Kind != authorizer.KindLink {
		t.Errorf("the resource is a %q", asked[0].Resource.Kind)
	}

	entries := h.ledger.all()
	if len(entries) != 1 || entries[0].Action != shares.ActionShareCreated {
		t.Fatalf("minting a link appended %+v", entries)
	}
	if entries[0].Detail["grantee_kind"] != store.GranteeLink {
		t.Errorf("a link is a grant, and its event's detail is %v", entries[0].Detail)
	}

	// Every listing drops it. There is no route that reads a token back out
	// of the database (spec 015).
	page := pageOf[shares.Grant](t, h.do(t, http.MethodGet, "/v1/shares/links", "alice", nil))
	if len(page.Entries) != 1 {
		t.Fatalf("the space holds %+v", page.Entries)
	}
	if page.Entries[0].Token != "" {
		t.Errorf("the listing carries the token %q", page.Entries[0].Token)
	}
	if !strings.Contains(h.do(t, http.MethodGet, "/v1/shares/links", "alice", nil).Body.String(), link.ID) {
		t.Error("the listing does not name the link")
	}
}

// TestALinkThatWouldGrantMoreThanReadingIsRefused is criterion 4: a token
// grant carries read, and a create asking for more is link_read_only.
func TestALinkThatWouldGrantMoreThanReadingIsRefused(t *testing.T) {
	h := newHarness(t)
	for _, permission := range []string{"write", "manage"} {
		w := h.do(t, http.MethodPost, "/v1/shares/links", "alice", map[string]any{
			"owner": "me", "path_prefix": "files/reports", "permission": permission,
		})
		if got := refusalOf(t, w); got != api.CodeLinkReadOnly {
			t.Errorf("a link asking for %q = %q %d", permission, got, w.Code)
		}
	}
	w := h.do(t, http.MethodPost, "/v1/shares/links", "alice", map[string]any{
		"owner": "me", "path_prefix": "files/reports", "kind": "subject",
	})
	if got := refusalOf(t, w); got != api.CodeInvalidField {
		t.Errorf("a token grant of a kind that is not one = %q", got)
	}
	if len(h.table.grants) != 0 {
		t.Error("a refused create wrote a grant")
	}
}

// TestTheTokenCarriesTheEntropySpec015Requires: 256 bits from the system
// random source, rendered base64url, and never the same twice.
func TestTheTokenCarriesTheEntropySpec015Requires(t *testing.T) {
	h := newHarness(t)
	seen := map[string]bool{}
	for range 16 {
		token := mint(t, h, "files/reports", "").Token
		raw, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			t.Fatalf("the token %q is not base64url: %v", token, err)
		}
		if len(raw) != shares.TokenBytes {
			t.Fatalf("the token carries %d bytes, want %d", len(raw), shares.TokenBytes)
		}
		if seen[token] {
			t.Fatalf("the token %q was minted twice", token)
		}
		seen[token] = true
	}
}

// TestTheThreeRoutesRedeemATokenWithNoBearer is criterion 5b: a resolvable
// token asks link.read with the grant's id, its owner and the path, and an
// empty subject.
func TestTheThreeRoutesRedeemATokenWithNoBearer(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	object := anObject(h, "files/reports/q3.pdf")
	anObject(h, "files/reports-archive/2025.pdf")
	h.endpoint.ClearRequests()

	meta := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/meta", "", nil)
	if meta.Code != http.StatusOK {
		t.Fatalf("the meta route = %d: %s", meta.Code, meta.Body)
	}
	var named struct {
		Kind       string `json:"kind"`
		Owner      string `json:"owner"`
		PathPrefix string `json:"path_prefix"`
	}
	if err := json.Unmarshal(meta.Body.Bytes(), &named); err != nil {
		t.Fatal(err)
	}
	if named.Kind != store.GranteeLink || named.Owner != h.subject("alice") || named.PathPrefix != "files/reports" {
		t.Errorf("the meta is %+v", named)
	}
	if got := meta.Header().Get(shares.HeaderReferrerPolicy); got != shares.NoReferrer {
		t.Errorf("a link response carries Referrer-Policy %q", got)
	}

	asked := h.asked()
	if len(asked) != 1 || asked[0].Action != authorizer.ActionLinkRead {
		t.Fatalf("the meta route asked %v", asked)
	}
	if asked[0].Subject != "" || asked[0].Issuer != "" {
		t.Errorf("the question carries the subject %q; a link route has none", asked[0].Subject)
	}
	if asked[0].Resource.ID != link.ID || asked[0].Resource.String("owner") != h.subject("alice") {
		t.Errorf("the question is about %+v", asked[0].Resource)
	}

	listing := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token, "", nil)
	if listing.Code != http.StatusOK {
		t.Fatalf("the listing route = %d: %s", listing.Code, listing.Body)
	}
	page := pageOf[map[string]any](t, listing)
	if len(page.Entries) != 1 {
		t.Fatalf("the listing is %+v", page.Entries)
	}
	if page.Entries[0]["path"] != object.Path {
		t.Errorf("the listing carries %v", page.Entries[0])
	}
	if page.Entries[0]["checksum"] != object.Checksum || page.Entries[0]["content_type"] != object.ContentType {
		t.Errorf("the entry is %v", page.Entries[0])
	}

	file := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/files/"+object.Path, "", nil)
	if file.Code != http.StatusOK {
		t.Fatalf("the file route = %d: %s", file.Code, file.Body)
	}
	if h.reader.owner != h.subject("alice") || h.reader.path != object.Path {
		t.Errorf("the read path was asked for %q of %q", h.reader.path, h.reader.owner)
	}
	if got := file.Header().Get(shares.HeaderReferrerPolicy); got != shares.NoReferrer {
		t.Errorf("a link response carries Referrer-Policy %q", got)
	}
}

// TestATokenThatResolvesToNothingIsNotFoundBeforeAnyQuestion is criterion 5:
// an unknown, a revoked, and an expired token are one answer, and no
// authorizer is asked about any of them.
func TestATokenThatResolvesToNothingIsNotFoundBeforeAnyQuestion(t *testing.T) {
	h := newHarness(t)
	revoked := mint(t, h, "files/reports", "")
	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+revoked.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke = %d: %s", w.Code, w.Body)
	}
	past := time.Now().Add(-time.Minute)
	expired := h.table.put(store.Grant{
		Owner: h.subject("alice"), PathPrefix: "files/reports", GranteeKind: store.GranteeLink,
		Permission: "read", Token: "t0ken-expired", CreatedBy: h.subject("alice"), ExpiresAt: &past,
	})
	_ = expired
	h.endpoint.ClearRequests()

	for _, token := range []string{"t0ken-unknown", revoked.Token, "t0ken-expired"} {
		for _, path := range []string{"", "/meta", "/files/files/reports/q3.pdf"} {
			w := h.do(t, http.MethodGet, "/v1/shares/links/"+token+path, "", nil)
			if got := refusalOf(t, w); got != api.CodeNotFound {
				t.Errorf("the token %q at %q = %q %d", token, path, got, w.Code)
			}
		}
	}
	if asked := h.asked(); len(asked) != 0 {
		t.Errorf("a token that resolves to nothing asked %v", asked)
	}
}

// TestALinkServesNothingOutsideItsPrefix is criterion 6.
func TestALinkServesNothingOutsideItsPrefix(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	anObject(h, "files/reports-archive/2025.pdf")
	anObject(h, "files/elsewhere.txt")
	h.endpoint.ClearRequests()

	// A relative segment and a leading slash do not reach a handler at all:
	// the router cleans the path and answers a redirect, so what is left to
	// refuse here is a path that is covered by nothing and a path no server
	// accepts.
	for _, path := range []string{
		"files/reports-archive/2025.pdf",
		"files/elsewhere.txt",
		"files/reports/%00.pdf",
	} {
		w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/files/"+path, "", nil)
		if got := refusalOf(t, w); got != api.CodeNotFound {
			t.Errorf("a path outside the grant, %q, = %q %d", path, got, w.Code)
		}
	}
	if h.reader.asked != 0 {
		t.Errorf("the read path was reached %d times for a path outside the grant", h.reader.asked)
	}
	if asked := h.asked(); len(asked) != 0 {
		t.Errorf("a path outside the grant asked %v", asked)
	}
}

// TestAnAuthorizerThatDeniesLinkReadStopsEveryLink is criterion 5b's second
// half: an installation that wants no public reading denies one action, and
// the deny is indistinguishable from a token that never existed.
func TestAnAuthorizerThatDeniesLinkReadStopsEveryLink(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	anObject(h, "files/reports/q3.pdf")
	h.endpoint.SetRules(stub.Rule{
		Subject: "*", Action: authorizer.ActionLinkRead, Resource: "*", Allow: false,
		Reason: "this installation serves no public links",
	})
	for _, path := range []string{"", "/meta", "/files/files/reports/q3.pdf"} {
		w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+path, "", nil)
		if got := refusalOf(t, w); got != api.CodeNotFound {
			t.Errorf("a denied link at %q = %q %d", path, got, w.Code)
		}
	}
	if h.reader.asked != 0 {
		t.Error("the read path ran after a deny")
	}
}

// TestRevokingALinkStopsTheNextRedemption is criterion 7 in the unit tier:
// read, revoke, read again, with no sweep in between.
func TestRevokingALinkStopsTheNextRedemption(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	if w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/meta", "", nil); w.Code != http.StatusOK {
		t.Fatalf("before the revoke the meta route = %d", w.Code)
	}

	w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil)
	if w.Code != http.StatusNoContent {
		t.Fatalf("DELETE /v1/shares/links/{id} = %d: %s", w.Code, w.Body)
	}
	if got := refusalOf(t, h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/meta", "", nil)); got != api.CodeNotFound {
		t.Errorf("after the revoke the meta route = %q", got)
	}
	entries := h.ledger.all()
	if len(entries) != 2 || entries[1].Action != shares.ActionShareRevoked {
		t.Fatalf("the revoke appended %+v", entries)
	}
	if entries[1].Detail["grantee_kind"] != store.GranteeLink {
		t.Errorf("the detail is %v", entries[1].Detail)
	}
}

// TestAPublicGrantMarksTheObjectItNames: the public kind differs from the
// link kind in two respects, and this is the second. Publicity is a property
// of the object's row, derived from the grant and never from the path.
func TestAPublicGrantMarksTheObjectItNames(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	link := mint(t, h, object.Path, store.GranteePublic)

	if link.GranteeKind != store.GranteePublic {
		t.Fatalf("the grant is a %q", link.GranteeKind)
	}
	if !h.table.public(object.Path) {
		t.Error("the object's row is not marked public")
	}
	key := object.ObjectID.Key("arca/")
	if public, stamped := h.bucket.stamped(key); !stamped || !public {
		t.Errorf("the bucket holds %t, %t for %q", public, stamped, key)
	}
	meta := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/meta", "", nil)
	if !strings.Contains(meta.Body.String(), store.GranteePublic) {
		t.Errorf("the meta does not say the link is public: %s", meta.Body)
	}

	// The revoke clears both, and the ACL goes before the row, so a bucket
	// that will not answer leaves the grant standing rather than leaving an
	// object readable that no grant covers.
	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke = %d: %s", w.Code, w.Body)
	}
	if h.table.public(object.Path) {
		t.Error("the object's row is still marked public")
	}
	if public, _ := h.bucket.stamped(key); public {
		t.Error("the bucket still holds the public ACL")
	}
}

// TestAPublicGrantOverASubtreeMarksNoObject: a prefix that names a subtree
// rather than one object marks nothing, because there is no one object to
// mark.
func TestAPublicGrantOverASubtreeMarksNoObject(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	mint(t, h, "files/reports", store.GranteePublic)
	if h.table.public(object.Path) {
		t.Error("a grant over the subtree marked an object inside it")
	}
	if _, stamped := h.bucket.stamped(object.ObjectID.Key("arca/")); stamped {
		t.Error("a grant over the subtree stamped an object inside it")
	}
}

// linkRead reads one object through a token, with no bearer.
func linkRead(t *testing.T, h *harness, link shares.Link, path string) *httptest.ResponseRecorder {
	t.Helper()
	return h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/files/"+path, "", nil)
}

// liveLinks answers the token grants the space's listing shows, by kind.
func liveLinks(t *testing.T, h *harness) map[string]int {
	t.Helper()
	w := h.do(t, http.MethodGet, "/v1/shares/links", "alice", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("GET /v1/shares/links = %d: %s", w.Code, w.Body)
	}
	kinds := map[string]int{}
	for _, g := range pageOf[shares.Grant](t, w).Entries {
		kinds[g.GranteeKind]++
	}
	return kinds
}

// askPublic asks for a public link over one path and answers the response,
// whatever it is.
func askPublic(t *testing.T, h *harness, path string) *httptest.ResponseRecorder {
	t.Helper()
	return h.do(t, http.MethodPost, "/v1/shares/links", "alice", map[string]any{
		"owner": "me", "path_prefix": path, "kind": store.GranteePublic,
	})
}

// TestARefusedStampLeavesNoLinkBehind: a create the bucket will not stamp is
// an unavailable store, and it takes back what its transaction wrote. No
// live grant is left whose token nobody was given, the row is not marked
// public, and a read of the object through another link answers as it did
// before the attempt rather than redirecting.
func TestARefusedStampLeavesNoLinkBehind(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	folder := mint(t, h, "files/reports", "")
	if w := linkRead(t, h, folder, object.Path); w.Code != http.StatusOK {
		t.Fatalf("before the attempt the link read = %d: %s", w.Code, w.Body)
	}

	h.bucket.fail = errors.New("the bucket is not answering")
	w := askPublic(t, h, object.Path)
	if got := refusalOf(t, w); got != api.CodeStorageUnavailable {
		t.Errorf("a bucket that will not stamp = %q %d", got, w.Code)
	}
	if strings.Contains(w.Body.String(), "token") {
		t.Errorf("the refusal carries a token: %s", w.Body)
	}

	if got := liveLinks(t, h); got[store.GranteePublic] != 0 || got[store.GranteeLink] != 1 {
		t.Errorf("after the refused stamp the space lists %v", got)
	}
	if h.table.public(object.Path) {
		t.Error("the row is marked public over an object the bucket would not stamp")
	}
	if _, stamped := h.bucket.stamped(object.ObjectID.Key("arca/")); stamped {
		t.Error("the bucket holds an ACL for a create it refused")
	}
	if w := linkRead(t, h, folder, object.Path); w.Code != http.StatusOK {
		t.Errorf("after the refused stamp the link read = %d, want what it answered before", w.Code)
	}

	// The create and its undoing are both in the log, under one id, so a
	// consumer that read the create reads that the grant is gone.
	entries := h.ledger.all()
	if len(entries) != 3 || entries[1].Action != shares.ActionShareCreated || entries[2].Action != shares.ActionShareRevoked {
		t.Fatalf("the log holds %+v", entries)
	}
	if entries[1].Detail["share_id"] != entries[2].Detail["share_id"] {
		t.Errorf("the revoke names %v and the create %v", entries[2].Detail["share_id"], entries[1].Detail["share_id"])
	}

	// Once the bucket answers, the same create succeeds.
	h.bucket.fail = nil
	if w := askPublic(t, h, object.Path); w.Code != http.StatusCreated {
		t.Fatalf("the retry = %d: %s", w.Code, w.Body)
	}
	if public, _ := h.bucket.stamped(object.ObjectID.Key("arca/")); !public || !h.table.public(object.Path) {
		t.Error("the retry did not mark the object public")
	}
}

// TestAClientThatLeavesDuringTheStampLeavesNothingHalfDone: the request ends
// while the bucket is asked. A create is taken back as one the bucket refused
// is, and a revoke leaves the row saying what the bucket still holds.
func TestAClientThatLeavesDuringTheStampLeavesNothingHalfDone(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	key := object.ObjectID.Key("arca/")

	ctx, leave := context.WithCancel(t.Context())
	h.bucket.before = leave
	h.doOn(ctx, t, http.MethodPost, "/v1/shares/links", "alice", map[string]any{
		"owner": "me", "path_prefix": object.Path, "kind": store.GranteePublic,
	})
	if got := liveLinks(t, h); got[store.GranteePublic] != 0 {
		t.Errorf("a create whose client left keeps %d live public links", got[store.GranteePublic])
	}
	if h.table.public(object.Path) {
		t.Error("the row is marked public over an object that was not stamped")
	}

	link := mint(t, h, object.Path, store.GranteePublic)
	ctx, leave = context.WithCancel(t.Context())
	h.bucket.before = leave
	h.doOn(ctx, t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil)
	if public, _ := h.bucket.stamped(key); !public || !h.table.public(object.Path) {
		t.Errorf("a revoke whose client left: the bucket's ACL is %v and the row's mark %v, want both on",
			public, h.table.public(object.Path))
	}
}

// TestALinkTakenBackLeavesNoACLWhoeverPutItOn: a create whose stamp the
// request did not see answered is taken back, and the ACL is on the object
// already, because the bucket did what was asked or the reconciler settled
// the object by the row the create had marked. The ACL comes off with the
// link.
func TestALinkTakenBackLeavesNoACLWhoeverPutItOn(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	key := object.ObjectID.Key("arca/")

	ctx, leave := context.WithCancel(t.Context())
	h.bucket.before = func() {
		if err := h.bucket.SetPublic(t.Context(), key, true); err != nil {
			t.Error(err)
		}
		leave()
	}
	h.doOn(ctx, t, http.MethodPost, "/v1/shares/links", "alice", map[string]any{
		"owner": "me", "path_prefix": object.Path, "kind": store.GranteePublic,
	})
	if got := liveLinks(t, h); got[store.GranteePublic] != 0 || h.table.public(object.Path) {
		t.Errorf("the create left %d public links and the mark %v", got[store.GranteePublic], h.table.public(object.Path))
	}
	if public, _ := h.bucket.stamped(key); public {
		t.Error("the object carries the ACL of a link that was taken back")
	}
}

// TestRevokingOneOfTwoPublicLinksKeepsTheMark: an object stays public for
// as long as a live public link names it. The revoke of one of two leaves
// the row marked and the ACL on, so the other link reads as before, and the
// revoke of the last clears both.
func TestRevokingOneOfTwoPublicLinksKeepsTheMark(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	key := object.ObjectID.Key("arca/")
	folder := mint(t, h, "files/reports", "")
	first := mint(t, h, object.Path, store.GranteePublic)
	second := mint(t, h, object.Path, store.GranteePublic)

	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+first.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke of the first = %d: %s", w.Code, w.Body)
	}
	if kept, _ := h.table.held(first.ID); kept.Status != store.GrantRevoked {
		t.Errorf("the first grant is %q after its revoke", kept.Status)
	}
	if !h.table.public(object.Path) {
		t.Error("the revoke of one link cleared the mark another live link holds")
	}
	if public, _ := h.bucket.stamped(key); !public {
		t.Error("the revoke of one link took the ACL off an object another live link holds")
	}
	if w := linkRead(t, h, second, object.Path); w.Code != http.StatusFound {
		t.Errorf("the second link now reads %d, want what it answered before", w.Code)
	}
	if got := liveLinks(t, h); got[store.GranteePublic] != 1 {
		t.Errorf("after one revoke the space lists %v", got)
	}

	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+second.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke of the second = %d: %s", w.Code, w.Body)
	}
	if h.table.public(object.Path) {
		t.Error("the revoke of the last link left the row marked")
	}
	if public, _ := h.bucket.stamped(key); public {
		t.Error("the revoke of the last link left the ACL on")
	}
	if w := linkRead(t, h, folder, object.Path); w.Code != http.StatusOK {
		t.Errorf("after the last revoke a link read = %d, want the private answer", w.Code)
	}
}

// TestOnlyTheFirstAndTheLastPublicLinkCallTheBucket: the first public link
// on an object stamps it and the revoke of the last clears it. A link made
// or revoked while another live one names the object changes neither, so
// it makes no bucket call and a bucket that is not answering does not stop
// it.
func TestOnlyTheFirstAndTheLastPublicLinkCallTheBucket(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	key := object.ObjectID.Key("arca/")
	first := mint(t, h, object.Path, store.GranteePublic)

	h.bucket.fail = errors.New("the bucket is not answering")
	second := mint(t, h, object.Path, store.GranteePublic)
	if got := liveLinks(t, h); got[store.GranteePublic] != 2 {
		t.Errorf("after the second link the space lists %v", got)
	}
	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+first.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke of one of two = %d: %s", w.Code, w.Body)
	}
	if !h.table.public(object.Path) {
		t.Error("the row is not marked while a live link names it")
	}
	if public, _ := h.bucket.stamped(key); !public {
		t.Error("the ACL is off while a live link names the object")
	}

	// The last revoke clears the bucket, so it waits for one that answers.
	w := h.do(t, http.MethodDelete, "/v1/shares/links/"+second.ID, "alice", nil)
	if got := refusalOf(t, w); got != api.CodeStorageUnavailable {
		t.Errorf("the last revoke with the bucket refusing = %q %d", got, w.Code)
	}
	h.bucket.fail = nil
	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+second.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the retry = %d: %s", w.Code, w.Body)
	}
	if public, _ := h.bucket.stamped(key); public || h.table.public(object.Path) {
		t.Error("the last revoke did not clear the object")
	}
}

// TestARefusedClearLeavesTheLinkAndItsMark is the revoke's half. The bucket
// is cleared before the grant is revoked, and a bucket that will not clear
// leaves the grant live and its row still marked, matching the ACL the
// bucket still holds, so the retry finds what the first attempt found.
func TestARefusedClearLeavesTheLinkAndItsMark(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	link := mint(t, h, object.Path, store.GranteePublic)
	key := object.ObjectID.Key("arca/")

	h.bucket.fail = errors.New("the bucket is not answering")
	w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil)
	if got := refusalOf(t, w); got != api.CodeStorageUnavailable {
		t.Errorf("a bucket that will not clear = %q %d", got, w.Code)
	}
	if kept, _ := h.table.held(link.ID); kept.Status != store.GrantActive {
		t.Error("the grant was revoked over an object the bucket still serves")
	}
	if !h.table.public(object.Path) {
		t.Error("the row reads as private over an object the bucket still serves")
	}
	if public, _ := h.bucket.stamped(key); !public {
		t.Error("the fake bucket lost its ACL")
	}
	if w := linkRead(t, h, link, object.Path); w.Code != http.StatusFound {
		t.Errorf("the link now reads %d, want what it answered before", w.Code)
	}

	h.bucket.fail = nil
	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the retry = %d: %s", w.Code, w.Body)
	}
	if public, _ := h.bucket.stamped(key); public || h.table.public(object.Path) {
		t.Error("the retry did not clear the object")
	}
}

// TestAStoreWithoutObjectACLsStillMakesAPublicLink: a store that holds no
// object ACLs answers ErrNotSupported, which spec 003 has a caller carry on
// from. The grant and the row's mark are written, nothing is stamped, and
// the revoke clears the row the same way. Whether the world can read the
// object directly is then the bucket policy's, which the operator sets.
func TestAStoreWithoutObjectACLsStillMakesAPublicLink(t *testing.T) {
	h := newHarness(t)
	object := anObject(h, "files/reports/q3.pdf")
	h.bucket.fail = fmt.Errorf("blob: set public %q: %w", "arca/key", blob.ErrNotSupported)

	link := mint(t, h, object.Path, store.GranteePublic)
	if !h.table.public(object.Path) {
		t.Error("the row is not marked public")
	}
	if _, stamped := h.bucket.stamped(object.ObjectID.Key("arca/")); stamped {
		t.Error("a store without object ACLs recorded one")
	}
	if w := linkRead(t, h, link, object.Path); w.Code != http.StatusFound {
		t.Errorf("the public object read through its link = %d", w.Code)
	}

	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke = %d: %s", w.Code, w.Body)
	}
	if h.table.public(object.Path) {
		t.Error("the revoke left the row marked public")
	}
	if kept, _ := h.table.held(link.ID); kept.Status != store.GrantRevoked {
		t.Errorf("the grant is %q after the revoke", kept.Status)
	}
}

// TestAnUndoThatFailsStillAnswersUnavailable: when the database will not
// take back what a refused stamp left, the answer is still the unavailable
// store and the failure goes to the log. What remains is a row marked over
// an object the bucket does not serve, which grants less than was asked.
func TestAnUndoThatFailsStillAnswersUnavailable(t *testing.T) {
	boom := errors.New("the connection went away")
	t.Run("create", func(t *testing.T) {
		h := newHarness(t)
		object := anObject(h, "files/reports/q3.pdf")
		h.bucket.fail = errors.New("the bucket is not answering")
		h.db.failTx, h.db.failFrom = boom, 2
		if got := refusalOf(t, askPublic(t, h, object.Path)); got != api.CodeStorageUnavailable {
			t.Errorf("a create whose undo failed = %q", got)
		}
		if _, stamped := h.bucket.stamped(object.ObjectID.Key("arca/")); stamped {
			t.Error("the bucket holds an ACL for a create it refused")
		}
	})
	t.Run("revoke", func(t *testing.T) {
		h := newHarness(t)
		object := anObject(h, "files/reports/q3.pdf")
		link := mint(t, h, object.Path, store.GranteePublic)
		h.bucket.fail = errors.New("the bucket is not answering")
		h.db.failTx, h.db.failFrom = boom, h.db.opened+2
		w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil)
		if got := refusalOf(t, w); got != api.CodeStorageUnavailable {
			t.Errorf("a revoke whose undo failed = %q", got)
		}
		if kept, _ := h.table.held(link.ID); kept.Status != store.GrantActive {
			t.Error("the grant was revoked over an object the bucket still serves")
		}
	})
}

// TestARevokeThatCannotReadTheOtherLinksChangesNothing: whether a revoke
// clears the object is read from the other live links, and a read that fails
// leaves the grant, the row and the ACL as they were for the retry.
func TestARevokeThatCannotReadTheOtherLinksChangesNothing(t *testing.T) {
	for name, fail := range map[string]func(*table, error){
		"the row cannot be held":         func(tb *table, err error) { tb.failHold = err },
		"the other links cannot be read": func(tb *table, err error) { tb.failCovering = err },
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			object := anObject(h, "files/reports/q3.pdf")
			link := mint(t, h, object.Path, store.GranteePublic)
			fail(h.table, errors.New("the connection went away"))
			if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil); w.Code < http.StatusInternalServerError {
				t.Fatalf("the revoke = %d: %s", w.Code, w.Body)
			}
			if kept, _ := h.table.held(link.ID); kept.Status != store.GrantActive {
				t.Errorf("the grant is %q", kept.Status)
			}
			if public, _ := h.bucket.stamped(object.ObjectID.Key("arca/")); !public || !h.table.public(object.Path) {
				t.Error("the object was cleared by a revoke that failed")
			}
		})
	}
}

// TestTheFileRouteNeedsTheReadPathOfSpec005: a build that binds none
// registers the route and says so, which is the phase this spec lands in.
func TestTheFileRouteNeedsTheReadPathOfSpec005(t *testing.T) {
	h := newHarness(t, func(o *shares.Options) { o.Reader = nil })
	link := mint(t, h, "files/reports", "")
	anObject(h, "files/reports/q3.pdf")
	w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/files/files/reports/q3.pdf", "", nil)
	if got := refusalOf(t, w); got != api.CodeNotImplemented {
		t.Errorf("the file route with no read path bound = %q %d", got, w.Code)
	}
}

// TestAReadPathThatRefusesIsAnsweredInTheEnvelope: the reader's refusal is
// the answer, and one that is not a refusal says nothing of itself.
func TestAReadPathThatRefusesIsAnsweredInTheEnvelope(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	anObject(h, "files/reports/q3.pdf")
	h.reader.fail = api.Refuse(api.CodeNotFound, "there is no object at that path")
	w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/files/files/reports/q3.pdf", "", nil)
	if got := refusalOf(t, w); got != api.CodeNotFound {
		t.Errorf("a read path that refused = %q %d", got, w.Code)
	}
}

// TestASubjectGrantIsNotRevokedThroughTheLinkRoute: the two kinds ask two
// actions, so each route knows one kind.
func TestASubjectGrantIsNotRevokedThroughTheLinkRoute(t *testing.T) {
	h := newHarness(t)
	held := h.table.put(store.Grant{
		Owner: h.subject("alice"), PathPrefix: "files/reports", GranteeKind: store.GranteeSubject,
		Grantee: h.subject("carol"), Permission: "read", CreatedBy: h.subject("alice"),
	})
	w := h.do(t, http.MethodDelete, "/v1/shares/links/"+held.ID, "alice", nil)
	if got := refusalOf(t, w); got != api.CodeNotFound {
		t.Errorf("a subject grant through the link route = %q", got)
	}
	if kept, _ := h.table.held(held.ID); kept.Status != store.GrantActive {
		t.Error("the grant was revoked through a route that does not know it")
	}
	if got := refusalOf(t, h.do(t, http.MethodDelete, "/v1/shares/links/01J8NOBODY", "alice", nil)); got != api.CodeNotFound {
		t.Errorf("a link that is not there = %q", got)
	}
}

// TestALinkRouteRefusesWhatItCannotServe walks the remaining refusals: a
// listing that cannot be paged, a subtree the store will not answer, and a
// store that cannot resolve a token.
func TestALinkRouteRefusesWhatItCannotServe(t *testing.T) {
	boom := errors.New("the connection went away")
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")

	if got := refusalOf(t, h.do(t, http.MethodGet, "/v1/shares/links?limit=0", "alice", nil)); got != api.CodeInvalidField {
		t.Errorf("a page of no links = %q", got)
	}
	if got := refusalOf(t, h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"?limit=0", "", nil)); got != api.CodeInvalidField {
		t.Errorf("a listing of no rows = %q", got)
	}
	h.table.failSubtree = boom
	w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token, "", nil)
	if got := refusalOf(t, w); got != api.CodeInternal {
		t.Errorf("a subtree the store will not answer = %q %d", got, w.Code)
	}
	h.table.failSubtree = nil
	h.table.failList = boom
	if got := refusalOf(t, h.do(t, http.MethodGet, "/v1/shares/links", "alice", nil)); got != api.CodeInternal {
		t.Errorf("a listing the store will not answer = %q", got)
	}
	h.table.failList = nil
	h.table.failGet = boom
	if got := refusalOf(t, h.do(t, http.MethodDelete, "/v1/shares/links/"+link.ID, "alice", nil)); got != api.CodeInternal {
		t.Errorf("a link the store will not read = %q", got)
	}
}

// TestADeniedLinkCreateMintsNothing: the question comes before the act.
func TestADeniedLinkCreateMintsNothing(t *testing.T) {
	h := newHarness(t)
	h.endpoint.SetRules(stub.Rule{Subject: "*", Action: "*", Resource: "*", Allow: false, Reason: "not yours"})
	w := h.do(t, http.MethodPost, "/v1/shares/links", "alice", map[string]any{
		"owner": "me", "path_prefix": "files/reports",
	})
	if got := refusalOf(t, w); got != api.CodeForbidden {
		t.Fatalf("a denied create = %q %d", got, w.Code)
	}
	if len(h.table.grants) != 0 {
		t.Error("a denied create minted a token")
	}
}

// TestALinkCreateRefusesABodyThatNamesNoSubtree: the request rules of the
// grant route hold here too, because the prefix is the same field.
func TestALinkCreateRefusesABodyThatNamesNoSubtree(t *testing.T) {
	h := newHarness(t)
	for _, c := range []struct {
		name string
		body map[string]any
		code string
	}{
		{"no subtree", map[string]any{"owner": "me"}, api.CodeMissingField},
		{"a subtree in no plane", map[string]any{"owner": "me", "path_prefix": "reports"}, api.CodeUnknownPlane},
		{"an expiry that is not a time", map[string]any{
			"owner": "me", "path_prefix": "files/reports", "expires_at": "tomorrow",
		}, api.CodeInvalidField},
		{"a field this endpoint does not know", map[string]any{
			"owner": "me", "path_prefix": "files/reports", "grantee": "somebody",
		}, api.CodeUnknownField},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := h.do(t, http.MethodPost, "/v1/shares/links", "alice", c.body)
			if got := refusalOf(t, w); got != c.code {
				t.Errorf("the refusal is %q, want %q: %s", got, c.code, w.Body)
			}
		})
	}
}

// TestALinkRouteWithNoTokenIsNotFound: the router hands a token of some
// shape to every one of the three, so this is the guard and not the rule.
func TestALinkRouteWithNoTokenIsNotFound(t *testing.T) {
	h := newHarness(t)
	w := httptest.NewRecorder()
	h.service.LinkMeta(w, httptest.NewRequest(http.MethodGet, "/v1/shares/links//meta", nil))
	if w.Code != http.StatusNotFound {
		t.Errorf("a redemption of no token = %d", w.Code)
	}
}

// TestARefusedRedemptionNamesNoToken is the second half of criterion 5b and
// spec 015's rule about the token: the three redemption routes carry the
// capability in their path, so a refusal built from the URL would copy it
// into the developer detail, which is the field an error log and a trace
// record. Every cause answers one fixed sentence instead, which also makes
// a token that never existed, a revoked one, an expired one, a path outside
// the grant and a denied link.read one answer rather than five.
func TestARefusedRedemptionNamesNoToken(t *testing.T) {
	h := newHarness(t)
	anObject(h, "files/reports/q3.pdf")
	revoked := mint(t, h, "files/reports", "")
	if w := h.do(t, http.MethodDelete, "/v1/shares/links/"+revoked.ID, "alice", nil); w.Code != http.StatusNoContent {
		t.Fatalf("the revoke = %d: %s", w.Code, w.Body)
	}
	past := time.Now().Add(-time.Minute)
	h.table.put(store.Grant{
		Owner: h.subject("alice"), PathPrefix: "files/reports", GranteeKind: store.GranteeLink,
		Permission: "read", Token: "t0ken-expired", CreatedBy: h.subject("alice"), ExpiresAt: &past,
	})
	live := mint(t, h, "files/reports", "")
	denied := mint(t, h, "files/reports", "")

	cases := []struct{ cause, token, path string }{
		{"a token that never existed", "t0ken-unknown", "/meta"},
		{"a revoked token", revoked.Token, "/meta"},
		{"an expired token", "t0ken-expired", "/meta"},
		{"a path outside the grant", live.Token, "/files/files/elsewhere.txt"},
	}
	const first = "a token that never existed"
	details := map[string]string{}
	for _, c := range cases {
		w := h.do(t, http.MethodGet, "/v1/shares/links/"+c.token+c.path, "", nil)
		if got := refusalOf(t, w); got != api.CodeNotFound {
			t.Errorf("%s = %q %d", c.cause, got, w.Code)
		}
		if body := w.Body.String(); strings.Contains(body, c.token) {
			t.Errorf("%s answered with the token in the body: %s", c.cause, body)
		}
		details[c.cause] = detailOf(t, w)
	}

	h.endpoint.SetRules(stub.Rule{
		Subject: "*", Action: authorizer.ActionLinkRead, Resource: "*", Allow: false,
		Reason: "this installation serves no public links",
	})
	w := h.do(t, http.MethodGet, "/v1/shares/links/"+denied.Token+"/meta", "", nil)
	if got := refusalOf(t, w); got != api.CodeNotFound {
		t.Errorf("a denied link.read = %q %d", got, w.Code)
	}
	if body := w.Body.String(); strings.Contains(body, denied.Token) {
		t.Errorf("a denied link.read answered with the token in the body: %s", body)
	}
	if body := w.Body.String(); strings.Contains(body, "no public links") {
		t.Errorf("a denied link.read named the endpoint's reason: %s", body)
	}
	details["a denied link.read"] = detailOf(t, w)

	for cause, detail := range details {
		if detail != details[first] {
			t.Errorf("%s is told %q, and %s is told %q", cause, detail, first, details[first])
		}
	}
}

// TestARedemptionAnAuthorizerCannotAnswerIsUnavailable: what a redemption
// answers when the question could not be asked is not what it answers to a
// deny. A deny is hidden behind the not-found every other refusal of these
// routes gives; an endpoint that produced no decision is an outage, which
// spec 006 says is never a deny.
func TestARedemptionAnAuthorizerCannotAnswerIsUnavailable(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	h.endpoint.Fail(http.StatusInternalServerError)

	w := h.do(t, http.MethodGet, "/v1/shares/links/"+link.Token+"/meta", "", nil)
	if got := refusalOf(t, w); got != api.CodeAuthorizerUnavailable {
		t.Fatalf("a redemption no authorizer answered = %q %d", got, w.Code)
	}
	if body := w.Body.String(); strings.Contains(body, link.Token) {
		t.Errorf("the refusal names the token: %s", body)
	}
}

// TestEveryAnswerOfTheLinkRoutesIsDownloadOnly is criterion 1 of spec 031
// through the service: the meta, the listing and the file a token names, and
// the refusal each route gives a token that names nothing, carry the three
// headers. A URL alone opens these routes in a browser.
func TestEveryAnswerOfTheLinkRoutesIsDownloadOnly(t *testing.T) {
	h := newHarness(t)
	link := mint(t, h, "files/reports", "")
	object := anObject(h, "files/reports/q3.pdf")

	for _, path := range []string{
		"/v1/shares/links/" + link.Token + "/meta",
		"/v1/shares/links/" + link.Token,
		"/v1/shares/links/" + link.Token + "/files/" + object.Path,
		"/v1/shares/links/t0ken-unknown/meta",
		"/v1/shares/links/t0ken-unknown",
		"/v1/shares/links/t0ken-unknown/files/" + object.Path,
		"/v1/shares/links/" + link.Token + "/files/files/elsewhere/q3.pdf",
	} {
		w := h.do(t, http.MethodGet, path, "", nil)
		header := w.Header()
		if got := header.Get(api.HeaderContentDisposition); got != api.DispositionAttachment {
			t.Errorf("%s answered %d with Content-Disposition %q", path, w.Code, got)
		}
		if got := header.Get(api.HeaderContentTypeOptions); got != api.NoSniff {
			t.Errorf("%s answered %d with X-Content-Type-Options %q", path, w.Code, got)
		}
		if got := header.Get(api.HeaderContentSecurityPolicy); got != api.PolicySandbox {
			t.Errorf("%s answered %d with Content-Security-Policy %q", path, w.Code, got)
		}
		if got := header.Get(shares.HeaderReferrerPolicy); got != shares.NoReferrer {
			t.Errorf("%s answered %d with Referrer-Policy %q", path, w.Code, got)
		}
	}
}

// replace writes other content at a public path the way internal/files does:
// the row keeps its mark and names another object, and the ACL moves to it.
func replace(t *testing.T, h *harness, was store.File) store.File {
	t.Helper()
	now := was
	now.ObjectID, now.IsPublic = object.NewID(), true
	h.table.file(now)
	for id, public := range map[object.ID]bool{was.ObjectID: false, now.ObjectID: true} {
		if err := h.bucket.SetPublic(t.Context(), id.Key("arca/"), public); err != nil {
			t.Fatal(err)
		}
	}
	return now
}

// TestALinkMadeWhileTheObjectIsReplacedStampsNothingElse: the path was
// written between the create's commit and its stamp, so the ACL ends on the
// object the path names and on no other.
func TestALinkMadeWhileTheObjectIsReplacedStampsNothingElse(t *testing.T) {
	h := newHarness(t)
	was := anObject(h, "files/reports/q3.pdf")
	var now store.File
	h.bucket.before = func() { now = replace(t, h, was) }
	mint(t, h, was.Path, store.GranteePublic)
	if public, _ := h.bucket.stamped(was.ObjectID.Key("arca/")); public {
		t.Error("the replaced object carries the ACL")
	}
	if public, _ := h.bucket.stamped(now.ObjectID.Key("arca/")); !public {
		t.Error("the object the path names carries no ACL")
	}
}
