package httpapi

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

// hostGuard refuses requests whose Host header is not one the operator
// can have meant, so a page on an attacker's domain that rebinds its DNS
// to 127.0.0.1 cannot read an unauthenticated (auth mode none) instance
// through the browser. Allowed: localhost and loopback addresses, the
// host in the listen address, the hosts of NOTEROOT_PUBLIC_ORIGIN, NOTEROOT_ALLOWED_HOSTS
// entries (deprecated), the first X-Forwarded-Host from a peer in an explicitly
// set NOTEROOT_TRUSTED_PROXIES when it is one of those listed hosts (a proxy
// that rewrites Host; ignored when the setting is unset), and, when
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
	listed := func(host string) bool { return host != "" && allowed[host] }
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
			if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" || ok(normalizeHost(r.Host)) || forwardedListed(r, listed) {
				next.ServeHTTP(w, r)
				return
			}
			host := clip(r.Host)
			slog.Warn("host header refused", "host", host, "request_id", requestIDFrom(r.Context()))
			writeJSON(w, http.StatusMisdirectedRequest, map[string]string{
				"error": "unexpected Host header " + strconv.Quote(host) + "; add its origin to NOTEROOT_PUBLIC_ORIGIN, the origin " +
					"browsers use: scheme, host and port (comma separated for several), e.g. https://" + host +
					" or http://" + host + " as the browser address bar shows it; the port is part of the origin",
			})
		})
	}
}

// forwardedListed reports whether a trusted proxy passed on, in the first
// X-Forwarded-Host value, a host the operator listed. Only an explicitly
// restricted NOTEROOT_TRUSTED_PROXIES counts: with it unset every peer is
// "trusted", and a rebinding page can send this header itself.
func forwardedListed(r *http.Request, listed func(string) bool) bool {
	fh := r.Header.Get("X-Forwarded-Host")
	if t := proxyPolicy(r); fh == "" || t == nil || !t.Restricted() || !peerTrusted(r) {
		return false
	}
	first, _, _ := strings.Cut(fh, ",")
	return listed(normalizeHost(first))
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
