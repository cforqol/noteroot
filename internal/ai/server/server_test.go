package server

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"noteroot/internal/ai/indexer"
)

const (
	proxySecret = "proxy-secret-0123456789-0123456789-abcd"
	hookSecret  = "hook-secret-0123456789-0123456789-abcdef"
)

type fakeNB struct {
	mu       sync.Mutex
	hints    []indexer.Hint
	triggers int
	status   indexer.Status
}

func (f *fakeNB) Hint(h indexer.Hint) { f.mu.Lock(); f.hints = append(f.hints, h); f.mu.Unlock() }
func (f *fakeNB) Trigger()            { f.mu.Lock(); f.triggers++; f.mu.Unlock() }
func (f *fakeNB) Status() indexer.Status {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}
func (f *fakeNB) got() []indexer.Hint {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]indexer.Hint(nil), f.hints...)
}

type rig struct {
	t    *testing.T
	srv  *Server
	nb   *fakeNB
	logs *bytes.Buffer
}

func newRig(t *testing.T, mutate func(*Options)) *rig {
	t.Helper()
	nb := &fakeNB{status: indexer.Status{State: indexer.StateIdle, Files: 3, Chunks: 9, Model: "m1"}}
	logs := &bytes.Buffer{}
	o := Options{
		ProxySecret: proxySecret,
		Notebooks:   map[string]Notebook{"work": {Index: nb, HookSecret: hookSecret}},
		MaxHookBody: 1024,
		Log:         slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
	}
	if mutate != nil {
		mutate(&o)
	}
	return &rig{t: t, srv: New(o), nb: nb, logs: logs}
}

