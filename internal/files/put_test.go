// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package files

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"latere.ai/x/pkg/authz/stub"

	"latere.ai/x/arca/internal/api"
	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/store"
)

// digest is the checksum a put of this content answers.
func digest(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

func TestAPutCreatesThenOverwritesAndAnswersTheChecksumOfTheBytes(t *testing.T) {
	h := newHarness(t)
	w := h.put(t, "files/notes/plan.md", "first")
	if w.Code != http.StatusCreated {
		t.Fatalf("the create answered %d: %s", w.Code, w.Body)
	}
	var created Object
	decode(t, w, &created)
	if created.Checksum != digest("first") || created.ChecksumKind != "sha256" {
		t.Fatalf("the create answered %+v", created)
	}
	if created.Size != 5 || created.ContentType != "text/markdown" {
		t.Fatalf("the create answered %+v", created)
	}
	if got := w.Header().Get(api.HeaderETag); got != `"`+digest("first")+`"` {
		t.Fatalf("the ETag is %q", got)
	}

	again := h.put(t, "files/notes/plan.md", "second")
	if again.Code != http.StatusOK {
		t.Fatalf("the overwrite answered %d: %s", again.Code, again.Body)
	}
	// The bytes of the two writes are two objects, so the superseded ones
	// are still in the bucket behind a version row.
	if got := len(h.objects.Keys()); got != 2 {
		t.Fatalf("two writes left %d objects", got)
	}
	if got := h.store.actions(); len(got) != 2 || got[0] != EventPut || got[1] != EventPut {
		t.Fatalf("the log holds %v", got)
	}
	if held := h.store.usage[h.owner]; held != 11 {
		t.Fatalf("the space holds %d bytes of the eleven two writes put in it", held)
	}
}

func TestAPutIsRefusedWithoutALengthAndAboveTheTwoSizes(t *testing.T) {
	h := newHarness(t)
	// A body that streams off the socket with no declared length cannot be
	// admitted: the store needs the length up front and this server buffers
	// no body to find it.
	chunked := h.request(http.MethodPut, h.object("files/a.md"), strings.NewReader("body"))
	chunked.ContentLength = -1
	if got := code(t, h.send(chunked)); got != api.CodeLengthRequired {
		t.Fatalf("a body with no declared length is %q", got)
	}
	if h.bucket.Calls(blob.MethodPut) != 0 {
		t.Error("a body with no declared length reached the bucket")
	}

	over := h.put(t, "files/a.md", strings.Repeat("x", inlineBytes+1))
	if over.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a body above the inline size answered %d", over.Code)
	}
	if got := code(t, over); got != api.CodeObjectTooLarge {
		t.Fatalf("a body above the inline size is %q", got)
	}
	if !strings.Contains(over.Body.String(), "/v1/uploads") {
		t.Errorf("the refusal does not name the session API:\n%s", over.Body)
	}

	// An installation served under another base names the session route
	// there, the address its callers open.
	based := newHarness(t, func(o *Options) {
		o.Config = configOf(inlineBytes, 1<<20)
		o.Config.BasePath = "/v1/storage"
	})
	if body := based.put(t, "files/a.md", strings.Repeat("x", inlineBytes+1)).Body.String(); !strings.Contains(body, "POST /v1/storage/uploads") {
		t.Errorf("the refusal does not name the session route under the base:\n%s", body)
	}

	small := newHarness(t, func(o *Options) { o.Config = configOf(4, 8) })
	huge := small.put(t, "files/a.md", strings.Repeat("x", 9))
	if got := code(t, huge); got != api.CodeObjectTooLarge {
		t.Fatalf("a body above the largest object is %q", got)
	}
	if strings.Contains(huge.Body.String(), "/v1/uploads") {
		t.Errorf("a body no route accepts was pointed at the session API:\n%s", huge.Body)
	}
	if small.bucket.Calls(blob.MethodPut) != 0 {
		t.Error("a refused write reached the bucket")
	}
}

func TestAWriteWithNeitherPreconditionSucceedsOnAnyPathUnderFiles(t *testing.T) {
	h := newHarness(t)
	for _, path := range []string{
		"files/plan.md", "files/memory/state.json", "files/agents/notes.md", "files/public/logo.png",
	} {
		if w := h.put(t, path, "x"); w.Code != http.StatusCreated {
			t.Errorf("a write of %q answered %d: %s", path, w.Code, w.Body)
		}
	}
}

