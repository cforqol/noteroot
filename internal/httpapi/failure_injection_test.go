package httpapi

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"noteroot/internal/objstore/objstoretest"
)

// Failure injection for #249 at the HTTP surface: every request the fake S3
// sees during one operation is failed in turn. Whatever the answer, the
// notebook is wholly as before (an error) or wholly as after (a success of
// an operation whose failed call was only cleanup), and no note is lost.

var noteID = regexp.MustCompile(`id: [0-9A-Z]+`)

type httpInj struct {
	srv   *Server
	f     *objstoretest.FakeS3
	calls atomic.Int32
	sha   map[string]string
	fail  int32 // 1-based request to fail, 0 none
	code  int   // status to answer with
}

func newHTTPInj(t *testing.T) *httpInj {
	t.Helper()
	srv, _ := drillServer(t)
	f := withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	h := &httpInj{srv: srv, f: f}
	f.Inject = func(*http.Request) int {
		n := h.calls.Add(1)
		if h.fail != 0 && n == h.fail {
			return h.code
		}
		return 0
	}
	return h
}

// cache lists the notes of the vault and the entries of the trash.
func (h *httpInj) cache(t *testing.T) []string {
	t.Helper()
	nb, _ := h.srv.reg.Get("work")
	var out []string
	walk := func(prefix, root string) {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || p == root {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			entry := prefix + filepath.ToSlash(rel)
			if !d.IsDir() {
				b, _ := os.ReadFile(p)
				if strings.HasSuffix(p, ".json") {
					b = nil // a sidecar carries a timestamp
				}
				entry += "=" + noteID.ReplaceAllString(string(b), "id: X") // ids are random per server
			}
			out = append(out, entry)
			return nil
		})
	}
	walk("vault:", nb.Layout.Vault())
	walk("trash:", nb.Layout.Trash())
	sort.Strings(out)
	return out
}

// bodies are the note bodies the cache holds, vault and trash.
func (h *httpInj) bodies(t *testing.T) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, e := range h.cache(t) {
		if i := strings.Index(e, "="); i >= 0 && !strings.HasSuffix(e[:i], ".json") {
			out[e[i+1:]] = true
		}
	}
	return out
}

// referencedMissing lists vault and trash entries of the cache that have no
// object in the store.
func (h *httpInj) referencedMissing(t *testing.T) []string {
	t.Helper()
	nb, _ := h.srv.reg.Get("work")
	keys := h.f.Keys()
	has := func(suffix string) bool { return hasKeySuffix(keys, suffix) }
	var miss []string
	_ = filepath.WalkDir(nb.Layout.Vault(), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && strings.HasPrefix(d.Name(), ".") && p != nb.Layout.Vault() {
				return fs.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(nb.Layout.Vault(), p)
		if rel == "index.md" || rel == "note.md" {
			return nil // the fixture's own files were never stored
		}
		if !has("/work/vault/" + escapeKeyPath(filepath.ToSlash(rel))) {
			miss = append(miss, "vault:"+filepath.ToSlash(rel))
		}
		return nil
	})
	ents, _ := os.ReadDir(nb.Layout.Trash())
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".json") && !has("/work/trash/"+e.Name()) {
			miss = append(miss, "trash:"+e.Name())
		}
	}
	return miss
}

type httpOp struct {
	name   string
	setup  func(t *testing.T, h *httpInj)
	run    func(t *testing.T, h *httpInj) *httpResp
	strict bool
}

type httpResp struct {
	code int
	body string
}

func (h *httpInj) do(t *testing.T, method, target, body string, hdr ...map[string]string) *httpResp {
	t.Helper()
	var hh map[string]string
	if len(hdr) > 0 {
		hh = hdr[0]
	}
	rr := httpDo(t, h.srv, method, target, body, hh)
	return &httpResp{rr.Code, rr.Body.String()}
}

func (h *httpInj) put(t *testing.T, path string) {
	t.Helper()
	rr := putNoteReq(t, h.srv, path, "# body of "+path)
	if rr.Code >= 300 {
		t.Fatalf("setup %s: %d %s", path, rr.Code, rr.Body)
	}
	var resp struct{ Sha string }
	_ = json.Unmarshal(rr.Body.Bytes(), &resp)
	if h.sha == nil {
		h.sha = map[string]string{}
	}
	h.sha[path] = resp.Sha
}

// ifMatch is the precondition header of a delete of a note put by setup.
func (h *httpInj) ifMatch(path string) map[string]string {
	return map[string]string{"If-Match": `"` + h.sha[path] + `"`}
}

func (h *httpInj) trashOne(t *testing.T, path string) string {
	t.Helper()
	rr := httpDo(t, h.srv, http.MethodDelete, "/n/work/note?path="+url.QueryEscape(path), "", h.ifMatch(path))
	if rr.Code != http.StatusOK {
		t.Fatalf("setup delete: %d %s", rr.Code, rr.Body)
	}
	return firstTrashName(t, h.srv)
}

