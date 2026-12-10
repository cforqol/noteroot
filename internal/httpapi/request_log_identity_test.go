package httpapi

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/notebooks"
)

// reqLine returns the request-log line for path.
func reqLine(t *testing.T, buf *bytes.Buffer, path string) map[string]any {
	t.Helper()
	// A background index build may still be logging into buf.
	capturedLogMu.Lock()
	snapshot := append([]byte(nil), buf.Bytes()...)
	capturedLogMu.Unlock()
	for _, l := range bytes.Split(bytes.TrimSpace(snapshot), []byte("\n")) {
		m := map[string]any{}
		if json.Unmarshal(l, &m) == nil && m["msg"] == "req" && m["path"] == path {
			return m
		}
	}
	t.Fatalf("no request line for %s: %s", path, snapshot)
	return nil
}

func loggedServer(t *testing.T, mode config.AuthMode, reg *notebooks.Registry) (*Server, *bytes.Buffer) {
	t.Helper()
	if reg == nil {
		reg, _ = notebooks.Open(t.TempDir())
	}
	l, buf := captureLogger()
	cfg := config.Config{DataDir: filepath.Join(t.TempDir(), "data"), ListenAddr: ":0", LogLevel: "debug", AuthMode: mode}
	return New(cfg, l, reg), buf
}

// The request log names a user only when the Auth middleware accepted
// one. Log sits outside Auth, so reading the header itself would let
// any caller of an unauthenticated route sign the log line.
func TestLog_userIsOnlyWhatAuthAccepted(t *testing.T) {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	for _, tc := range []struct {
		name string
		h    http.Handler
		want any
	}{
		{"no auth middleware", ok, nil},
		{"auth mode none", Auth(config.AuthNone)(ok), nil},
		{"auth mode forward", Auth(config.AuthForward)(ok), "mallory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, buf := captureLogger()
			req := httptest.NewRequest(http.MethodGet, "/n/x/note", nil)
			req.Header.Set("X-Auth-User", "mallory")
			Chain(tc.h, RequestID, Log(l)).ServeHTTP(httptest.NewRecorder(), req)
			if got := lastLine(buf)["user"]; got != tc.want {
				t.Errorf("user = %v, want %v", got, tc.want)
			}
		})
	}
}

// ip is whatever the forwarding headers claim; remote_addr is the peer
// the connection really came from, so a spoofed chain is visible.
func TestLog_recordsThePeerBesideTheClaimedIP(t *testing.T) {
	for _, tc := range []struct{ name, xff, remote, ip, peer string }{
		{"forwarded", "203.0.113.9, 10.0.0.1", "192.0.2.1:1234", "203.0.113.9", "192.0.2.1"},
		{"direct", "", "192.0.2.7:1234", "192.0.2.7", "192.0.2.7"},
		{"no port", "", "weird", "weird", "weird"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, buf := captureLogger()
			req := httptest.NewRequest(http.MethodGet, "/n/x/note", nil)
			req.RemoteAddr = tc.remote
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}), RequestID, Log(l)).
				ServeHTTP(httptest.NewRecorder(), req)
			line := lastLine(buf)
			if line["ip"] != tc.ip || line["remote_addr"] != tc.peer {
				t.Errorf("ip = %v, remote_addr = %v; want %s, %s", line["ip"], line["remote_addr"], tc.ip, tc.peer)
			}
		})
	}
}

// setPrincipal outside a logged request (a handler called directly, as
// tests do) is a no-op rather than a panic.
func TestSetPrincipal_withoutRequestLog(t *testing.T) {
	setPrincipal(httptest.NewRequest(http.MethodGet, "/", nil).Context(), "anyone")
}

func TestRequestLog_integration_identity(t *testing.T) {
	t.Run("spoofed header on an open server is not logged as the user", func(t *testing.T) {
		srv, buf := loggedServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "a"}))
		rec := get(t, srv, "/n/work/tree", map[string]string{"X-Auth-User": "admin"})
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if u, ok := reqLine(t, buf, "/n/work/tree")["user"]; ok {
			t.Errorf("user = %v, want none", u)
		}
	})

	t.Run("forward auth logs the proxy's user", func(t *testing.T) {
		srv, buf := loggedServer(t, config.AuthForward, notesFixture(t, map[string]string{"a.md": "a"}))
		get(t, srv, "/n/work/tree", map[string]string{"X-Auth-User": "alice"})
		if u := reqLine(t, buf, "/n/work/tree")["user"]; u != "alice" {
			t.Errorf("user = %v, want alice", u)
		}
	})

	t.Run("bearer route logs the token, not a claimed header", func(t *testing.T) {
		srv, buf := loggedServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "a"}))
		tok := issueToken(t, srv, `{"name":"ci","scopes":"tree:read"}`)
		hdr := map[string]string{"Authorization": "Bearer " + tok.Token, "X-Auth-User": "admin"}
		if rec := get(t, srv, "/api/v1/n/work/tree", hdr); rec.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", rec.Code, rec.Body)
		}
		line := reqLine(t, buf, "/api/v1/n/work/tree")
		if line["user"] != "token:ci" {
			t.Errorf("user = %v, want token:ci", line["user"])
		}
		if strings.Contains(buf.String(), tok.Token) {
			t.Error("the bearer token itself reached the log")
		}
	})

	t.Run("rejected bearer token names nobody", func(t *testing.T) {
		srv, buf := loggedServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "a"}))
		hdr := map[string]string{"Authorization": "Bearer wrong", "X-Auth-User": "admin"}
		if rec := get(t, srv, "/api/v1/n/work/tree", hdr); rec.Code != http.StatusUnauthorized {
			t.Fatalf("status = %d", rec.Code)
		}
		if u, ok := reqLine(t, buf, "/api/v1/n/work/tree")["user"]; ok {
			t.Errorf("user = %v, want none", u)
		}
	})
}