func (r *rig) do(method, target string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	r.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func authed(extra map[string]string) map[string]string {
	h := map[string]string{SecretHeader: proxySecret, NotebookHeader: "work"}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

func sign(secret string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func payload(event, path, actor, delivery string, data map[string]any) []byte {
	b, _ := json.Marshal(map[string]any{
		"event": event, "slug": "work", "path": path, "actor": actor, "origin": "api", "depth": 0, "count": 1,
		"data": data, "delivery": delivery, "ts": time.Now().UTC().Format(time.RFC3339),
	})
	return b
}

func (r *rig) hook(body []byte, sig string, extra map[string]string) *httptest.ResponseRecorder {
	h := map[string]string{"X-Noteroot-Slug": "work", "Content-Type": "application/json"}
	if sig != "" {
		h["X-Noteroot-Signature"] = sig
	}
	for k, v := range extra {
		h[k] = v
	}
	return r.do(http.MethodPost, "/hook", body, h)
}

func TestSharedSecret_everyRouteExceptTheSignedHook(t *testing.T) {
	r := newRig(t, nil)
	routes := [][2]string{{"GET", "/health"}, {"POST", "/index/reconcile"}, {"GET", "/runs"}, {"GET", "/usage"}, {"POST", "/chat"}, {"GET", "/nothing"}, {"GET", "/"}}
	for _, rt := range routes {
		for name, hdr := range map[string]map[string]string{
			"missing":    {NotebookHeader: "work"},
			"wrong":      {SecretHeader: "wrong-secret-0123456789", NotebookHeader: "work"},
			"prefix":     {SecretHeader: proxySecret[:len(proxySecret)-1], NotebookHeader: "work"},
			"extended":   {SecretHeader: proxySecret + "x", NotebookHeader: "work"},
			"empty":      {SecretHeader: "", NotebookHeader: "work"},
			"authz only": {"Authorization": "Bearer " + proxySecret},
		} {
			rec := r.do(rt[0], rt[1], nil, hdr)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s (%s): %d", rt[0], rt[1], name, rec.Code)
			}
			if strings.Contains(rec.Body.String(), proxySecret) {
				t.Errorf("answer repeats the secret")
			}
		}
	}
	if rec := r.do("GET", "/health", nil, authed(nil)); rec.Code != http.StatusOK {
		t.Errorf("authed health = %d", rec.Code)
	}
}

func TestHealth_reportsStateAndLockedWithoutNoteText(t *testing.T) {
	r := newRig(t, nil)
	get := func() map[string]any {
		rec := r.do("GET", "/health", nil, authed(nil))
		if rec.Code != 200 || !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") ||
			rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("health: %d %v", rec.Code, rec.Header())
		}
		var m map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	m := get()
	idx := m["index"].(map[string]any)
	if m["locked"] != false || idx["state"] != "idle" || idx["files"] != float64(3) || idx["chunks"] != float64(9) || m["embedder"].(map[string]any)["model"] != "m1" {
		t.Errorf("health = %v", m)
	}
	if m["provider"] != false {
		t.Errorf("provider = %v", m["provider"])
	}
	r.nb.mu.Lock()
	r.nb.status = indexer.Status{State: indexer.StateLocked, Reason: indexer.ReasonEncryptionLocked}
	r.nb.mu.Unlock()
	m = get()
	if m["locked"] != true || m["index"].(map[string]any)["reason"] != "encryption_locked" {
		t.Errorf("locked health = %v", m)
	}
	r.nb.mu.Lock()
	r.nb.status = indexer.Status{State: indexer.StatePaused, Reason: indexer.ReasonEmbedderDown}
	r.nb.mu.Unlock()
	if m = get(); m["embedder"].(map[string]any)["state"] != "down" {
		t.Errorf("embedder state = %v", m["embedder"])
	}
}

func TestHealth_remoteEmbedderIsShown(t *testing.T) {
	r := newRig(t, func(o *Options) { o.RemoteEmbedder = true })
	var m map[string]any
	_ = json.Unmarshal(r.do("GET", "/health", nil, authed(nil)).Body.Bytes(), &m)
	if m["embedder"].(map[string]any)["remote"] != true {
		t.Errorf("health = %v", m)
	}
}

func TestNotebookHeader(t *testing.T) {
	r := newRig(t, nil)
	for name, hdr := range map[string]map[string]string{
		"missing": {SecretHeader: proxySecret},
		"bad":     {SecretHeader: proxySecret, NotebookHeader: "../x"},
	} {
		if rec := r.do("GET", "/health", nil, hdr); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
	if rec := r.do("GET", "/health", nil, authed(map[string]string{NotebookHeader: "other"})); rec.Code != http.StatusNotFound {
		t.Errorf("not allowlisted notebook = %d", rec.Code)
	}
}

func TestReconcileRoute(t *testing.T) {
	r := newRig(t, nil)
	if rec := r.do("GET", "/index/reconcile", nil, authed(nil)); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET = %d", rec.Code)
	}
	rec := r.do("POST", "/index/reconcile", nil, authed(nil))
	if rec.Code != http.StatusAccepted || r.nb.triggers != 1 {
		t.Errorf("POST = %d triggers=%d", rec.Code, r.nb.triggers)
	}
}

func TestUnroutedPathsAre404AfterAuth(t *testing.T) {
	r := newRig(t, nil)
	for _, p := range []string{"/x", "/chat/x", "/chat/abc/other", "/health/x", "/hook/x"} {
		if rec := r.do("GET", p, nil, authed(nil)); rec.Code != http.StatusNotFound {
			t.Errorf("%s = %d", p, rec.Code)
		}
	}
}

func TestHook_HMAC_validWrongMissingAndMalformed(t *testing.T) {
	r := newRig(t, nil)
	body := payload("note.write", "a.md", "user", "d-1", map[string]any{"sha": "abc", "created": true})
	cases := map[string]struct {
		sig  string
		want int
	}{
		"valid":          {sign(hookSecret, body), 202},
		"wrong secret":   {sign("another-secret-0123456789", body), 401},
		"wrong body":     {sign(hookSecret, append([]byte(nil), body[1:]...)), 401},
		"missing":        {"", 401},
		"no prefix":      {strings.TrimPrefix(sign(hookSecret, body), "sha256="), 401},
		"not hex":        {"sha256=zz", 401},
		"short":          {"sha256=" + sign(hookSecret, body)[7:20], 401},
		"upper algo":     {"SHA256=" + sign(hookSecret, body)[7:], 401},
		"sha1 prefix":    {"sha1=" + sign(hookSecret, body)[7:], 401},
		"signed with ts": {signTS(hookSecret, "1", body), 401},
	}
	for name, tc := range cases {
		before := len(r.nb.got())
		rec := r.hook(body, tc.sig, map[string]string{"X-Noteroot-Delivery": "d-" + name})
		if rec.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, rec.Code, tc.want)
		}
		if tc.want != 202 && len(r.nb.got()) != before {
			t.Errorf("%s: a forged delivery reached the indexer", name)
		}
	}
	if got := r.nb.got(); len(got) != 1 || got[0].SHA != "abc" || got[0].Path != "a.md" || got[0].Event != "note.write" {
		t.Errorf("hints = %+v", got)
	}
}