func TestIfMatchIsACompareAndSwapAndIfNoneMatchIsCreateOnly(t *testing.T) {
	h := newHarness(t)
	h.seed(t, "files/plan.md", "first")

	stale := h.put(t, "files/plan.md", "second", api.HeaderIfMatch, `"`+digest("nothing")+`"`)
	if got := code(t, stale); got != api.CodePreconditionFailed {
		t.Fatalf("a stale If-Match is %q", got)
	}
	fresh := h.put(t, "files/plan.md", "second", api.HeaderIfMatch, `"`+digest("first")+`"`)
	if fresh.Code != http.StatusOK {
		t.Fatalf("a fresh If-Match answered %d: %s", fresh.Code, fresh.Body)
	}
	occupied := h.put(t, "files/plan.md", "third", api.HeaderIfNoneMatch, "*")
	if got := code(t, occupied); got != api.CodePreconditionFailed {
		t.Fatalf("a create-only write onto a live path is %q", got)
	}
	empty := h.put(t, "files/other.md", "third", api.HeaderIfNoneMatch, "*")
	if empty.Code != http.StatusCreated {
		t.Fatalf("a create-only write onto an empty path answered %d: %s", empty.Code, empty.Body)
	}
	weak := h.put(t, "files/plan.md", "fourth", api.HeaderIfMatch, `W/"`+digest("first")+`"`)
	if got := code(t, weak); got != api.CodeInvalidField {
		t.Fatalf("a weak validator is %q", got)
	}
}

func TestACreateOnlyWriteRevivesATrashedPath(t *testing.T) {
	h := newHarness(t)
	h.seed(t, "files/plan.md", "first")
	if w := h.call(t, http.MethodDelete, h.object("files/plan.md"), nil); w.Code != http.StatusNoContent {
		t.Fatalf("the trash answered %d: %s", w.Code, w.Body)
	}
	revived := h.put(t, "files/plan.md", "again", api.HeaderIfNoneMatch, "*")
	if revived.Code != http.StatusCreated {
		t.Fatalf("a create-only write onto a trashed path answered %d: %s", revived.Code, revived.Body)
	}
	// The trashed content became a version, so a revive keeps the history
	// the path had.
	if got := len(h.store.versions); got != 1 {
		t.Fatalf("the revived path holds %d versions", got)
	}
}

func TestAWriteRefusedByTheLedgerLeavesNoRowAndNoBytes(t *testing.T) {
	h := newHarness(t)
	h.endpoint.Allow(stub.Rule{
		Subject: "*", Action: "*", Resource: "*", Allow: true,
		Limits: map[string]any{"quota_bytes": 4},
	})
	w := h.put(t, "files/plan.md", "five!")
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("a write past the answer's limit answered %d: %s", w.Code, w.Body)
	}
	if got := code(t, w); got != api.CodeQuotaExceeded {
		t.Fatalf("a write past the answer's limit is %q", got)
	}
	if _, err := h.store.Get(t.Context(), nil, h.owner, "files/plan.md"); err == nil {
		t.Error("a refused write left a row")
	}
	if got := len(h.objects.Keys()); got != 0 {
		t.Errorf("a refused write left %d objects for the reaper", got)
	}
}

func TestALedgerThatCannotBeWrittenTakesTheWriteDownWithIt(t *testing.T) {
	h := newHarness(t)
	h.ledger.refuse = errors.New("the ledger is unreachable")
	w := h.put(t, "files/plan.md", "first")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("a write whose charge failed answered %d: %s", w.Code, w.Body)
	}
	if got := code(t, w); got != api.CodeStorageUnavailable {
		t.Fatalf("a write whose charge failed is %q", got)
	}
	if _, err := h.store.Get(t.Context(), nil, h.owner, "files/plan.md"); err == nil {
		t.Error("a write whose charge failed left a row")
	}
}

func TestAWriteThatFailsAfterTheBucketLeavesNoRow(t *testing.T) {
	h := newHarness(t)
	h.store.failTx = errors.New("the database is unreachable")
	w := h.put(t, "files/plan.md", "first")
	if w.Code < 500 {
		t.Fatalf("a write whose commit failed answered %d: %s", w.Code, w.Body)
	}
	if _, err := h.store.Get(t.Context(), nil, h.owner, "files/plan.md"); err == nil {
		t.Error("a write whose commit failed left a row")
	}
	// A database that failed does not say whether the row landed, so the
	// bytes are the reaper's, which reads the rows before it removes any.
	if got := len(h.objects.Keys()); got != 1 {
		t.Errorf("a write whose commit failed left %d objects, want its own", got)
	}
}

// lostAnswer commits every transaction and, once lost is set, reports the
// connection dropped, which is what a connection that ends during COMMIT
// leaves.
type lostAnswer struct {
	*memory
	lost bool
}

func (l *lostAnswer) Tx(ctx context.Context, fn func(store.Querier) error) error {
	if err := l.memory.Tx(ctx, fn); err != nil || !l.lost {
		return err
	}
	return errors.New("store: commit: unexpected EOF")
}

