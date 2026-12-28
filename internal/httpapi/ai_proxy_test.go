package httpapi

import (
	"bufio"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

const aiTestSecret = "0123456789abcdef0123456789abcdef"

// fakeSidecar records what the proxy sent it.
type fakeSidecar struct {
	*httptest.Server
	hits atomic.Int32
	mu   sync.Mutex
	last struct {
		path, query, body string
		hdr               http.Header
	}
}

func newFakeSidecar(t *testing.T, h http.HandlerFunc) *fakeSidecar {
	t.Helper()
	f := &fakeSidecar{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.last.path, f.last.query, f.last.body, f.last.hdr = r.URL.Path, r.URL.RawQuery, string(b), r.Header.Clone()
		f.mu.Unlock()
		if h != nil {
			h(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"run_id":"r1"}`))
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeSidecar) seen() (path, query, body string, hdr http.Header) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.last.path, f.last.query, f.last.body, f.last.hdr
}

func aiConfig(t testing.TB, mode config.AuthMode, upstream string) config.Config {
	return config.Config{
		DataDir:          filepath.Join(t.TempDir(), "data"),
		ListenAddr:       ":0",
		LogLevel:         "info",
		AuthMode:         mode,
		AIURL:            upstream,
		AISecret:         aiTestSecret,
		BreakerThreshold: 2,
		BreakerCooldown:  "30s",
	}
}

func newAIServerReg(t *testing.T, mode config.AuthMode, reg *notebooks.Registry, upstream string) *Server {
	t.Helper()
	return stopBackgroundOnCleanup(t, New(aiConfig(t, mode, upstream), newTestLogger(), reg))
}

func newAIServer(t *testing.T, upstream string) *Server {
	t.Helper()
	return newAIServerReg(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}), upstream)
}

func aiPost(srv *Server, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	h := map[string]string{"Content-Type": "application/json"}
	for k, v := range hdr {
		h[k] = v
	}
	return doReqNoT(srv, http.MethodPost, target, body, h)
}

func doReqNoT(srv *Server, method, target, body string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func TestAIProxy_routesDoNotExistWhenUnset(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	rec := aiPost(srv, "/n/work/ai/chat", `{"question":"q"}`, nil)
	if rec.Code < 400 || strings.Contains(rec.Body.String(), "run_id") {
		t.Errorf("unset: %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, srv, "/n/work/tree", nil); rec.Code != http.StatusOK {
		t.Errorf("rest of noteroot = %d", rec.Code)
	}
}

func TestAIProxy_forwardsWithTheSharedSecretAndNotebook(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	rec := aiPost(srv, "/n/work/ai/chat", `{"question":"why"}`, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "r1") {
		t.Fatalf("chat = %d %s", rec.Code, rec.Body)
	}
	path, _, body, hdr := up.seen()
	if path != "/chat" || body != `{"question":"why"}` {
		t.Errorf("upstream saw %q %q", path, body)
	}
	if hdr.Get("X-Noteroot-AI-Secret") != aiTestSecret || hdr.Get("X-Noteroot-Notebook") != "work" || hdr.Get("X-Request-Id") == "" {
		t.Errorf("upstream headers = %v", hdr)
	}
}

func TestAIProxy_mapsEveryAllowedRoute(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	cases := []struct{ method, in, wantPath, wantQuery string }{
		{"GET", "/n/work/ai/health", "/health", ""},
		{"GET", "/n/work/ai/runs?limit=20&evil=1", "/runs", "limit=20"},
		{"GET", "/n/work/ai/usage?limit=20&evil=1", "/usage", ""},
		{"GET", "/n/work/ai/chat/run-1/stream", "/chat/run-1/stream", ""},
		{"POST", "/n/work/ai/chat/run-1/save", "/chat/run-1/save", ""},
		{"POST", "/n/work/ai/index/reconcile", "/index/reconcile", ""},
	}
	for _, c := range cases {
		rec := doReqNoT(srv, c.method, c.in, "{}", map[string]string{"Content-Type": "application/json"})
		if rec.Code != http.StatusOK {
			t.Errorf("%s %s = %d %s", c.method, c.in, rec.Code, rec.Body)
			continue
		}
		if p, q, _, _ := up.seen(); p != c.wantPath || q != c.wantQuery {
			t.Errorf("%s %s reached %q?%q, want %q?%q", c.method, c.in, p, q, c.wantPath, c.wantQuery)
		}
	}
}

func TestAIProxy_hookAndAnythingElseIsUnreachable(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	for _, c := range [][2]string{
		{"POST", "/n/work/ai/hook"}, {"GET", "/n/work/ai/hook"}, {"POST", "/n/work/ai/"},
		{"GET", "/n/work/ai/chat"}, {"POST", "/n/work/ai/chat/run-1/stream"}, {"GET", "/n/work/ai/chat/%2e%2e/stream"},
		{"GET", "/n/work/ai/chat/a%2fb/stream"}, {"GET", "/n/work/ai/chat/" + strings.Repeat("a", 80) + "/stream"},
		{"DELETE", "/n/work/ai/chat"}, {"PUT", "/n/work/ai/health"},
		{"POST", "/n/work/ai/usage"}, {"PUT", "/n/work/ai/usage"}, {"DELETE", "/n/work/ai/usage"},
	} {
		doReqNoT(srv, c[0], c[1], "{}", map[string]string{"Content-Type": "application/json"})
	}
	if n := up.hits.Load(); n != 0 {
		t.Errorf("%d request(s) reached the sidecar", n)
	}
}

func TestAIProxy_stripsCredentialsAndClientSuppliedHeaders(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	rec := aiPost(srv, "/n/work/ai/chat", `{}`, map[string]string{
		"Cookie": "nr_session=abc; nr_lock_work=def", "Authorization": "Bearer nrk_stolen",
		"X-Auth-User": "alice", "X-Noteroot-AI-Secret": "evil", "X-Noteroot-Notebook": "other",
		"X-Forwarded-For": "1.2.3.4", "X-Real-Ip": "1.2.3.4", "Forwarded": "for=1.2.3.4",
		"Proxy-Authorization": "Basic x", "X-Noteroot-Anything": "1", "Origin": "",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("chat = %d %s", rec.Code, rec.Body)
	}
	_, _, _, hdr := up.seen()
	for _, h := range []string{"Cookie", "Authorization", "X-Auth-User", "X-Forwarded-For", "X-Real-Ip", "Forwarded", "Proxy-Authorization", "X-Noteroot-Anything"} {
		if hdr.Get(h) != "" {
			t.Errorf("%s reached the sidecar: %q", h, hdr.Get(h))
		}
	}
	if hdr.Get("X-Noteroot-AI-Secret") != aiTestSecret || hdr.Get("X-Noteroot-Notebook") != "work" {
		t.Errorf("client overrode a proxy header: %v", hdr)
	}
}

func TestAIProxy_forcesTheResponseHeaders(t *testing.T) {
	up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-16")
		w.Header().Add("Set-Cookie", "evil=1")
		w.Header().Set("Content-Security-Policy", "default-src *")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Location", "http://evil.example/")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := newAIServer(t, up.URL)
	rec := aiPost(srv, "/n/work/ai/chat", `{}`, nil)
	h := rec.Header()
	if rec.Code != http.StatusOK || h.Get("Content-Type") != "application/json; charset=utf-8" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Set-Cookie") != "" ||
		h.Get("Access-Control-Allow-Origin") != "" || h.Get("Location") != "" ||
		strings.Contains(h.Get("Content-Security-Policy"), "*") || h.Get("X-Noteroot-Offline-Cache") != "deny" {
		t.Errorf("response = %d %v", rec.Code, h)
	}
}

func TestAIProxy_refusesAnyOtherContentType(t *testing.T) {
	for _, ct := range []string{"text/html", "image/svg+xml", "application/octet-stream", ""} {
		up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
			if ct != "" {
				w.Header().Set("Content-Type", ct)
			}
			w.Header().Add("Set-Cookie", "evil=1")
			_, _ = w.Write([]byte(`<script>alert(1)</script>`))
		})
		srv := newAIServer(t, up.URL)
		rec := aiPost(srv, "/n/work/ai/chat", `{}`, nil)
		if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "script") || rec.Header().Get("Set-Cookie") != "" {
			t.Errorf("content type %q: %d %s", ct, rec.Code, rec.Body)
		}
	}
}

func TestAIProxy_sidecarDownIsAClearErrorAndNotebookStaysUp(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	up.Close()
	for i := 0; i < 5; i++ { // more than the breaker threshold
		rec := aiPost(srv, "/n/work/ai/chat", `{}`, nil)
		if rec.Code != http.StatusBadGateway || !strings.Contains(rec.Body.String(), "ai_unavailable") {
			t.Fatalf("down sidecar = %d %s", rec.Code, rec.Body)
		}
	}
	if rec := get(t, srv, "/n/work/tree", nil); rec.Code != http.StatusOK {
		t.Errorf("tree after sidecar failures = %d: the breaker must not open", rec.Code)
	}
}

func TestAIProxy_requestTimeCapAnswersGatewayTimeout(t *testing.T) {
	up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	srv := newAIServer(t, up.URL)
	srv.aiLimits.requestTimeout = 100 * time.Millisecond
	rec := aiPost(srv, "/n/work/ai/chat", `{}`, nil)
	if rec.Code != http.StatusGatewayTimeout || !strings.Contains(rec.Body.String(), "ai_timeout") {
		t.Errorf("slow sidecar = %d %s", rec.Code, rec.Body)
	}
}

func TestAIProxy_bodyCap(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	srv.aiLimits.maxBody = 64
	big := `{"question":"` + strings.Repeat("q", 200) + `"}`
	rec := aiPost(srv, "/n/work/ai/chat", big, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared length over the cap = %d", rec.Code)
	}
	req := httptest.NewRequest(http.MethodPost, "/n/work/ai/chat", io.NopCloser(strings.NewReader(big)))
	req.ContentLength = -1 // chunked: no declared length
	req.Header.Set("Content-Type", "application/json")
	rec = httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("chunked body over the cap = %d %s", rec.Code, rec.Body)
	}
	if up.hits.Load() != 0 {
		t.Error("an oversized body reached the sidecar")
	}
}

func TestAIProxy_chatIsRateLimitedPerSession(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServerReg(t, config.AuthForward, notesFixture(t, map[string]string{"a.md": "x"}), up.URL)
	now := time.Now()
	srv.aiLimits.chat.now = func() time.Time { return now }
	srv.aiLimits.chat.limit = 3
	as := func(user string) map[string]string { return map[string]string{"X-Auth-User": user} }
	for i := 0; i < 3; i++ {
		if rec := aiPost(srv, "/n/work/ai/chat", `{}`, as("alice")); rec.Code != http.StatusOK {
			t.Fatalf("call %d = %d", i, rec.Code)
		}
	}
	rec := aiPost(srv, "/n/work/ai/chat", `{}`, as("alice"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("4th call = %d %v", rec.Code, rec.Header())
	}
	if up.hits.Load() != 3 {
		t.Errorf("sidecar hits = %d, want 3", up.hits.Load())
	}
	if rec := aiPost(srv, "/n/work/ai/chat", `{}`, as("bob")); rec.Code != http.StatusOK {
		t.Errorf("another session = %d, want its own budget", rec.Code)
	}
	if rec := doReqNoT(srv, "GET", "/n/work/ai/health", "", as("alice")); rec.Code != http.StatusOK {
		t.Errorf("health is not limited with chat: %d", rec.Code)
	}
	now = now.Add(2 * time.Minute)
	if rec := aiPost(srv, "/n/work/ai/chat", `{}`, as("alice")); rec.Code != http.StatusOK {
		t.Errorf("after the window = %d", rec.Code)
	}
}

func TestAIProxy_csrfAndSessionAreEnforced(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	for name, hdr := range map[string]map[string]string{
		"cross origin": {"Origin": "https://evil.example"},
		"form post":    {"Content-Type": "application/x-www-form-urlencoded"},
	} {
		if rec := aiPost(srv, "/n/work/ai/chat", `q=1`, hdr); rec.Code != http.StatusForbidden && rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("%s = %d", name, rec.Code)
		}
	}
	fwd := newAIServerReg(t, config.AuthForward, notesFixture(t, map[string]string{"a.md": "x"}), up.URL)
	if rec := aiPost(fwd, "/n/work/ai/chat", `{}`, nil); rec.Code != http.StatusUnauthorized {
		t.Errorf("no identity = %d", rec.Code)
	}
	if up.hits.Load() != 0 {
		t.Error("a refused request reached the sidecar")
	}
}

func TestAIProxy_unknownNotebook(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	if rec := aiPost(srv, "/n/nope/ai/chat", `{}`, nil); rec.Code != http.StatusNotFound || up.hits.Load() != 0 {
		t.Errorf("unknown notebook = %d (hits %d)", rec.Code, up.hits.Load())
	}
}

func TestAIProxy_lockedNotebookAnswers423(t *testing.T) {
	up := newFakeSidecar(t, nil)
	srv := newAIServer(t, up.URL)
	c := &lockClient{t: t, srv: srv}
	if rec := c.setLock("", "notebook", "opensesame"); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d %s", rec.Code, rec.Body)
	}
	for _, r := range [][2]string{{"POST", "/n/work/ai/chat"}, {"GET", "/n/work/ai/health"}, {"GET", "/n/work/ai/usage"}, {"GET", "/n/work/ai/chat/r1/stream"}} {
		if rec := c.do(r[0], r[1], `{}`, nil); rec.Code != http.StatusLocked {
			t.Errorf("%s %s on a locked notebook = %d %s", r[0], r[1], rec.Code, rec.Body)
		}
	}
	if up.hits.Load() != 0 {
		t.Error("a locked notebook reached the sidecar")
	}
	if rec := c.unlock("", "opensesame"); rec.Code != http.StatusOK {
		t.Fatalf("unlock = %d", rec.Code)
	}
	if rec := c.do("POST", "/n/work/ai/chat", `{}`, nil); rec.Code != http.StatusOK {
		t.Errorf("after unlock = %d", rec.Code)
	}
}

func TestAIProxy_encryptedNotebookIsRefused(t *testing.T) {
	up := newFakeSidecar(t, nil)
	reg := notesFixture(t, map[string]string{"a.md": "x"})
	srv := newAIServerReg(t, config.AuthNone, reg, up.URL)
	srv.encParams = fastKDF
	nb, _ := reg.Get("work")
	t.Cleanup(func() {
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	enableEnc(t, srv)
	rec := aiPost(srv, "/n/work/ai/chat", `{}`, nil)
	if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "ai_encrypted_unsupported") {
		t.Errorf("unlocked encrypted = %d %s", rec.Code, rec.Body)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/lock", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d %s", rec.Code, rec.Body)
	}
	rec = aiPost(srv, "/n/work/ai/chat", `{}`, nil)
	if rec.Code != http.StatusLocked || !strings.Contains(rec.Body.String(), "encryption_locked") {
		t.Errorf("locked encrypted = %d %s", rec.Code, rec.Body)
	}
	if up.hits.Load() != 0 {
		t.Error("an encrypted notebook reached the sidecar")
	}
}

func TestAIProxy_usageRequiresASessionAndForcesTheContentType(t *testing.T) {
	up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-16")
		w.Header().Add("Set-Cookie", "evil=1")
		_, _ = w.Write([]byte(`{"day_runs":1}`))
	})
	fwd := newAIServerReg(t, config.AuthForward, notesFixture(t, map[string]string{"a.md": "x"}), up.URL)
	if rec := doReqNoT(fwd, "GET", "/n/work/ai/usage", "", nil); rec.Code != http.StatusUnauthorized || up.hits.Load() != 0 {
		t.Errorf("no identity = %d (hits %d)", rec.Code, up.hits.Load())
	}
	rec := doReqNoT(fwd, "GET", "/n/work/ai/usage", "", map[string]string{"X-Auth-User": "alice"})
	h := rec.Header()
	if rec.Code != http.StatusOK || h.Get("Content-Type") != "application/json; charset=utf-8" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Set-Cookie") != "" || !strings.Contains(rec.Body.String(), "day_runs") {
		t.Errorf("usage = %d %v %s", rec.Code, h, rec.Body)
	}
	if p, _, _, hdr := up.seen(); p != "/usage" || hdr.Get("X-Noteroot-Notebook") != "work" || hdr.Get("X-Noteroot-AI-Secret") != aiTestSecret {
		t.Errorf("upstream saw %q %v", p, hdr)
	}
}

func TestAIProxy_usageOnAnEncryptedNotebookIsRefusedLikeRuns(t *testing.T) {
	up := newFakeSidecar(t, nil)
	reg := notesFixture(t, map[string]string{"a.md": "x"})
	srv := newAIServerReg(t, config.AuthNone, reg, up.URL)
	srv.encParams = fastKDF
	nb, _ := reg.Get("work")
	t.Cleanup(func() {
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	enableEnc(t, srv)
	runs := doReqNoT(srv, "GET", "/n/work/ai/runs", "", nil)
	usage := doReqNoT(srv, "GET", "/n/work/ai/usage", "", nil)
	if usage.Code != http.StatusForbidden || !strings.Contains(usage.Body.String(), "ai_encrypted_unsupported") ||
		usage.Code != runs.Code || usage.Body.String() != runs.Body.String() {
		t.Errorf("unlocked encrypted: usage %d %s, runs %d %s", usage.Code, usage.Body, runs.Code, runs.Body)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/lock", `{}`); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d %s", rec.Code, rec.Body)
	}
	runs = doReqNoT(srv, "GET", "/n/work/ai/runs", "", nil)
	usage = doReqNoT(srv, "GET", "/n/work/ai/usage", "", nil)
	if usage.Code != http.StatusLocked || !strings.Contains(usage.Body.String(), "encryption_locked") ||
		usage.Code != runs.Code || usage.Body.String() != runs.Body.String() {
		t.Errorf("locked encrypted: usage %d %s, runs %d %s", usage.Code, usage.Body, runs.Code, runs.Body)
	}
	if up.hits.Load() != 0 {
		t.Error("an encrypted notebook reached the sidecar")
	}
}

func TestAIProxy_unixSocketUpstream(t *testing.T) {
	dir, err := os.MkdirTemp("", "ai")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "ai.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no unix sockets: %v", err)
	}
	hs := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"via":"unix"}`))
	})}
	go func() { _ = hs.Serve(ln) }()
	t.Cleanup(func() { _ = hs.Close() })
	srv := newAIServer(t, "unix:"+sock)
	if rec := aiPost(srv, "/n/work/ai/chat", `{}`, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "unix") {
		t.Errorf("unix upstream = %d %s", rec.Code, rec.Body)
	}
}

