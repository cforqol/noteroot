package httpapi

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"syscall"
	"testing"
	"time"

	"noteroot/internal/config"
)

// SEC-1.1: the chat budget belongs to the authenticated identity. A cookie the
// server never validates (forward and none modes) must not mint fresh budgets.
func TestAIProxy_rateLimitIgnoresRotatingCookies(t *testing.T) {
	for name, mode := range map[string]config.AuthMode{"none": config.AuthNone, "forward": config.AuthForward} {
		t.Run(name, func(t *testing.T) {
			up := newFakeSidecar(t, nil)
			srv := newAIServerReg(t, mode, notesFixture(t, map[string]string{"a.md": "x"}), up.URL)
			now := time.Now()
			srv.aiLimits.chat.now = func() time.Time { return now }
			srv.aiLimits.chat.limit = 3
			var last int
			for i := 0; i < 6; i++ {
				hdr := map[string]string{"Cookie": fmt.Sprintf("%s=fake-%d", sessionCookieName, i)}
				if mode == config.AuthForward {
					hdr["X-Auth-User"] = "alice"
				}
				last = aiPost(srv, "/n/work/ai/chat", `{}`, hdr).Code
			}
			if last != http.StatusTooManyRequests || up.hits.Load() != 3 {
				t.Errorf("last = %d, sidecar hits = %d; want 429 and 3", last, up.hits.Load())
			}
		})
	}
}

func TestAIKey_isTheIdentityNeverTheCookie(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: "abc"})
	if k := aiKey(r); strings.Contains(k, "abc") || k != "anonymous" {
		t.Errorf("key = %q", k)
	}
	r = r.WithContext(context.WithValue(r.Context(), keyUser, "alice"))
	if k := aiKey(r); k != "u:alice" {
		t.Errorf("key = %q", k)
	}
}

// SEC-1.2: names are content on an encrypted notebook; an ai token sees the flag only.
func TestAIToken_treeOnAnEncryptedNotebookIsRootOnly(t *testing.T) {
	srv := encServer(t, map[string]string{"secret-title.md": "x", "folder/inner-note.md": "y"})
	tok := mintAI(t, srv, `"expires_in":"24h"`)
	enableEnc(t, srv)
	rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/tree", "", map[string]string{"Authorization": "Bearer " + tok.Token})
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"encrypted":true`) {
		t.Fatalf("tree = %d %s", rec.Code, body)
	}
	for _, leak := range []string{"secret-title", "folder", "inner-note", "children"} {
		if strings.Contains(body, leak) {
			t.Errorf("tree leaks %q: %s", leak, body)
		}
	}
	if got := rec.Header().Get("X-Noteroot-Encrypted"); got != "true" {
		t.Errorf("X-Noteroot-Encrypted = %q", got)
	}
}

// SEC-1.3
func TestForceAIResponse_dropsUpstreamTrailers(t *testing.T) {
	resp := &http.Response{
		StatusCode: 200,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Trailer:    http.Header{"Set-Cookie": {"x=1"}},
	}
	if err := forceAIResponse(resp); err != nil {
		t.Fatal(err)
	}
	if resp.Trailer != nil {
		t.Errorf("trailer kept: %v", resp.Trailer)
	}
}

// SEC-1.4
func TestStreamGate_capsPerKeyAndGlobally(t *testing.T) {
	g := &streamGate{perKey: map[string]int{}, maxPerKey: 2, maxTotal: 3}
	if !g.acquire("a") || !g.acquire("a") {
		t.Fatal("first two must pass")
	}
	if g.acquire("a") {
		t.Error("third for one key must fail")
	}
	if !g.acquire("b") {
		t.Fatal("another key has its own budget")
	}
	if g.acquire("c") {
		t.Error("the global cap must hold")
	}
	g.release("a")
	if !g.acquire("c") {
		t.Error("a released slot is reusable")
	}
	g.release("a")
	g.release("b")
	g.release("c")
	if g.total != 0 || len(g.perKey) != 0 {
		t.Errorf("leaked: %d %v", g.total, g.perKey)
	}
}

func TestAIProxy_streamsAreCappedPerSession(t *testing.T) {
	release := make(chan struct{})
	up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: retrieval\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	srv := newAIServer(t, up.URL)
	srv.aiLimits.streams.maxPerKey = 2
	front := httptest.NewServer(srv.http.Handler)
	t.Cleanup(func() { close(release); front.Close() })
	open := func() *http.Response {
		res, err := http.Get(front.URL + "/n/work/ai/chat/r1/stream")
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	a, b := open(), open()
	defer func() { _ = a.Body.Close(); _ = b.Body.Close() }()
	c := open()
	defer func() { _ = c.Body.Close() }()
	if c.StatusCode != http.StatusTooManyRequests {
		t.Errorf("third stream = %d, want 429", c.StatusCode)
	}
}

// SEC-1.6: the dial control refuses a resolved address that is not loopback.
func TestLoopbackOnly(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:80": true, "[::1]:80": true, "10.0.0.1:80": false, "[2001:db8::1]:80": false, "8.8.8.8:53": false,
	} {
		err := loopbackOnly("tcp", addr, (syscall.RawConn)(nil))
		if (err == nil) != ok {
			t.Errorf("%s: err = %v, want ok=%v", addr, err, ok)
		}
	}
}

// SEC-1.8
func TestAIProxy_reconcileIsRateLimited(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	srv.aiLimits.reconcile.limit = 2
	var last int
	for i := 0; i < 4; i++ {
		last = aiPost(srv, "/n/work/ai/index/reconcile", `{}`, nil).Code
	}
	if last != http.StatusTooManyRequests || up.hits.Load() != 2 {
		t.Errorf("last = %d, hits = %d; want 429 and 2", last, up.hits.Load())
	}
}

// SEC-1.7
func TestPlainString_rejectsLineSeparatorsAndBidiControls(t *testing.T) {
	for name, s := range map[string]string{
		"LS": "a\u2028b", "PS": "a\u2029b", "RLO": "a\u202eb", "LRI": "a\u2066b", "ZWSP": "a\u200bb", "newline": "a\nb",
	} {
		if err := plainString("model", s, 100); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	if err := plainString("model", "claude-é 日本", 100); err != nil {
		t.Errorf("plain text refused: %v", err)
	}
}
