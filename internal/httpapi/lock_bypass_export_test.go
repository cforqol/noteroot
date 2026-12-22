package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// SEC-16: a whole-notebook export leaves out every note the request may not
// read, says how many, and drops the git history bundle while a lock is closed.

const (
	skippedHeader = "X-Noteroot-Export-Skipped"
	historyHeader = "X-Noteroot-Export-History"
)

// exportOutcome is what an export route answered, as the set of member names
// and their joined text.
type exportOutcome struct {
	rec     *httptest.ResponseRecorder
	members map[string][]byte
	text    string
}

type exportRoute struct {
	name string
	// get answers the export; the token is a bearer token with the export scope.
	get func(c *lockClient, token string) *httptest.ResponseRecorder
	zip bool
	// history says the route would carry the git history bundle when allowed
	history bool
}

func exportRoutes() []exportRoute {
	bearer := func(token string) map[string]string { return map[string]string{"Authorization": "Bearer " + token} }
	job := func(prefix string, hdr func(string) map[string]string) func(c *lockClient, token string) *httptest.ResponseRecorder {
		return func(c *lockClient, token string) *httptest.ResponseRecorder {
			c.t.Helper()
			rec := c.do(http.MethodPost, prefix+"/n/work/export/jobs", "", hdrWith(hdr(token)))
			if rec.Code != http.StatusAccepted {
				return rec
			}
			var made struct{ ID string }
			if err := json.Unmarshal(rec.Body.Bytes(), &made); err != nil {
				c.t.Fatal(err)
			}
			var st exportJobState
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
				r := c.do(http.MethodGet, prefix+"/n/work/export/jobs/"+made.ID, "", hdr(token))
				if err := json.Unmarshal(r.Body.Bytes(), &st); err != nil {
					c.t.Fatal(err)
				}
				if st.Status != "building" {
					break
				}
			}
			if st.Status != "done" {
				c.t.Fatalf("job = %+v", st)
			}
			dl := c.do(http.MethodGet, prefix+"/n/work/export/jobs/"+made.ID+"/download", "", hdr(token))
			// what the job reported travels as headers of the status call
			status := c.do(http.MethodGet, prefix+"/n/work/export/jobs/"+made.ID, "", hdr(token))
			var report struct {
				Skipped        int  `json:"skipped"`
				HistoryOmitted bool `json:"historyOmitted"`
			}
			_ = json.Unmarshal(status.Body.Bytes(), &report)
			dl.Header().Set(skippedHeader, itoa(report.Skipped))
			if report.HistoryOmitted {
				dl.Header().Set(historyHeader, "omitted")
			}
			return dl
		}
	}
	none := func(string) map[string]string { return nil }
	return []exportRoute{
		{"tar", func(c *lockClient, _ string) *httptest.ResponseRecorder {
			return c.do(http.MethodGet, "/n/work/export", "", nil)
		}, false, true},
		{"html", func(c *lockClient, _ string) *httptest.ResponseRecorder {
			return c.do(http.MethodGet, "/n/work/export/html", "", nil)
		}, true, false},
		{"job", job("", none), false, true},
		{"bearer", func(c *lockClient, token string) *httptest.ResponseRecorder {
			return c.do(http.MethodGet, "/api/v1/n/work/export", "", bearer(token))
		}, false, true},
		{"bearer-job", job("/api/v1", bearer), false, true},
		{"selection", func(c *lockClient, _ string) *httptest.ResponseRecorder {
			return c.do(http.MethodGet, "/n/work/export/selection?path=a&path=f&path=top.md", "", nil)
		}, true, false},
	}
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func (rt exportRoute) outcome(t *testing.T, rec *httptest.ResponseRecorder) exportOutcome {
	t.Helper()
	o := exportOutcome{rec: rec}
	if rec.Code != http.StatusOK {
		return o
	}
	if rt.zip {
		o.members = zipMembers(t, rec.Body.Bytes())
	} else {
		o.members = tarMembers(t, rec.Body.Bytes())
	}
	var sb strings.Builder
	for n, b := range o.members {
		sb.WriteString(n + "\n" + string(b) + "\n")
	}
	o.text = sb.String()
	return o
}

func (c *lockClient) exportToken() string {
	c.t.Helper()
	return issueToken(c.t, c.srv, `{"name":"svc","scopes":"export:read"}`).Token
}

func TestLockBypass_exportSkipsEveryNoteBehindAClosedLock(t *testing.T) {
	skips := map[string]int{"note": 1, "folder": 2}
	// what each lock covers: its text, and the names that must not appear
	secrets := map[string][]string{"note": {secretA}, "folder": {secretF, secretD}}
	banned := map[string][]string{"note": {"a/secret."}, "folder": {"f/secret.", "f/inner/deep."}}
	for _, l := range bypassLocks[:2] {
		for _, rt := range exportRoutes() {
			t.Run(l.name+"/"+rt.name, func(t *testing.T) {
				c := newBypassClient(t)
				nb, _ := c.srv.reg.Get("work")
				makeCommit(t, nb.Layout.Vault(), "initial")
				token := c.exportToken()
				l.set(t, c)
				o := rt.outcome(t, rt.get(c, token))
				if o.rec.Code != http.StatusOK {
					t.Fatalf("export = %d %.200s", o.rec.Code, o.rec.Body)
				}
				for _, sec := range secrets[l.name] {
					if strings.Contains(o.text, sec) {
						t.Errorf("the export carries locked text %s: %v", sec, keysOfBytes(o.members))
					}
				}
				for name := range o.members {
					for _, b := range banned[l.name] {
						if strings.HasPrefix(name, b) {
							t.Errorf("the export names a locked note: %s", name)
						}
					}
				}
				if !strings.Contains(o.text, "top text") {
					t.Errorf("a readable note is missing: %v", keysOfBytes(o.members))
				}
				if got := o.rec.Header().Get(skippedHeader); got != itoa(skips[l.name]) {
					t.Errorf("%s = %q, want %d", skippedHeader, got, skips[l.name])
				}
				if _, ok := o.members["history.bundle"]; ok {
					t.Error("the history bundle is in an export made while a lock is closed")
				}
				if rt.history && o.rec.Header().Get(historyHeader) != "omitted" {
					t.Errorf("%s = %q, want omitted", historyHeader, o.rec.Header().Get(historyHeader))
				}
				if !rt.history && o.rec.Header().Get(historyHeader) != "" {
					t.Errorf("%s set on a route without history", historyHeader)
				}
			})
		}
	}
}

