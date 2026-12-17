package httpapi

import (
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// loginFrom posts a sign-in as if from the given peer address.
func loginFrom(srv *Server, ip, user, pass string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", strings.NewReader(loginBody(user, pass)))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://example.com")
	req.RemoteAddr = ip + ":5555"
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	return rec
}

func TestLoginThrottle_blocksAfterFiveFailuresEvenWithTheRightPassword(t *testing.T) {
	srv, buf := newLoginServer(t, nil)
	for i := 0; i < 5; i++ {
		if rec := loginFrom(srv, "198.51.100.7", testLoginUser, "wrong wrong wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, rec.Code)
		}
	}
	rec := loginFrom(srv, "198.51.100.7", testLoginUser, testLoginPass)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("right password while throttled = %d, want 429", rec.Code)
	}
	if n, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || n < 1 || n > 60 {
		t.Fatalf("Retry-After = %q", rec.Header().Get("Retry-After"))
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatal("a throttled attempt got a session")
	}
	if !strings.Contains(string(lockedBytes(buf)), "auth login throttled") {
		t.Errorf("throttling not logged: %s", string(lockedBytes(buf)))
	}
	if strings.Contains(string(lockedBytes(buf)), testLoginPass) {
		t.Error("password in log")
	}
	// Someone else is not affected by this client's failures.
	if rec := loginFrom(srv, "198.51.100.8", testLoginUser, testLoginPass); rec.Code != http.StatusNoContent {
		t.Fatalf("other client = %d", rec.Code)
	}
}

// A client holds a whole IPv6 prefix of 64 bits; failures from different
// addresses in one prefix share a budget, another prefix is unaffected.
func TestLoginThrottle_ipv6KeyedOnItsPrefix(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	from := func(ip string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login",
			strings.NewReader(loginBody(testLoginUser, "wrong wrong wrong")))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://example.com")
		req.RemoteAddr = net.JoinHostPort(ip, "5555")
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		return rec.Code
	}
	for i := 0; i < 5; i++ {
		if got := from(fmt.Sprintf("2001:db8:1:2::%x", i+1)); got != http.StatusUnauthorized {
			t.Fatalf("attempt %d = %d", i, got)
		}
	}
	if got := from("2001:db8:1:2:ffff::99"); got != http.StatusTooManyRequests {
		t.Errorf("same prefix, new address = %d, want 429", got)
	}
	if got := from("2001:db8:1:3::1"); got != http.StatusUnauthorized {
		t.Errorf("other prefix = %d, want 401", got)
	}
}

func TestLoginThrottle_successResetsTheClient(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	for i := 0; i < 4; i++ {
		loginFrom(srv, "198.51.100.7", testLoginUser, "wrong wrong wrong")
	}
	if rec := loginFrom(srv, "198.51.100.7", testLoginUser, testLoginPass); rec.Code != http.StatusNoContent {
		t.Fatalf("login = %d", rec.Code)
	}
	for i := 0; i < 4; i++ {
		if rec := loginFrom(srv, "198.51.100.7", testLoginUser, "wrong wrong wrong"); rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d after success = %d (counter was not reset)", i, rec.Code)
		}
	}
}

func TestLoginThrottle_globalLimitStopsADistributedGuess(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	for i := 0; i < 30; i++ {
		loginFrom(srv, fmt.Sprintf("203.0.113.%d", i+1), testLoginUser, "wrong wrong wrong")
	}
	rec := loginFrom(srv, "192.0.2.200", testLoginUser, testLoginPass)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("fresh address during a distributed guess = %d, want 429", rec.Code)
	}
}

func TestLoginThrottle_unknownUsersCountToo(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	for i := 0; i < 5; i++ {
		loginFrom(srv, "198.51.100.9", fmt.Sprintf("guess%d", i), "wrong wrong wrong")
	}
	if rec := loginFrom(srv, "198.51.100.9", testLoginUser, testLoginPass); rec.Code != http.StatusTooManyRequests {
		t.Fatalf("user enumeration is not throttled: %d", rec.Code)
	}
}

// A cookie-authenticated write must say where it came from. Browsers
// always send Origin (or at least Referer) on fetch writes; a request with
// neither is not one of ours.
func TestLoginCSRF_sessionWritesNeedAnOrigin(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	ck := signIn(t, srv)
	write := func(hdr map[string]string) int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/client-errors", strings.NewReader(`{"message":"x"}`))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		req.AddCookie(ck)
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := write(nil); code != http.StatusForbidden {
		t.Errorf("no Origin/Referer = %d, want 403", code)
	}
	if code := write(map[string]string{"Origin": "https://evil.example"}); code != http.StatusForbidden {
		t.Errorf("foreign Origin = %d, want 403", code)
	}
	if code := write(map[string]string{"Origin": "http://example.com"}); code == http.StatusForbidden || code == http.StatusUnauthorized {
		t.Errorf("same-origin write = %d", code)
	}
	if code := write(map[string]string{"Referer": "http://example.com/app"}); code == http.StatusForbidden || code == http.StatusUnauthorized {
		t.Errorf("same-origin Referer write = %d", code)
	}
	// Reads need nothing extra.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/notebooks", nil)
	req.AddCookie(ck)
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("GET without Origin = %d", rec.Code)
	}
}
