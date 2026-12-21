// SPDX-FileCopyrightText: 2026 Latere AI
// SPDX-License-Identifier: MIT

package files

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"latere.ai/x/arca/internal/blob"
	"latere.ai/x/arca/internal/store"
)

// publish marks a path public in both stores, which is what the first public
// link on it does (internal/shares).
func (h *harness) publish(t *testing.T, path string) store.File {
	t.Helper()
	row, held := h.read(t, path)
	if !held {
		t.Fatalf("nothing is at %s", path)
	}
	row.IsPublic = true
	h.store.files[key(h.owner, path)] = row
	if err := h.objects.SetPublic(t.Context(), row.ObjectID.Key("arca/"), true); err != nil {
		t.Fatal(err)
	}
	return row
}

// public lists the objects that carry the ACL.
func (h *harness) public() []string {
	var out []string
	for _, k := range h.objects.Keys() {
		if h.objects.Public(k) {
			out = append(out, k)
		}
	}
	return out
}

// TestAPublicPathServesOnlyTheContentItNames: every write that puts another
// object at a public path moves the ACL to it, so the content it replaced
// needs a token again and the new content needs none.
func TestAPublicPathServesOnlyTheContentItNames(t *testing.T) {
	const path = "files/logo.png"
	for name, tc := range map[string]struct {
		limits string
		write  func(t *testing.T, h *harness) int
	}{
		"a write": {"", func(t *testing.T, h *harness) int {
			return h.put(t, path, "new").Code
		}},
		"a write that keeps no version": {`{"versions":false}`, func(t *testing.T, h *harness) int {
			return h.put(t, path, "new").Code
		}},
		"a version restored": {"", func(t *testing.T, h *harness) int {
			return h.post(t, path, `{"restore_version":1}`).Code
		}},
		"a version restored that keeps no version": {`{"versions":false}`, func(t *testing.T, h *harness) int {
			return h.post(t, path, `{"restore_version":1}`).Code
		}},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seed(t, path, "first")
			h.seed(t, path, "second")
			h.publish(t, path)
			h.asked.limits = tc.limits
			if status := tc.write(t, h); status != http.StatusOK {
				t.Fatalf("the write answered %d", status)
			}
			row, _ := h.read(t, path)
			if got, want := fmt.Sprint(h.public()), fmt.Sprint([]string{row.ObjectID.Key("arca/")}); got != want {
				t.Errorf("the public objects are %s, want %s, the one the path names", got, want)
			}
		})
	}
}

// revoking clears the row's mark while the bucket puts an ACL on, which is
// the revoke of the last public link landing between a write's commit and
// its stamp.
type revoking struct {
	blob.Store
	run func()
}

func (r *revoking) SetPublic(ctx context.Context, key string, public bool) error {
	if run := r.run; run != nil && public {
		r.run = nil
		run()
	}
	return r.Store.SetPublic(ctx, key, public)
}

// TestAWriteAgainstARevokeLeavesNothingPublic: the link was revoked while
// the write moved the ACL, and no object of the path carries one after.
func TestAWriteAgainstARevokeLeavesNothingPublic(t *testing.T) {
	const path = "files/logo.png"
	b := &revoking{}
	h := newHarness(t, func(o *Options) { b.Store = o.Bucket; o.Bucket = b })
	h.seed(t, path, "first")
	h.publish(t, path)
	b.run = func() {
		row, _ := h.read(t, path)
		row.IsPublic = false
		h.store.files[key(h.owner, path)] = row
	}
	if w := h.put(t, path, "new"); w.Code != http.StatusOK {
		t.Fatalf("the write answered %d: %s", w.Code, w.Body)
	}
	if got := h.public(); len(got) != 0 {
		t.Errorf("a revoked path left %v public", got)
	}
}
