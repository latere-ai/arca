// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package uploads

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"latere.ai/x/arca/internal/api"
	"latere.ai/x/arca/internal/blob"
)

// Two requests that close one session, at the point where the first has read
// the session's row and not yet written: the bucket call between the two.

// between runs one function the first time the bucket assembles or aborts,
// which is a second request arriving while the first is under way.
type between struct {
	blob.Store
	run func()
}

func (b *between) once() {
	if run := b.run; run != nil {
		b.run = nil
		run()
	}
}

func (b *between) CompleteMultipart(ctx context.Context, key, uploadID string, parts []blob.Part) (blob.Object, error) {
	b.once()
	return b.Store.CompleteMultipart(ctx, key, uploadID, parts)
}

func (b *between) AbortMultipart(ctx context.Context, key, uploadID string) error {
	b.once()
	return b.Store.AbortMultipart(ctx, key, uploadID)
}

// newRacing is the harness over a bucket a second request can be put into.
func newRacing(t *testing.T) (*harness, *between) {
	t.Helper()
	b := &between{}
	return newHarness(t, func(o *Options) { b.Store = o.Bucket; o.Bucket = b }), b
}

// TestASessionGivesItsBytesBackOnce: two aborts of one session, and an abort
// against the pass that sweeps an expired one, return its declared bytes to
// the space once.
func TestASessionGivesItsBytesBackOnce(t *testing.T) {
	for name, close := range map[string]func(t *testing.T, h *harness, id string){
		"two aborts": func(t *testing.T, h *harness, id string) {
			if w := h.call(t, http.MethodDelete, "/v1/uploads/"+id, nil); w.Code != http.StatusNoContent {
				t.Fatalf("the second abort answered %d: %s", w.Code, w.Body)
			}
		},
		"an abort and the sweep": func(t *testing.T, h *harness, _ string) {
			if _, err := h.service.Sweep(t.Context(), nil, h.clock.Add(TTL), false); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			h, b := newRacing(t)
			session := h.open(t, "files/a.bin", 1024)
			b.run = func() {
				if w := h.call(t, http.MethodDelete, "/v1/uploads/"+session.ID, nil); w.Code != http.StatusNoContent {
					t.Fatalf("the first abort answered %d: %s", w.Code, w.Body)
				}
				// Bytes the space is charged for whatever becomes of the session.
				h.store.usage[h.owner] = 5000
			}
			close(t, h, session.ID)
			if held := h.store.usage[h.owner]; held != 5000 {
				t.Errorf("the space is charged %d bytes, want 5000", held)
			}
		})
	}
}

// TestOneCompletionTakesASession: a completion sent twice writes one row,
// charges the space once, and leaves the object that row names in the
// bucket, whatever the second one asked of the path.
func TestOneCompletionTakesASession(t *testing.T) {
	for name, tc := range map[string]struct {
		headers []string
		want    string
	}{
		"create only":     {[]string{api.HeaderIfNoneMatch, "*"}, api.CodePreconditionFailed},
		"no precondition": {nil, api.CodeNotFound},
	} {
		t.Run(name, func(t *testing.T) {
			h, b := newRacing(t)
			session := h.open(t, "files/a.bin", 1024)
			part := h.upload(t, session, 1, "the bytes")
			var first *httptest.ResponseRecorder
			b.run = func() { first = h.finish(t, session, []string{part}, tc.headers...) }
			second := h.finish(t, session, []string{part}, tc.headers...)
			if first.Code != http.StatusCreated {
				t.Fatalf("the first completion answered %d: %s", first.Code, first.Body)
			}
			if got := code(t, second); got != tc.want {
				t.Errorf("the second completion is %q, want %q", got, tc.want)
			}
			row, err := h.store.Get(t.Context(), nil, h.owner, "files/a.bin")
			if err != nil {
				t.Fatal(err)
			}
			if _, held := h.objects.Bytes(row.ObjectID.Key("arca/")); !held {
				t.Error("the bucket does not hold the object the row names")
			}
			if len(h.store.versions) != 0 {
				t.Errorf("one content left %d versions", len(h.store.versions))
			}
			if held := h.store.usage[h.owner]; held != row.SizeBytes {
				t.Errorf("the space holds %d bytes and is charged %d", row.SizeBytes, held)
			}
		})
	}
}

// TestACompletionWhoseSessionWasClosedLeavesNothing: a session aborted while
// its parts were assembled is gone for the completion too, and the object
// nothing names leaves with it.
func TestACompletionWhoseSessionWasClosedLeavesNothing(t *testing.T) {
	h, b := newRacing(t)
	session := h.open(t, "files/a.bin", 1024)
	part := h.upload(t, session, 1, "the bytes")
	key := h.sessions(t, session.ID).ObjectID.Key("arca/")
	b.run = func() {
		if _, err := h.store.DeleteSession(t.Context(), nil, session.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got := code(t, h.finish(t, session, []string{part})); got != api.CodeNotFound {
		t.Errorf("the completion of a closed session is %q", got)
	}
	if _, err := h.store.Get(t.Context(), nil, h.owner, "files/a.bin"); err == nil {
		t.Error("the completion of a closed session wrote a row")
	}
	if _, held := h.objects.Bytes(key); held {
		t.Error("the assembled object of a closed session is still in the bucket")
	}
}
