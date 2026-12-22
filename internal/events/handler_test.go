// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package events

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"latere.ai/x/pkg/authz"
	"latere.ai/x/pkg/httpjson"

	"latere.ai/x/arca/internal/store"
)

// fakeGuard is the seam internal/auth fills after spec 006 lands: it answers
// the caller the verifier left on the request and the decision the
// authorizer gave.
type fakeGuard struct {
	caller   string
	decision authz.Decision
	err      error

	action   string
	resource authz.Resource
	asked    int
}

func (g *fakeGuard) Caller(*http.Request) string { return g.caller }

func (g *fakeGuard) Ask(_ *http.Request, action string, resource authz.Resource) (authz.Decision, error) {
	g.asked++
	g.action, g.resource = action, resource
	return g.decision, g.err
}

// fakeLog answers the page the case set and records the query it was asked.
type fakeLog struct {
	Log
	page   Page
	err    error
	query  Query
	tailed int
}

func (l *fakeLog) Tail(_ context.Context, _ store.Querier, t Query) (Page, error) {
	l.tailed++
	l.query = t
	return l.page, l.err
}

// allowed is the answer of an authorizer that says yes and narrows nothing.
func allowed() authz.Decision { return authz.Decision{Allow: true, TTL: authz.DefaultTTL} }

// frame stands in for internal/api's envelope: the status and the user
// sentence of the row this handler named, with the developer detail and the
// fields beside them. The rows are spec 013's table, which internal/api
// holds; the cases here read a status and a code, so the test carries the
// two columns it reads and nothing else.
//
// TestTheTailAnswersEveryRowThroughTheFrame in internal/api drives the same
// handler through the real table, so the pairing below cannot quietly differ
// from the one a caller meets.
func frame(w http.ResponseWriter, _ *http.Request, err error) {
	rows := map[string]int{
		codeUnauthenticated:       http.StatusUnauthorized,
		codeInvalidField:          http.StatusBadRequest,
		codeForbidden:             http.StatusForbidden,
		codeAuthorizerUnavailable: http.StatusServiceUnavailable,
		codeStorageUnavailable:    http.StatusServiceUnavailable,
	}
	var refusal *Error
	if !errors.As(err, &refusal) {
		panic("the handler refused with something that is not a row of the table: " + err.Error())
	}
	status, ok := rows[refusal.Code]
	if !ok {
		panic("the handler named the code " + refusal.Code + ", which is no row this route answers")
	}
	details := map[string]any{"detail": refusal.Detail}
	if len(refusal.Fields) > 0 {
		details["fields"] = refusal.Fields
	}
	httpjson.WriteError(w, status, httpjson.Error{
		Code: refusal.Code, Message: "the sentence of the row is internal/api's", Details: details,
	})
}

// ask drives the handler over one query string and answers the response.
func ask(t *testing.T, log Log, g Guard, query string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/v1/events?"+query, nil)
	w := httptest.NewRecorder()
	Handler(log, &fakeQuerier{}, g, frame).ServeHTTP(w, r)
	return w
}

