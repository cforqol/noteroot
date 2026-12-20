package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"

	"noteroot/internal/config"
)

// These tests put a real reverse proxy in front of the server, over real
// TCP, the way Traefik sits in front of noteroot (#346): the server sees
// the proxy as its peer and learns the client only from X-Forwarded-For.
// docs/traefik-auth.md has the matching manual checklist for a live setup.

// proxyTo starts a reverse proxy in front of h. The client's address comes
// from the X-Test-Client header, as the proxy's own view of the connection.
// overwrite=true replaces any X-Forwarded-For the client sent (Traefik with
// untrusted forwarded headers); false appends to it (nginx, a plain proxy).
func proxyTo(t *testing.T, h http.Handler, overwrite bool) *httptest.Server {
	t.Helper()
	backend := httptest.NewServer(h)
	t.Cleanup(backend.Close)
	target, err := url.Parse(backend.URL)
	if err != nil {
		t.Fatal(err)
	}
	rp := httputil.NewSingleHostReverseProxy(target)
	director := rp.Director
	rp.Director = func(r *http.Request) {
		client := r.Header.Get("X-Test-Client")
		r.Header.Del("X-Test-Client")
		host := r.Host // a proxy keeps the Host the client asked for
		director(r)
		r.Host = host
		if overwrite {
			r.Header.Set("X-Forwarded-For", client)
		} else if prior := r.Header.Get("X-Forwarded-For"); prior != "" {
			r.Header.Set("X-Forwarded-For", prior+", "+client)
		} else {
			r.Header.Set("X-Forwarded-For", client)
		}
	}
	front := httptest.NewServer(rp)
	t.Cleanup(front.Close)
	return front
}

func proxiedLogin(t *testing.T, front *httptest.Server, client, forged, pass string) int {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, front.URL+"/api/v1/auth/login", strings.NewReader(loginBody(testLoginUser, pass)))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "example.com"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	req.Header.Set("X-Test-Client", client)
	if forged != "" {
		req.Header.Set("X-Forwarded-For", forged)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func trustLoopbackProxy(t *testing.T) func(*config.Config) {
	t.Helper()
	tp, err := config.ParseProxyTrust("127.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	return func(c *config.Config) { c.TrustedProxies = tp }
}

func TestProxyChain_loginThrottleIsPerClientBehindATrustedProxy(t *testing.T) {
	for name, overwrite := range map[string]bool{"proxy overwrites X-Forwarded-For": true, "proxy appends to X-Forwarded-For": false} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newLoginServer(t, trustLoopbackProxy(t))
			front := proxyTo(t, srv.http.Handler, overwrite)

			for i := 0; i < 6; i++ {
				// the attacker also sends a forged hop for every guess
				proxiedLogin(t, front, "203.0.113.5", "198.51.100."+string(rune('1'+i)), "wrong wrong wrong")
			}
			if got := proxiedLogin(t, front, "203.0.113.5", "198.51.100.77", testLoginPass); got != http.StatusTooManyRequests {
				t.Errorf("throttled client with the right password = %d, want 429", got)
			}
			if got := proxiedLogin(t, front, "203.0.113.6", "", testLoginPass); got != http.StatusNoContent {
				t.Errorf("a different client behind the same proxy = %d, want 204 (the throttle must not be shared)", got)
			}
		})
	}
}

// The symptom to look for on a live system: without NOTEROOT_TRUSTED_PROXIES
// the peer is the proxy, so every client shares one budget. Safe (nobody
// evades) but one attacker locks everyone out.
func TestProxyChain_withoutTrustedProxiesAllClientsShareTheProxyBudget(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	front := proxyTo(t, srv.http.Handler, true)
	for i := 0; i < 6; i++ {
		proxiedLogin(t, front, "203.0.113.5", "", "wrong wrong wrong")
	}
	if got := proxiedLogin(t, front, "203.0.113.6", "", testLoginPass); got != http.StatusTooManyRequests {
		t.Errorf("another client = %d, want 429 (shared proxy budget; set NOTEROOT_TRUSTED_PROXIES)", got)
	}
}

func TestProxyChain_hostGuardSeesTheHostTheClientAsked(t *testing.T) {
	srv := hostCheckServer(t, "127.0.0.1:8080", "notes.lan")
	front := proxyTo(t, srv.http.Handler, true)
	get := func(host string) int {
		req, err := http.NewRequest(http.MethodGet, front.URL+"/n/work/tree", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = host
		req.Header.Set("X-Test-Client", "203.0.113.5")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := get("evil.example.com"); got != http.StatusMisdirectedRequest {
		t.Errorf("forged Host through the proxy = %d, want 421", got)
	}
	if got := get("notes.lan"); got == http.StatusMisdirectedRequest {
		t.Errorf("an allowed Host through the proxy was refused (%d)", got)
	}
}