// The stream arrives event by event, and closing the browser connection
// cancels the request to the sidecar.
func TestAIProxy_sseIsIncrementalAndCancelsUpstream(t *testing.T) {
	release := make(chan struct{})
	cancelled := make(chan struct{})
	up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: retrieval\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
			_, _ = io.WriteString(w, "event: done\ndata: {}\n\n")
		case <-r.Context().Done():
			close(cancelled)
		}
	})
	srv := newAIServer(t, up.URL)
	front := httptest.NewServer(srv.http.Handler)
	t.Cleanup(front.Close)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/n/work/ai/chat/r1/stream", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" || res.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("headers = %v", res.Header)
	}
	first := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(res.Body).ReadString('\n')
		first <- line
	}()
	select {
	case line := <-first:
		if !strings.HasPrefix(line, "event: retrieval") {
			t.Errorf("first line = %q", line)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the first event was buffered until the end of the stream")
	}
	_ = res.Body.Close()
	select {
	case <-cancelled:
	case <-time.After(3 * time.Second):
		t.Fatal("closing the browser connection did not cancel the sidecar request")
	}
	close(release)
}

func TestAIProxy_streamTimeCap(t *testing.T) {
	up := newFakeSidecar(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "event: retrieval\ndata: {}\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	})
	srv := newAIServer(t, up.URL)
	srv.aiLimits.streamTimeout = 150 * time.Millisecond
	front := httptest.NewServer(srv.http.Handler)
	t.Cleanup(front.Close)
	res, err := http.Get(front.URL + "/n/work/ai/chat/r1/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	done := make(chan struct{})
	go func() { _, _ = io.Copy(io.Discard, res.Body); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("a stream outlived its time cap")
	}
}