// errorOf reads the code of an error envelope.
func errorOf(t *testing.T, w *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code    string         `json:"code"`
			Message string         `json:"message"`
			Details map[string]any `json:"details"`
		} `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("the body is %q: %v", w.Body.String(), err)
	}
	if body.Error.Message == "" {
		t.Fatalf("the error carries no sentence: %q", w.Body.String())
	}
	return body.Error.Code
}

func TestTheTailRefusesARequestTheVerifierLeftNoCallerOn(t *testing.T) {
	w := ask(t, &fakeLog{}, &fakeGuard{}, "")
	if w.Code != http.StatusUnauthorized || errorOf(t, w) != "unauthenticated" {
		t.Fatalf("a request with no caller answered %d %s", w.Code, w.Body)
	}
}

func TestTheTailAsksEventReadAboutTheSpaceTheCallerNamed(t *testing.T) {
	for _, c := range []struct {
		name  string
		query string
		want  string
	}{
		{"the caller's own space by default", "", aSpace},
		{"the caller's own space by alias", "owner=me", aSpace},
		{"another space", "owner=" + anotherSpace, anotherSpace},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &fakeGuard{caller: aSpace, decision: allowed()}
			log := &fakeLog{}
			if w := ask(t, log, g, c.query); w.Code != http.StatusOK {
				t.Fatalf("the read answered %d %s", w.Code, w.Body)
			}
			if g.asked != 1 {
				t.Fatalf("the route asked %d times", g.asked)
			}
			if g.action != "event.read" || g.resource.Kind != "Event" {
				t.Fatalf("the route asked %q of a %q", g.action, g.resource.Kind)
			}
			if g.resource.String("owner") != c.want {
				t.Fatalf("the question named %q and the case wants %q", g.resource.String("owner"), c.want)
			}
			if log.query.Owner != c.want {
				t.Fatalf("the query read %q", log.query.Owner)
			}
		})
	}
}

func TestTheTailRefusesACursorOrALimitItCannotRead(t *testing.T) {
	for _, c := range []struct{ name, query, field string }{
		{"a cursor that is no id", "cursor=yesterday", "cursor"},
		{"a cursor before the start of the log", "cursor=-1", "cursor"},
		{"a limit that is no number", "limit=all", "limit"},
		{"a limit of nothing", "limit=0", "limit"},
		{"a limit above the cap", "limit=5000", "limit"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &fakeGuard{caller: aSpace, decision: allowed()}
			log := &fakeLog{}
			w := ask(t, log, g, c.query)
			if w.Code != http.StatusBadRequest || errorOf(t, w) != "invalid_field" {
				t.Fatalf("the request answered %d %s", w.Code, w.Body)
			}
			// The row of invalid_field names the field at fault, so a
			// client shows the caller which one it was.
			if !strings.Contains(w.Body.String(), `"`+c.field+`"`) {
				t.Errorf("the refusal names no field: %s", w.Body)
			}
			// A request that cannot be read is refused before anything is
			// asked of the authorizer or of the store.
			if g.asked != 0 || log.tailed != 0 {
				t.Fatal("a request that could not be read reached the authorizer or the store")
			}
		})
	}
}

func TestTheTailReadsTheCursorAndTheLimitItWasGiven(t *testing.T) {
	log := &fakeLog{}
	if w := ask(t, log, &fakeGuard{caller: aSpace, decision: allowed()}, "cursor=41822&limit=7"); w.Code != http.StatusOK {
		t.Fatalf("the read answered %d %s", w.Code, w.Body)
	}
	if log.query.Cursor != 41822 || log.query.Limit != 7 {
		t.Fatalf("the query reads %+v", log.query)
	}
	log = &fakeLog{}
	_ = ask(t, log, &fakeGuard{caller: aSpace, decision: allowed()}, "")
	if log.query.Limit != DefaultLimit {
		t.Fatalf("a request naming no limit read %d rows", log.query.Limit)
	}
}

func TestTheTailFailsClosedOnAnAuthorizerThatAnswersNothing(t *testing.T) {
	g := &fakeGuard{caller: aSpace, err: errors.New("the endpoint timed out")}
	log := &fakeLog{}
	w := ask(t, log, g, "")
	if w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "authorizer_unavailable" {
		t.Fatalf("an authorizer that answered nothing gave %d %s", w.Code, w.Body)
	}
	if log.tailed != 0 {
		t.Fatal("the log was read without a decision")
	}
}

func TestTheTailRefusesADeny(t *testing.T) {
	for _, c := range []struct{ name, reason, says string }{
		{"a deny with a reason", "the caller is not a member", "the caller is not a member"},
		// A log line that says nothing is a refusal an operator cannot read,
		// so a deny that named no reason still carries a word.
		{"a deny that named none", "", "named no reason"},
	} {
		t.Run(c.name, func(t *testing.T) {
			g := &fakeGuard{caller: aSpace, decision: authz.Decision{Reason: c.reason}}
			log := &fakeLog{}
			w := ask(t, log, g, "owner="+anotherSpace)
			if w.Code != http.StatusForbidden || errorOf(t, w) != "forbidden" {
				t.Fatalf("a deny answered %d %s", w.Code, w.Body)
			}
			if !strings.Contains(w.Body.String(), c.says) {
				t.Errorf("the developer detail is %s", w.Body)
			}
			if log.tailed != 0 {
				t.Fatal("the log was read after a deny")
			}
		})
	}
}

// TestARefusalReadsAsItsRowAndItsDetail: the error a handler hands the frame
// says which row it named, for a log line and for a test that reads one.
func TestARefusalReadsAsItsRowAndItsDetail(t *testing.T) {
	err := error(&Error{Code: codeForbidden, Detail: "event.read: the caller is not a member"})
	if got := err.Error(); got != "forbidden: event.read: the caller is not a member" {
		t.Errorf("the refusal reads %q", got)
	}
}

// Criterion 10 of spec 010: an answer carrying a filter narrows the page,
// and the handler scopes by nothing else. A selector outside the filter is
// an empty page and never a refusal (spec 013).
func TestEventFilter(t *testing.T) {
	for _, c := range []struct {
		name   string
		filter *authz.Filter
		owner  string
		tailed int
	}{
		{"no filter", nil, aSpace, 1},
		{"a filter naming no owner", &authz.Filter{}, aSpace, 1},
		{"a filter that names the space", &authz.Filter{Owners: []string{aSpace}}, aSpace, 1},
		{"a filter that does not", &authz.Filter{Owners: []string{aSpace}}, anotherSpace, 0},
		// A space carries no label, so no space is one a label names.
		{"a filter that names a label", &authz.Filter{Labels: map[string]string{"team": "research"}}, aSpace, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := allowed()
			d.Filter = c.filter
			log := &fakeLog{page: Page{Entries: pageOf(1)}}
			w := ask(t, log, &fakeGuard{caller: aSpace, decision: d}, "owner="+c.owner)
			if w.Code != http.StatusOK {
				t.Fatalf("the read answered %d %s", w.Code, w.Body)
			}
			if log.tailed != c.tailed {
				t.Fatalf("the log was read %d times and the case wants %d", log.tailed, c.tailed)
			}
			var body envelope
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if c.tailed == 0 && len(body.Entries) != 0 {
				t.Fatalf("a selector outside the filter answered %d entries", len(body.Entries))
			}
		})
	}
}

func TestTheTailRendersTheEnvelopeOfSpec013(t *testing.T) {
	held := Event{ID: 41822, Owner: aSpace, Path: "files/reports/q3.pdf", Action: ActionPut,
		Actor: aSpace, Detail: map[string]any{"size": float64(48213)}, At: aMoment}
	log := &fakeLog{page: Page{Entries: []Event{held}, NextCursor: 41822}}
	w := ask(t, log, &fakeGuard{caller: aSpace, decision: allowed()}, "")
	if w.Code != http.StatusOK {
		t.Fatalf("the read answered %d %s", w.Code, w.Body)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("the page is served as %q", ct)
	}
	var body struct {
		Entries []struct {
			ID     int64          `json:"id"`
			Action string         `json:"action"`
			Owner  string         `json:"owner"`
			Path   string         `json:"path"`
			Actor  string         `json:"actor"`
			Detail jsontext.Value `json:"detail"`
			At     string         `json:"at"`
		} `json:"entries"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("the body is %q: %v", w.Body.String(), err)
	}
	got := body.Entries[0]
	if got.ID != 41822 || got.Action != "put" || got.Owner != aSpace || got.Path != held.Path || got.Actor != aSpace {
		t.Fatalf("the entry reads %+v", got)
	}
	if string(got.Detail) != `{"size":48213}` {
		t.Fatalf("the detail reads %s", got.Detail)
	}
	if got.At != aMoment.Format(time.RFC3339) {
		t.Fatalf("the time reads %q", got.At)
	}
	if body.NextCursor != "41822" {
		t.Fatalf("the cursor reads %q, and a consumer sends it back as it stands", body.NextCursor)
	}
}