func signTS(secret, ts string, body []byte) string {
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(ts + "."))
	m.Write(body)
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func TestHook_usesTheRawBodyBytes(t *testing.T) {
	r := newRig(t, nil)
	// Same JSON value, different bytes: whitespace and key order are signed as sent.
	body := []byte(`{ "delivery":"raw-1",  "event":"note.write", "path":"a.md", "slug":"work", "actor":"user" }`)
	if rec := r.hook(body, sign(hookSecret, body), nil); rec.Code != 202 {
		t.Errorf("raw body with odd whitespace: %d", rec.Code)
	}
	re, _ := json.Marshal(json.RawMessage(body))
	if !bytes.Equal(re, body) { // json.Marshal compacts: a handler that re-encoded would fail
		if rec := r.hook(body, sign(hookSecret, re), map[string]string{}); rec.Code != 401 {
			t.Errorf("signature over a re-encoded body accepted: %d", rec.Code)
		}
	}
}

func TestHook_bodySizeCap(t *testing.T) {
	r := newRig(t, nil)
	big := append(payload("note.write", "a.md", "user", "big-1", nil), bytes.Repeat([]byte(" "), 2048)...)
	rec := r.hook(big, sign(hookSecret, big), nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize body: %d", rec.Code)
	}
	// A declared length over the cap is refused before the body is read.
	req := httptest.NewRequest("POST", "/hook", strings.NewReader("{}"))
	req.ContentLength = 10 << 20
	req.Header.Set("X-Noteroot-Slug", "work")
	w := httptest.NewRecorder()
	r.srv.Handler().ServeHTTP(w, req)
	if w.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("declared length: %d", w.Code)
	}
	if len(r.nb.got()) != 0 {
		t.Error("oversize body reached the indexer")
	}
}

func TestHook_dedupeOnDeliveryID(t *testing.T) {
	r := newRig(t, nil)
	body := payload("note.write", "a.md", "user", "dup-1", nil)
	for i, want := range []int{202, 200, 200} {
		if rec := r.hook(body, sign(hookSecret, body), nil); rec.Code != want {
			t.Errorf("delivery %d: %d, want %d", i, rec.Code, want)
		}
	}
	if len(r.nb.got()) != 1 {
		t.Errorf("hints = %d", len(r.nb.got()))
	}
	// A forged repeat must not poison the dedupe table for the real delivery.
	b2 := payload("note.write", "b.md", "user", "poison-1", nil)
	if rec := r.hook(b2, "sha256="+strings.Repeat("0", 64), nil); rec.Code != 401 {
		t.Fatalf("forged = %d", rec.Code)
	}
	if rec := r.hook(b2, sign(hookSecret, b2), nil); rec.Code != 202 {
		t.Errorf("real delivery after a forged one = %d", rec.Code)
	}
}

func TestHook_dedupeTableIsBounded(t *testing.T) {
	r := newRig(t, func(o *Options) { o.DedupeSize = 4 })
	for i := 0; i < 20; i++ {
		b := payload("note.write", fmt.Sprintf("n%d.md", i), "user", fmt.Sprint("id-", i), nil)
		r.hook(b, sign(hookSecret, b), nil)
	}
	if n := r.srv.dedupeLen(); n > 4 {
		t.Errorf("dedupe table has %d entries", n)
	}
	// The oldest id was evicted, so it is processed again.
	b := payload("note.write", "n0.md", "user", "id-0", nil)
	if rec := r.hook(b, sign(hookSecret, b), nil); rec.Code != 202 {
		t.Errorf("evicted id = %d", rec.Code)
	}
}

