package httpapi

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// hostGuard refuses requests whose Host header is not one the operator
// can have meant, so a page on an attacker's domain that rebinds its DNS
// to 127.0.0.1 cannot read an unauthenticated (auth mode none) instance
// through the browser. Allowed: localhost and loopback addresses, the
// host in the listen address, NOTEROOT_ALLOWED_HOSTS entries, and, when
// the server listens on every interface, any IP literal (a name is what
// rebinding needs; an address cannot be rebound). Health probes are
// exempt so orchestrators may call by any name.
func hostGuard(listenAddr string, extra []string) func(http.Handler) http.Handler {
	listenHost, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		listenHost = listenAddr
	}
	listenHost = normalizeHost(listenHost)
	anyIP := false
	if listenHost == "" {
		anyIP = true
	} else if a, err := netip.ParseAddr(listenHost); err == nil && a.IsUnspecified() {
		anyIP = true
	}
	allowed := map[string]bool{}
	if listenHost != "" {
		allowed[listenHost] = true
	}
	for _, h := range extra {
		if h = normalizeHost(h); h != "" {
			allowed[h] = true
		}
	}
	ok := func(host string) bool {
		if host == "" {
			return false
		}
		if allowed[host] || host == "localhost" || strings.HasSuffix(host, ".localhost") {
			return true
		}
		a, err := netip.ParseAddr(host)
		if err != nil {
			return false
		}
		return a.IsLoopback() || anyIP
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || ok(normalizeHost(r.Host)) {
				next.ServeHTTP(w, r)
				return
			}
			writeJSON(w, http.StatusMisdirectedRequest, map[string]string{
				"error": "unexpected Host header; set NOTEROOT_PUBLIC_ORIGIN or add the name to NOTEROOT_ALLOWED_HOSTS",
			})
		})
	}
}

// normalizeHost lower-cases a Host value and strips the port, the
// brackets of an IPv6 literal, an IPv6 zone and a trailing dot.
func normalizeHost(h string) string {
	h = strings.TrimSpace(h)
	if host, _, err := net.SplitHostPort(h); err == nil {
		h = host
	}
	h = strings.Trim(h, "[]")
	if i := strings.IndexByte(h, '%'); i >= 0 {
		h = h[:i]
	}
	return strings.TrimSuffix(strings.ToLower(h), ".")
}