// TestAWriteWhoseCommitAnswerWasLostKeepsItsBytes: the caller reads an
// outage, and the rows the database did write still have their objects.
func TestAWriteWhoseCommitAnswerWasLostKeepsItsBytes(t *testing.T) {
	db := &lostAnswer{}
	h := newHarness(t, func(o *Options) { db.memory = o.DB.(*memory); o.DB = db })
	h.seed(t, "files/notes/a.md", "a")
	db.lost = true
	for what, w := range map[string]*httptest.ResponseRecorder{
		"a write":            h.put(t, "files/plan.md", "first"),
		"a copy of a folder": h.post(t, "files/notes", `{"copy_to":"files/copies","recursive":true}`),
	} {
		if got := code(t, w); got != api.CodeStorageUnavailable {
			t.Errorf("%s whose commit answer was lost is %q", what, got)
		}
	}
	for _, path := range []string{"files/plan.md", "files/copies/a.md"} {
		row, err := h.store.Get(t.Context(), nil, h.owner, path)
		if err != nil {
			t.Fatalf("the database holds no row at %s: %v", path, err)
		}
		if _, held := h.objects.Bytes(row.ObjectID.Key("arca/")); !held {
			t.Errorf("the bucket does not hold the object of %s", path)
		}
	}
}

func TestABucketThatRefusesTheWriteIsAnOutageAndNotARefusal(t *testing.T) {
	h := newHarness(t)
	h.bucket.FailNth(blob.MethodPut, 1, errors.New("the bucket is unreachable"))
	w := h.put(t, "files/plan.md", "first")
	if got := code(t, w); got != api.CodeStorageUnavailable {
		t.Fatalf("a bucket that refused the write is %q", got)
	}
}

// codeOf reads the row of the error table an error names, for a case that
// calls a helper rather than a route.
func codeOf(t *testing.T, err error) string {
	t.Helper()
	var refusal *api.Refusal
	if !errors.As(err, &refusal) {
		t.Fatalf("the error names no row of the table: %v", err)
	}
	return refusal.Code
}

// firstRead runs one function once a write has found its path empty.
type firstRead struct {
	store.Files
	run func()
}

func (f *firstRead) GetForUpdate(ctx context.Context, q store.Querier, owner, path string) (store.File, error) {
	row, err := f.Files.GetForUpdate(ctx, q, owner, path)
	if run := f.run; err != nil && run != nil {
		f.run = nil
		run()
	}
	return row, err
}

// TestTwoFirstWritesOfOnePathKeepBothContents: both writers found the path
// empty, and the one that lands second replaces the first one's content as
// any later write does, with its version kept.
func TestTwoFirstWritesOfOnePathKeepBothContents(t *testing.T) {
	const path = "files/plan.md"
	files := &firstRead{}
	h := newHarness(t, func(o *Options) { files.Files = o.Files; o.Files = files })
	files.run = func() {
		if w := h.put(t, path, "first"); w.Code != http.StatusCreated {
			t.Errorf("the first write answered %d: %s", w.Code, w.Body)
		}
	}
	if w := h.put(t, path, "second"); w.Code != http.StatusOK {
		t.Errorf("the second write answered %d, want an overwrite: %s", w.Code, w.Body)
	}
	if row, _ := h.read(t, path); row.Checksum != digest("second") {
		t.Errorf("the path holds %s, want the second content", row.Checksum)
	}
	if got := len(h.store.versions); got != 1 {
		t.Errorf("the path has %d versions, want the first content", got)
	}
	if got, want := h.store.usage[h.owner], int64(len("first")+len("second")); got != want {
		t.Errorf("the space is charged %d bytes, want %d", got, want)
	}
}

// neverThere answers that a path has no row and no room for one, whatever is
// asked, which is a path another client creates and purges without a pause.
type neverThere struct{ store.Files }

func (neverThere) GetForUpdate(context.Context, store.Querier, string, string) (store.File, error) {
	return store.File{}, pgx.ErrNoRows
}

func (neverThere) Insert(context.Context, store.Querier, store.File) (bool, error) { return false, nil }

// TestAFirstWriteStopsTryingAPathThatComesAndGoes: the write ends in an
// outage the caller retries rather than in a request that never answers.
func TestAFirstWriteStopsTryingAPathThatComesAndGoes(t *testing.T) {
	h := newHarness(t, func(o *Options) { o.Files = neverThere{o.Files} })
	if got := code(t, h.put(t, "files/plan.md", "first")); got != api.CodeStorageUnavailable {
		t.Errorf("a first write that never lands is %q", got)
	}
}