func TestHook_validationAfterTheSignature(t *testing.T) {
	r := newRig(t, nil)
	for name, tc := range map[string]struct {
		body []byte
		hdr  map[string]string
		want int
	}{
		"not json":       {[]byte("hello"), nil, 400},
		"slug mismatch":  {[]byte(`{"event":"note.write","slug":"other","path":"a.md","delivery":"x1"}`), nil, 400},
		"no delivery":    {[]byte(`{"event":"note.write","slug":"work","path":"a.md"}`), nil, 400},
		"bad delivery":   {[]byte(`{"event":"note.write","slug":"work","path":"a.md","delivery":"a b\n"}`), nil, 400},
		"unknown event":  {[]byte(`{"event":"folder.create","slug":"work","path":"a","delivery":"x2"}`), nil, 202},
		"unknown slug":   {[]byte(`{}`), map[string]string{"X-Noteroot-Slug": "nope"}, 401},
		"no slug header": {[]byte(`{}`), map[string]string{"X-Noteroot-Slug": ""}, 401},
	} {
		sig := sign(hookSecret, tc.body)
		rec := r.hook(tc.body, sig, tc.hdr)
		if rec.Code != tc.want {
			t.Errorf("%s: %d, want %d", name, rec.Code, tc.want)
		}
	}
	if rec := r.do("GET", "/hook", nil, nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET /hook = %d", rec.Code)
	}
}

func TestHook_notebookWithoutSecretIsInert(t *testing.T) {
	r := newRig(t, func(o *Options) { o.Notebooks["work"] = Notebook{Index: &fakeNB{}} })
	body := payload("note.write", "a.md", "user", "n-1", nil)
	for _, sig := range []string{sign("", body), sign(hookSecret, body), ""} {
		if rec := r.hook(body, sig, nil); rec.Code != http.StatusUnauthorized {
			t.Errorf("hook without a configured secret = %d", rec.Code)
		}
	}
}

func TestHook_renameCarriesFrom(t *testing.T) {
	r := newRig(t, nil)
	body := payload("note.rename", "new.md", "user", "r-1", map[string]any{"from": "old.md", "uid": "u"})
	r.hook(body, sign(hookSecret, body), nil)
	if got := r.nb.got(); len(got) != 1 || got[0].From != "old.md" || got[0].Path != "new.md" {
		t.Errorf("hints = %+v", got)
	}
}

func TestLogs_neverCarrySecretsOrSignatures(t *testing.T) {
	r := newRig(t, nil)
	body := payload("note.write", "SECRET-PATH-TEXT.md", "user", "l-1", nil)
	r.hook(body, "sha256="+strings.Repeat("a", 64), nil)
	r.do("GET", "/health", nil, map[string]string{SecretHeader: "guess-guess-guess-guess", NotebookHeader: "work"})
	r.hook(body, sign(hookSecret, body), map[string]string{"X-Noteroot-Delivery": "l-1"})
	out := r.logs.String()
	for _, bad := range []string{proxySecret, hookSecret, "guess-guess", strings.Repeat("a", 64), "SECRET-PATH-TEXT"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks %q", bad)
		}
	}
	for _, want := range []string{"webhook signature rejected", "webhook accepted", "request rejected"} {
		if !strings.Contains(out, want) {
			t.Errorf("log lacks %q:\n%s", want, out)
		}
	}
}

func TestListenAndServe_unixAndTCP(t *testing.T) {
	r := newRig(t, nil)
	ln, err := Listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	hs := r.srv.HTTPServer()
	go func() { _ = hs.Serve(ln) }()
	defer hs.Close()
	req, _ := http.NewRequest("GET", "http://"+ln.Addr().String()+"/health", nil)
	req.Header.Set(SecretHeader, proxySecret)
	req.Header.Set(NotebookHeader, "work")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("health over TCP: %v %v", resp, err)
	}
	_ = resp.Body.Close()
	if hs.ReadHeaderTimeout == 0 || hs.WriteTimeout == 0 || hs.MaxHeaderBytes == 0 {
		t.Errorf("server lacks timeouts: %+v", hs)
	}
	if _, err := Listen("0.0.0.0:0"); err == nil {
		t.Error("non-loopback bind accepted")
	}
	if _, err := Listen("unix:relative.sock"); err == nil {
		t.Error("relative socket accepted")
	}
}
