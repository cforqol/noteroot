package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/config"
)

func mustTrust(t *testing.T, s string) config.ProxyTrust {
	t.Helper()
	p, err := config.ParseProxyTrust(s)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
}

// What the request log calls ip must only believe forwarding headers a
// trusted peer sent, and read a multi-hop chain from the right.
func TestClientIP_trustedProxies(t *testing.T) {
	for _, tc := range []struct {
		name, trust, remote, xff, xrip, want string
	}{
		{"unset trusts any peer, leftmost hop (legacy)", "", "192.0.2.1:1", "203.0.113.9, 10.0.0.1", "", "203.0.113.9"},
		{"unset honours X-Real-IP (legacy)", "", "192.0.2.1:1", "", "203.0.113.5", "203.0.113.5"},
		{"untrusted peer: headers ignored", "10.0.0.0/8", "192.0.2.1:1", "203.0.113.9", "203.0.113.5", "192.0.2.1"},
		{"trusted peer, single hop", "10.0.0.0/8", "10.0.0.2:1", "203.0.113.9", "", "203.0.113.9"},
		{"trusted peer, forged left hop is skipped", "10.0.0.0/8", "10.0.0.2:1", "1.2.3.4, 203.0.113.9, 10.0.0.1", "", "203.0.113.9"},
		{"every hop trusted: leftmost", "10.0.0.0/8", "10.0.0.2:1", "10.0.0.7, 10.0.0.1", "", "10.0.0.7"},
		{"trusted peer falls back to X-Real-IP", "10.0.0.0/8", "10.0.0.2:1", "", "203.0.113.5", "203.0.113.5"},
		{"trusted peer, no headers", "10.0.0.0/8", "10.0.0.2:1", "", "", "10.0.0.2"},
		{"none: nothing is believed", "none", "10.0.0.2:1", "203.0.113.9", "203.0.113.5", "10.0.0.2"},
		{"ipv6 trusted peer and chain", "fd00::/8", "[fd00::2]:1", "2001:db8::9, fd00::1", "", "2001:db8::9"},
		{"ipv6 untrusted peer", "fd00::/8", "[2001:db8::2]:1", "2001:db8::9", "", "2001:db8::2"},
		{"garbage hop from trusted peer is the answer, not trusted", "10.0.0.0/8", "10.0.0.2:1", "not-an-ip, 10.0.0.1", "", "not-an-ip"},
		{"peer without a port", "10.0.0.0/8", "10.0.0.2", "203.0.113.9", "", "203.0.113.9"},
		{"unparseable peer is untrusted", "10.0.0.0/8", "weird", "203.0.113.9", "", "weird"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got string
			h := TrustProxies(mustTrust(t, tc.trust))(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				got = clientIP(r)
			}))
			req := httptest.NewRequest(http.MethodGet, "/x", nil)
			req.RemoteAddr = tc.remote
			if tc.xff != "" {
				req.Header.Set("X-Forwarded-For", tc.xff)
			}
			if tc.xrip != "" {
				req.Header.Set("X-Real-IP", tc.xrip)
			}
			h.ServeHTTP(httptest.NewRecorder(), req)
			if got != tc.want {
				t.Errorf("clientIP = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestClientIP_withoutTrustMiddlewareIsLegacy(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.RemoteAddr = "192.0.2.1:1"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := clientIP(req); got != "203.0.113.9" {
		t.Errorf("clientIP = %q", got)
	}
}

func TestAuth_forwardIdentityOnlyFromTrustedPeer(t *testing.T) {
	for _, tc := range []struct {
		name, trust, remote string
		want                int
	}{
		{"unset trusts any peer", "", "192.0.2.1:1", http.StatusOK},
		{"trusted peer", "10.0.0.0/8", "10.0.0.2:1", http.StatusOK},
		{"untrusted peer cannot sign in by header", "10.0.0.0/8", "192.0.2.1:1", http.StatusUnauthorized},
		{"none", "none", "10.0.0.2:1", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, buf := captureLogger()
			var user any
			h := Chain(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { user = r.Context().Value(keyUser) }),
				RequestID, TrustProxies(mustTrust(t, tc.trust)), Log(l), Auth(config.AuthForward))
			req := httptest.NewRequest(http.MethodGet, "/n/x/note", nil)
			req.RemoteAddr = tc.remote
			req.Header.Set("X-Auth-User", "mallory")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.want {
				t.Fatalf("status = %d, want %d", rec.Code, tc.want)
			}
			line := lastLine(buf)
			if tc.want == http.StatusOK {
				if user != "mallory" || line["user"] != "mallory" {
					t.Errorf("accepted identity lost: ctx %v, log %v", user, line["user"])
				}
				return
			}
			if line["user"] != nil || line["level"] != "WARN" || line["forwarded_identity_ignored"] != true {
				t.Errorf("rejection must be a Warn naming no user and flagging the ignored header: %v", line)
			}
			if line["request_id"] == "" || line["remote_addr"] == "" {
				t.Errorf("rejection line lacks request_id/remote_addr: %v", line)
			}
		})
	}
}

// Auth mode none never reads the header, so a peer check must not
// turn it into a 401.
func TestAuth_noneModeIgnoresTrust(t *testing.T) {
	h := Chain(okHandler(), TrustProxies(mustTrust(t, "none")), Auth(config.AuthNone))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.RemoteAddr = "192.0.2.1:1"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("status = %d", rec.Code)
	}
}

// A request with no X-Auth-User from an untrusted peer is an ordinary
// 401, not flagged as a spoof attempt.
func TestAuth_untrustedPeerWithoutHeaderIsNotFlagged(t *testing.T) {
	l, buf := captureLogger()
	h := Chain(okHandler(), RequestID, TrustProxies(mustTrust(t, "10.0.0.0/8")), Log(l), Auth(config.AuthForward))
	req := httptest.NewRequest(http.MethodGet, "/n/x/note", nil)
	req.RemoteAddr = "192.0.2.1:1"
	h.ServeHTTP(httptest.NewRecorder(), req)
	if _, flagged := lastLine(buf)["forwarded_identity_ignored"]; flagged {
		t.Error("flagged a request that sent no identity header")
	}
}

// End to end through the real server: the request line reports the peer
// as ip when the peer is untrusted, and only a trusted peer signs in.
func TestServer_trustedProxiesEndToEnd(t *testing.T) {
	reg := openTestRegistry(t, "work")
	l, buf := captureLogger()
	cfg := config.Config{DataDir: t.TempDir(), ListenAddr: ":0", LogLevel: "debug",
		AuthMode: config.AuthForward, TrustedProxies: mustTrust(t, "10.0.0.0/8")}
	srv := New(cfg, l, reg)
	stopBackgroundOnCleanup(t, srv)

	do := func(remote string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, "/admin/health", nil)
		req.RemoteAddr = remote
		req.Header.Set("X-Forwarded-For", "203.0.113.9")
		req.Header.Set("X-Auth-User", "alice")
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		return rec
	}
	if rec := do("192.0.2.1:1"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("untrusted peer got %d", rec.Code)
	}
	if line := reqLine(t, buf, "/admin/health"); line["ip"] != "192.0.2.1" || line["user"] != nil {
		t.Errorf("untrusted request line = %v", line)
	}
	if rec := do("10.0.0.2:1"); rec.Code != http.StatusOK {
		t.Fatalf("trusted peer got %d: %s", rec.Code, strings.TrimSpace(rec.Body.String()))
	}
}
