// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package uploads

import (
	"context"
	"net/http"
	"testing"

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
