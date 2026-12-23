package httpapi

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"noteroot/internal/state"
)

// SEC-18.2: a client that aborts or half-closes cancels the request context.
// Every lock decision reads the state on a context of its own, so the guard
// never fails open on it.
func cancelledCtx() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func TestLockStateContext_isDetachedAndBounded(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(cancelledCtx())
	ctx, cancel := lockStateContext(r)
	defer cancel()
	if ctx.Err() != nil {
		t.Fatalf("the lock-state context follows the request: %v", ctx.Err())
	}
	dl, ok := ctx.Deadline()
	if !ok || time.Until(dl) > lockStateTimeout || time.Until(dl) < lockStateTimeout/2 {
		t.Fatalf("deadline = %v, %v", dl, ok)
	}
}

func TestLockBypass_aCancelledRequestContextNeverOpensALock(t *testing.T) {
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			l.set(t, c)
			c.ctx = cancelledCtx()
			q := url.QueryEscape(l.covered)
			for _, target := range []string{
				"/n/work/note?path=" + q,
				"/n/work/raw?path=" + q,
				"/n/work/note/export?path=" + q,
				"/n/work/note/export/archive?path=" + q,
				"/n/work/note/history?path=" + q,
			} {
				rec := c.do(http.MethodGet, target, "", nil)
				if rec.Code != http.StatusLocked || strings.Contains(rec.Body.String(), bypassSecret) {
					t.Errorf("GET %s = %d %.80s, want 423", target, rec.Code, rec.Body)
				}
			}
			// a folder delete over the locked notes trashes nothing
			operand := map[string]string{"note": "a", "folder": "f", "notebook": "g"}[l.name]
			if rec := c.do(http.MethodDelete, "/n/work/folder?path="+operand, "", csrfHdr); rec.Code != http.StatusLocked {
				t.Errorf("DELETE folder %s = %d %s, want 423", operand, rec.Code, rec.Body)
			}
			// the import dry run answers "locked" for identical content too
			names := []string{l.covered}
			files := map[string]string{l.covered: bypassFiles()[l.covered]}
			for name, route := range map[string]func(*lockClient, []byte, bool) *httptest.ResponseRecorder{
				"import":     (*lockClient).importDirect,
				"import-job": (*lockClient).importJob,
			} {
				for _, e := range entriesOf(t, route(c, buildTarGzOrdered(t, names, files), true)) {
					if e.Status != "error" || !strings.Contains(e.Message, "locked") {
						t.Errorf("%s dry run entry = %+v, want a locked error", name, e)
					}
				}
			}
			c.ctx = nil
			c.assertUntouched()
			// the lock itself is still there
			if rec := c.note(l.covered); rec.Code != http.StatusLocked {
				t.Errorf("the lock is gone: %d", rec.Code)
			}
		})
	}
}

// The real thing behind SEC-18.2: a client that half-closes its side of the TCP
// connection after sending the request cancels the request context while the
// handler runs. 30 tries per route, every one of them 423.
func TestLockBypass_aHalfClosedConnectionNeverOpensALock(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	ts := httptest.NewServer(c.srv.http.Handler)
	defer ts.Close()
	for _, target := range []string{
		"/n/work/note?path=a%2Fsecret.md",
		"/n/work/raw?path=a%2Fsecret.md",
		"/n/work/note/export?path=a%2Fsecret.md",
	} {
		for i := 0; i < 30; i++ {
			conn, err := net.Dial("tcp", ts.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
			_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n", target)
			_ = conn.(*net.TCPConn).CloseWrite()
			resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil {
				_ = conn.Close()
				continue // the server may drop the connection of a client that is gone
			}
			body, _ := io.ReadAll(resp.Body)
			_ = conn.Close()
			if resp.StatusCode == http.StatusOK || strings.Contains(string(body), bypassSecret) {
				t.Fatalf("GET %s try %d = %d with the secret", target, i, resp.StatusCode)
			}
		}
	}
	if rec := c.note("a/secret.md"); rec.Code != http.StatusLocked {
		t.Fatalf("the lock is gone: %d", rec.Code)
	}
}

// SEC-18.1 through the handler: one aborted request must not make the state
// database look corrupt.
func TestLockBypass_aCancelledRequestNeverQuarantinesTheState(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	nb := bypassNb(c)
	c.ctx = cancelledCtx()
	for i := 0; i < 5; i++ {
		c.do(http.MethodGet, "/n/work/note?path=top.md", "", nil)
		c.do(http.MethodGet, "/n/work/note?path=a%2Fsecret.md", "", nil)
	}
	c.ctx = nil
	if db, rebuilt, err := state.Open(context.Background(), nb.Layout.StateDB()); err != nil || rebuilt {
		t.Fatalf("state reopened: rebuilt=%v err=%v", rebuilt, err)
	} else {
		_ = db.Close()
	}
	if rec := c.note("a/secret.md"); rec.Code != http.StatusLocked {
		t.Fatalf("the lock was destroyed: %d", rec.Code)
	}
}

// SEC-18.3: the lock state cannot be read at all: every write, import and
// folder operation is refused, every read hidden.
func TestLockStateUnavailable_failsClosed(t *testing.T) {
	c := newBypassClient(t)
	blockStateDB(t, bypassNb(c))
	archive := buildTarGzOrdered(t, []string{"g/plain.md"}, map[string]string{"g/plain.md": "changed\n"})
	cases := map[string]*httptest.ResponseRecorder{
		"import":         c.importDirect(archive, false),
		"import dry run": c.importDirect(archive, true),
		"import archive": c.do(http.MethodPost, "/n/work/import/archive?dry_run=true", string(archive), hdrWith(map[string]string{"Content-Type": "application/gzip"})),
		"note archive":   c.do(http.MethodPost, "/n/work/note/import", string(archive), hdrWith(map[string]string{"Content-Type": "application/gzip"})),
		"folder create":  c.do(http.MethodPost, "/n/work/folder", `{"path":"newdir"}`, csrfHdr),
		"folder move":    c.do(http.MethodPatch, "/n/work/folder", `{"from":"g","to":"zz"}`, csrfHdr),
		"folder delete":  c.do(http.MethodDelete, "/n/work/folder?path=g", "", csrfHdr),
		"restore folder": c.do(http.MethodPost, "/n/work/trash/restore-folder?path=g", "", csrfHdr),
		"restore all":    c.do(http.MethodPost, "/n/work/trash/restore-folder?all=1", "", csrfHdr),
		"trash folder":   c.do(http.MethodDelete, "/n/work/trash/folder?path=g", "", csrfHdr),
	}
	for name, rec := range cases {
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "lock_state_unavailable") {
			t.Errorf("%s = %d %.100s, want 503 lock_state_unavailable", name, rec.Code, rec.Body)
		}
	}
	for _, p := range []string{"g/plain.md", "top.md"} {
		if got, _ := c.vaultFile(p); got != bypassFiles()[p] {
			t.Errorf("%s changed: %q", p, got)
		}
	}
}