func keysOfBytes(m map[string][]byte) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestLockBypass_exportWithoutHistoryOmitsNothingToSay(t *testing.T) {
	c := newBypassClient(t)
	nb, _ := c.srv.reg.Get("work")
	makeCommit(t, nb.Layout.Vault(), "initial")
	bypassLocks[0].set(t, c)
	rec := c.do(http.MethodGet, "/n/work/export?include_history=false", "", nil)
	if rec.Code != http.StatusOK || rec.Header().Get(historyHeader) != "" {
		t.Fatalf("export = %d, history header %q", rec.Code, rec.Header().Get(historyHeader))
	}
}

func TestLockBypass_exportUnderANotebookLockIsRefused(t *testing.T) {
	for _, rt := range exportRoutes() {
		t.Run(rt.name, func(t *testing.T) {
			c := newBypassClient(t)
			token := c.exportToken()
			bypassLocks[2].set(t, c)
			rec := rt.get(c, token)
			if rt.name == "selection" {
				// nothing is readable: nothing to export, like before
				if rec.Code != http.StatusNotFound {
					t.Errorf("selection = %d", rec.Code)
				}
			} else if rec.Code != http.StatusLocked {
				t.Errorf("export = %d %.100s, want 423", rec.Code, rec.Body)
			}
			if strings.Contains(plainText(rec.Body.Bytes()), bypassSecret) {
				t.Error("locked text in the answer")
			}
		})
	}
}

// With every lock open the export is complete, history included.
func TestLockBypass_exportWithEveryLockOpenIsComplete(t *testing.T) {
	for _, l := range bypassLocks[:2] {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			nb, _ := c.srv.reg.Get("work")
			makeCommit(t, nb.Layout.Vault(), "initial")
			l.set(t, c)
			if rec := c.unlock(l.path, bypassPW); rec.Code != http.StatusOK {
				t.Fatal(rec.Code)
			}
			rt := exportRoutes()[0]
			o := rt.outcome(t, rt.get(c, ""))
			if o.rec.Code != http.StatusOK || !strings.Contains(o.text, bypassSecret) {
				t.Fatalf("export = %d, secret present: %v", o.rec.Code, strings.Contains(o.text, bypassSecret))
			}
			if _, ok := o.members["history.bundle"]; !ok {
				t.Error("history bundle missing though every lock is open")
			}
			if o.rec.Header().Get(skippedHeader) != "0" || o.rec.Header().Get(historyHeader) != "" {
				t.Errorf("headers = %q %q", o.rec.Header().Get(skippedHeader), o.rec.Header().Get(historyHeader))
			}
		})
	}
}

// A lock that is open for this session while another stays closed still closes
// the history: the bundle holds every note.
func TestLockBypass_historyStaysOutWhileAnyLockIsClosed(t *testing.T) {
	c := newBypassClient(t)
	nb, _ := c.srv.reg.Get("work")
	makeCommit(t, nb.Layout.Vault(), "initial")
	bypassLocks[0].set(t, c)
	if rec := c.setLock("f", "folder", "other1"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.unlock("a/secret.md", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	rt := exportRoutes()[0]
	o := rt.outcome(t, rt.get(c, ""))
	if _, ok := o.members["history.bundle"]; ok || o.rec.Header().Get(historyHeader) != "omitted" {
		t.Errorf("history bundle present or unannounced: %v", keysOfBytes(o.members))
	}
	if !strings.Contains(o.text, bypassSecret) || o.rec.Header().Get(skippedHeader) != "2" {
		t.Errorf("skipped = %q (only the opened note is exported)", o.rec.Header().Get(skippedHeader))
	}
}

// Without any lock an export pays nothing for the lock check: no index is opened
// to look for comments, no per-note lookup runs.
func TestLockBypass_exportWithoutLocksDoesNotTouchTheIndex(t *testing.T) {
	c := newBypassClient(t)
	nb, _ := c.srv.reg.Get("work")
	for _, rt := range exportRoutes()[:2] {
		o := rt.outcome(t, rt.get(c, ""))
		if o.rec.Code != http.StatusOK || o.rec.Header().Get(skippedHeader) != "0" {
			t.Fatalf("%s = %d, skipped %q", rt.name, o.rec.Code, o.rec.Header().Get(skippedHeader))
		}
	}
	if _, err := os.Stat(nb.Layout.IndexDB()); err == nil {
		t.Error("an export without locks opened the search index")
	}
}