func httpOps() []httpOp {
	return []httpOp{
		{
			name:  "note rename",
			setup: func(t *testing.T, h *httpInj) { h.put(t, "a/one.md"); h.put(t, "keep.md") },
			run: func(t *testing.T, h *httpInj) *httpResp {
				return h.do(t, http.MethodPatch, "/n/work/note", `{"from":"a/one.md","to":"b/c/two.md"}`)
			},
			strict: true,
		},
		{
			name:  "folder move",
			setup: func(t *testing.T, h *httpInj) { h.put(t, "a/one.md"); h.put(t, "a/sub/two.md"); h.put(t, "keep.md") },
			run: func(t *testing.T, h *httpInj) *httpResp {
				return h.do(t, http.MethodPatch, "/n/work/folder", `{"from":"a","to":"z/b"}`)
			},
			strict: true,
		},
		{
			name:  "note delete",
			setup: func(t *testing.T, h *httpInj) { h.put(t, "a/one.md"); h.put(t, "keep.md") },
			run: func(t *testing.T, h *httpInj) *httpResp {
				return h.do(t, http.MethodDelete, "/n/work/note?path=a%2Fone.md", "", h.ifMatch("a/one.md"))
			},
			strict: true,
		},
		{
			name:  "folder delete",
			setup: func(t *testing.T, h *httpInj) { h.put(t, "a/one.md"); h.put(t, "a/sub/two.md"); h.put(t, "keep.md") },
			run: func(t *testing.T, h *httpInj) *httpResp {
				return h.do(t, http.MethodDelete, "/n/work/folder?path=a", "")
			},
		},
		{
			name: "note restore",
			setup: func(t *testing.T, h *httpInj) {
				h.put(t, "a/one.md")
				h.put(t, "keep.md")
				h.trashOne(t, "a/one.md")
			},
			run: func(t *testing.T, h *httpInj) *httpResp {
				return h.do(t, http.MethodPost, "/n/work/trash/restore?name="+url.QueryEscape(firstTrashName(t, h.srv)), "")
			},
			strict: true,
		},
		{
			name: "folder restore",
			setup: func(t *testing.T, h *httpInj) {
				h.put(t, "a/one.md")
				h.put(t, "a/sub/two.md")
				h.put(t, "keep.md")
				if rr := httpDo(t, h.srv, http.MethodDelete, "/n/work/folder?path=a", "", nil); rr.Code != http.StatusOK {
					t.Fatalf("setup: %d %s", rr.Code, rr.Body)
				}
			},
			run: func(t *testing.T, h *httpInj) *httpResp {
				return h.do(t, http.MethodPost, "/n/work/trash/restore-folder?path=a", "")
			},
		},
	}
}

func TestFailureInjection_everyStoreRequestOfEveryNoteOperationAnswersTypedAndKeepsTheNotebookWhole(t *testing.T) {
	statuses := []struct{ inject, want int }{
		{http.StatusServiceUnavailable, http.StatusServiceUnavailable},
		{http.StatusGatewayTimeout, http.StatusGatewayTimeout},
		{http.StatusForbidden, http.StatusBadGateway},
	}
	for _, op := range httpOps() {
		t.Run(op.name, func(t *testing.T) {
			t.Parallel()
			probe := newHTTPInj(t)
			op.setup(t, probe)
			probe.calls.Store(0)
			if r := op.run(t, probe); r.code != http.StatusOK {
				t.Fatalf("clean run: %d %s", r.code, r.body)
			}
			calls := int(probe.calls.Load())
			after := probe.cache(t)
			if calls == 0 {
				t.Fatal("the operation made no store request")
			}
			for _, st := range statuses {
				for n := 1; n <= calls; n++ {
					if st.inject != http.StatusServiceUnavailable && n != 1 && n != calls {
						continue // every request for 503; the other classes at the first and the last
					}
					h := newHTTPInj(t)
					op.setup(t, h)
					before := h.cache(t)
					beforeBodies := h.bodies(t)
					h.calls.Store(0)
					h.fail, h.code = int32(n), st.inject
					r := op.run(t, h)
					when := fmt.Sprintf("status %d at request %d/%d", st.inject, n, calls)
					if strings.Contains(r.body, h.f.URL) || strings.Contains(r.body, "bkt") {
						t.Errorf("%s: the answer names the store: %s", when, r.body)
					}
					h.fail = 0
					got := h.cache(t)
					switch {
					case r.code >= 300:
						if r.code != st.want {
							t.Fatalf("%s: answered %d, want the typed %d: %s", when, r.code, st.want, r.body)
						}
						if op.strict && !reflect.DeepEqual(got, before) {
							t.Fatalf("%s: the cache is not wholly old\n got %v\nwant %v", when, got, before)
						}
					case op.strict && !reflect.DeepEqual(got, after):
						// the failed request was cleanup after the change: the cache is wholly new
						t.Fatalf("%s: answered %d but the cache is not wholly new\n got %v\nwant %v", when, r.code, got, after)
					}
					gotBodies := h.bodies(t)
					for b := range beforeBodies {
						if !gotBodies[b] {
							t.Fatalf("%s: a note was lost: %q (answer %d)", when, b, r.code)
						}
					}
					if miss := h.referencedMissing(t); len(miss) > 0 {
						t.Fatalf("%s: the cache refers to objects the store lacks: %v", when, miss)
					}
				}
			}
		})
	}
}

// escapeKeyPath encodes each segment of a vault path the way the keyspace does.
func escapeKeyPath(p string) string {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		segs[i] = url.PathEscape(s)
	}
	return strings.Join(segs, "/")
}