// SEC-19.1: the one-note routes fail closed too: with no readable lock state
// nothing says the note is not locked, so reads and writes answer 503.
func TestLockStateUnavailable_oneNoteRoutesFailClosed(t *testing.T) {
	c := newBypassClient(t)
	blockStateDB(t, bypassNb(c))
	for _, target := range []string{
		"/n/work/note?path=top.md", "/n/work/raw?path=top.md", "/n/work/note/history?path=top.md",
		"/n/work/note/export?path=top.md", "/n/work/tree",
	} {
		rec := c.do(http.MethodGet, target, "", nil)
		if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errLockStateUnavailable) {
			t.Errorf("GET %s = %d %.80s, want 503 lock_state_unavailable", target, rec.Code, rec.Body)
		}
	}
	rec := c.do(http.MethodPut, "/n/work/note?path=top.md", `{"content":"changed"}`, csrfHdr)
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("PUT note = %d, want 503", rec.Code)
	}
	if got, _ := c.vaultFile("top.md"); got != bypassFiles()["top.md"] {
		t.Errorf("top.md changed: %q", got)
	}
}

func TestLockStateUnavailable_answers(t *testing.T) {
	plain := newBypassClient(t)
	rec := httptest.NewRecorder()
	plain.srv.lockStateUnavailable(rec, "work", "test", "err", errors.New("boom"))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), errLockStateUnavailable) {
		t.Fatalf("plain notebook = %d %s", rec.Code, rec.Body)
	}

	srv := encServer(t, map[string]string{"a.md": "alpha"})
	enableEnc(t, srv)
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	rec = httptest.NewRecorder()
	srv.lockStateUnavailable(rec, "work", "test")
	if rec.Code != http.StatusLocked || strings.Contains(rec.Body.String(), errLockStateUnavailable) {
		t.Fatalf("locked encrypted notebook = %d %s, want the encryption answer", rec.Code, rec.Body)
	}
}

// A lock list that cannot be read (the state opens, its table does not answer)
// refuses the one-note routes as well.
func TestLockStateUnavailable_unreadableListRefusesOneNoteRoutes(t *testing.T) {
	c := newBypassClient(t)
	db, _, err := state.Open(context.Background(), bypassNb(c).Layout.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE locks_config`, `CREATE VIEW locks_config AS SELECT * FROM no_such_table`} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()
	if rec := c.note("top.md"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("one-note read = %d, want 503", rec.Code)
	}
	if rec := c.do(http.MethodPost, "/n/work/folder", `{"path":"newdir"}`, csrfHdr); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("folder create = %d, want 503", rec.Code)
	}
}

// The search answers no hit when the lock list cannot be read, whatever the
// index finds.
func TestLockStateUnavailable_searchHidesEverything(t *testing.T) {
	c := newBypassClient(t)
	var out struct{ Hits []map[string]any }
	if rec := c.getJSON("/n/work/search?q=text", nil, &out); rec.Code != http.StatusOK || len(out.Hits) == 0 {
		t.Fatalf("warm-up search = %d %v", rec.Code, out.Hits)
	}
	for _, f := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(bypassNb(c).Layout.StateDB() + f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	blockStateDB(t, bypassNb(c))
	out.Hits = nil
	rec := c.getJSON("/n/work/search?q=text", nil, &out)
	if rec.Code != http.StatusOK || len(out.Hits) != 0 {
		t.Fatalf("search = %d %v, want no hits", rec.Code, out.Hits)
	}
}