func TestTheTailAnswersAnArrayAndNoCursorOnTheLastPage(t *testing.T) {
	log := &fakeLog{page: Page{Entries: nil}}
	w := ask(t, log, &fakeGuard{caller: aSpace, decision: allowed()}, "")
	if w.Body.String() != "{\"entries\":[]}\n" {
		t.Fatalf("an empty last page reads %q, and entries is never null", w.Body.String())
	}
}

func TestTheTailAnswersAStoreThatDidNotAnswer(t *testing.T) {
	log := &fakeLog{err: errors.New("the connection went away")}
	w := ask(t, log, &fakeGuard{caller: aSpace, decision: allowed()}, "")
	if w.Code != http.StatusServiceUnavailable || errorOf(t, w) != "storage_unavailable" {
		t.Fatalf("a store that did not answer gave %d %s", w.Code, w.Body)
	}
	// Nothing above 499 names a store, a query, or a key (spec 013).
	for _, word := range []string{"events", "SELECT", "connection", "pgx"} {
		if strings.Contains(w.Body.String(), word) {
			t.Fatalf("the body names %q: %s", word, w.Body)
		}
	}
}

const anotherSpace = "https://issuer.example|9ab3c4d5"

// TestTheTailReadsTheOmissionOffItsAnswer: limits.omit on the answer to
// event.read reaches the query the log is read with, so the omission is in
// the statement and a page is never short for a row it left out. An answer
// with none narrows nothing, and limits this server cannot read are no
// decision: the log is not read at all.
func TestTheTailReadsTheOmissionOffItsAnswer(t *testing.T) {
	for _, c := range []struct {
		name   string
		limits string
		want   []string
	}{
		{"no limits", ``, nil},
		{"limits naming no omission", `{"quota_bytes":5}`, nil},
		{"an omission", `{"omit":["files/team/payroll","files/agents/7c1e"]}`,
			[]string{"files/team/payroll", "files/agents/7c1e"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := allowed()
			d.Limits = jsontext.Value(c.limits)
			log := &fakeLog{page: Page{Entries: pageOf(1)}}
			if w := ask(t, log, &fakeGuard{caller: aSpace, decision: d}, ""); w.Code != http.StatusOK {
				t.Fatalf("the read answered %d %s", w.Code, w.Body)
			}
			if !slices.Equal(log.query.Omit, c.want) {
				t.Errorf("the log was read omitting %v, want %v", log.query.Omit, c.want)
			}
		})
	}
	for _, limits := range []string{`{"omit":"files/team"}`, `{"omit":["files"]}`, `{"omit":["../x"]}`, `{"trash":"no"}`} {
		d := allowed()
		d.Limits = jsontext.Value(limits)
		log := &fakeLog{}
		w := ask(t, log, &fakeGuard{caller: aSpace, decision: d}, "")
		if w.Code != http.StatusServiceUnavailable || errorOf(t, w) != codeStorageUnavailable {
			t.Errorf("an answer whose limits are %s gave %d %s", limits, w.Code, w.Body)
		}
		if log.tailed != 0 {
			t.Errorf("an answer whose limits are %s read the log", limits)
		}
	}
}
