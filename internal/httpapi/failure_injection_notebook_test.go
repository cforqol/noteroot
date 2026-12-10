package httpapi

import (
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"testing"
)

// Failure injection for #249 at the notebook level: every store request of a
// notebook rename and of a notebook delete is failed in turn. After a failure
// the notebook is still under its old slug with its objects whole at the old
// prefix and nothing at the new or archive prefix; a retry then succeeds. After
// a success (the failed request was cleanup only) the objects are whole at the
// new or archive prefix.

var nbKey = regexp.MustCompile(`^[^/]+/(work|play|archived_notebooks/work-\d+)/(.*)$`)

// objectsUnder maps the part of each key after the notebook prefix to its
// bytes, for the keys whose prefix is the given one ("work", "play" or
// "archived_notebooks").
func (h *httpInj) objectsUnder(t *testing.T, prefix string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, k := range h.f.Keys() {
		m := nbKey.FindStringSubmatch(k)
		if m == nil || !strings.HasPrefix(m[1], prefix) {
			continue
		}
		b, _ := h.f.Object(k)
		out[m[2]] = noteID.ReplaceAllString(string(b), "id: X") // ids are random per server
	}
	return out
}

func sameObjects(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

func TestFailureInjection_everyStoreRequestOfANotebookRenameAndDeleteLeavesTheNotebookWholeAndRetryable(t *testing.T) {
	ops := []struct {
		name    string
		prefix  string // where the objects end up
		slug    string // the registry name after a success, "" when gone
		request func(h *httpInj) int
	}{
		{"rename", "play", "play", func(h *httpInj) int {
			return notebookReq(t, h.srv, http.MethodPatch, "/api/v1/notebooks/work", `{"slug":"play"}`).Code
		}},
		{"delete", "archived_notebooks", "", func(h *httpInj) int {
			return notebookReq(t, h.srv, http.MethodDelete, "/api/v1/notebooks/work", "").Code
		}},
	}
	statuses := []struct{ inject, want int }{
		{http.StatusServiceUnavailable, http.StatusServiceUnavailable},
		{http.StatusGatewayTimeout, http.StatusGatewayTimeout},
		{http.StatusForbidden, http.StatusBadGateway},
	}
	for _, op := range ops {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			setup := func() (*httpInj, map[string]string) {
				h := newHTTPInj(t)
				h.put(t, "a.md")
				h.put(t, "sub/b.md")
				return h, h.objectsUnder(t, "work")
			}
			probe, old := setup()
			if len(old) < 2 {
				t.Fatalf("setup: too few objects: %v", old)
			}
			probe.calls.Store(0)
			if code := op.request(probe); code != http.StatusOK {
				t.Fatalf("clean run: %d", code)
			}
			calls := int(probe.calls.Load())
			if calls == 0 {
				t.Fatal("the operation made no store request")
			}
			for _, st := range statuses {
				for n := 1; n <= calls; n++ {
					if st.inject != http.StatusServiceUnavailable && n != 1 && n != calls {
						continue // every request for 503; the other classes at the first and the last
					}
					h, _ := setup()
					h.calls.Store(0)
					h.fail, h.code = int32(n), st.inject
					code := op.request(h)
					h.fail = 0
					when := fmt.Sprintf("status %d at request %d/%d (answer %d)", st.inject, n, calls, code)
					moved := h.objectsUnder(t, op.prefix)
					if code >= 300 {
						if code != st.want {
							t.Fatalf("%s: want the typed %d", when, st.want)
						}
						if _, ok := h.srv.reg.Get("work"); !ok {
							t.Fatalf("%s: the notebook left its slug", when)
						}
						if got := h.objectsUnder(t, "work"); !sameObjects(got, old) {
							t.Fatalf("%s: the objects at the old prefix are not whole: %v", when, got)
						}
						if len(moved) != 0 {
							t.Fatalf("%s: copies left at the new prefix: %v", when, moved)
						}
						if httpDo(t, h.srv, http.MethodGet, "/n/work/note?path=a.md", "", nil).Code != http.StatusOK {
							t.Fatalf("%s: the notebook no longer serves under the old slug", when)
						}
						// a retry afterwards succeeds and moves everything
						if rc := op.request(h); rc != http.StatusOK {
							t.Fatalf("%s: the retry answered %d", when, rc)
						}
						moved = h.objectsUnder(t, op.prefix)
					} else if op.slug != "" {
						if _, ok := h.srv.reg.Get(op.slug); !ok {
							t.Fatalf("%s: the notebook is not under the new slug", when)
						}
					}
					if !sameObjects(moved, old) {
						t.Fatalf("%s: the objects at the new prefix are not whole: %v want %v", when, moved, old)
					}
				}
			}
		})
	}
}
