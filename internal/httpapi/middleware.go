package httpapi

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"runtime/debug"
	"strings"
	"time"

	"noteroot/internal/config"
	rlog "noteroot/internal/log"
)

// SecurityHeaders sets conservative security response headers on every reply.
// The CSP allows no third-party script or image host (highlight.js, Mermaid and
// D2 are vendored; remote images only from NOTEROOT_IMAGE_HOSTS), and blob: URLs
// produced by the PDF/epub viewer and the vim.wasm and D2 workers.
// 'wasm-unsafe-eval' lets the browser compile vim.wasm — without it the
// Vim editor never starts — and nothing else: JavaScript eval and inline
// scripts stay blocked.
// When S3 or Slink are configured the browser must fetch() their endpoints
// directly (presigned PUTs, Slink uploads); those origins are added to
// connect-src via extraConnectOrigins.
func SecurityHeaders(next http.Handler) http.Handler {
	return securityHeadersMW("'self'", "", next)
}

// SecurityHeadersFor returns a SecurityHeaders middleware that also allows
// the given extra origins in connect-src (space-separated list appended
// after 'self'). Origins that are empty or equal to 'self' are skipped.
func SecurityHeadersFor(extraConnectOrigins string) func(http.Handler) http.Handler {
	return SecurityHeadersWith(extraConnectOrigins, "")
}

// SecurityHeadersWith is SecurityHeadersFor that also allows the given
// space-separated sources in img-src (see config.ImageSources). Without
// any, a page loads images only from this server, data: and blob: URLs, so a
// note cannot make the browser contact another host (#346).
func SecurityHeadersWith(extraConnectOrigins, extraImageSources string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		connectSrc := "'self'"
		if extraConnectOrigins != "" {
			connectSrc += " " + extraConnectOrigins
		}
		return securityHeadersMW(connectSrc, extraImageSources, next)
	}
}

func securityHeadersMW(connectSrc, extraImageSources string, next http.Handler) http.Handler {
	imgSrc := "'self' data: blob:"
	if extraImageSources != "" {
		imgSrc += " " + extraImageSources
	}
	csp := "default-src 'none'; " +
		"script-src 'self' 'wasm-unsafe-eval'; " +
		"style-src 'self'; " +
		"img-src " + imgSrc + "; " +
		"manifest-src 'self'; " +
		"media-src 'self' blob:; " +
		"connect-src " + connectSrc + "; " +
		"font-src 'self'; " +
		"worker-src 'self' blob:; " +
		"object-src 'self' blob:; " +
		"frame-src 'self' blob:; " +
		"frame-ancestors 'self'; " +
		"base-uri 'self'; " +
		"form-action 'self'"
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "SAMEORIGIN")
		w.Header().Set("Referrer-Policy", "strict-origin-when-cross-origin")
		// The page itself may record voice (#94); nested frames and
		// plugins may not, and camera and location stay off.
		w.Header().Set("Permissions-Policy", "microphone=(self), camera=(), geolocation=()")
		next.ServeHTTP(w, r)
	})
}

// connectOriginFor extracts the scheme+host from a URL string.
// Returns "" for empty or unparseable URLs.
func connectOriginFor(rawURL string) string {
	if rawURL == "" {
		return ""
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

type ctxKey string

const (
	keyUser      ctxKey = "user"
	keyPrincipal ctxKey = "principal"
	keyProxies   ctxKey = "proxies"
)

// principal is how an authenticating middleware tells Log, which wraps
// it and so never sees the context it derives, who the request turned
// out to be.
type principal struct {
	user string
	// ignoredIdentity is set when an X-Auth-User header arrived from a
	// peer that is not a trusted proxy and was therefore not believed.
	ignoredIdentity bool
}

// setPrincipal records the identity a request authenticated as, for
// the request log. Outside a logged request it does nothing.
func setPrincipal(ctx context.Context, user string) {
	if p, ok := ctx.Value(keyPrincipal).(*principal); ok {
		p.user = user
	}
}

// TrustProxies records which peers may vouch for forwarding headers
// (NOTEROOT_TRUSTED_PROXIES) so clientIP and Auth can consult it. It
// must sit outside Log so the request line sees the same decision.
func TrustProxies(t config.ProxyTrust) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyProxies, &t)))
		})
	}
}

// proxyPolicy is the trust recorded by TrustProxies; without the
// middleware every peer is trusted, as before the setting existed.
func proxyPolicy(r *http.Request) *config.ProxyTrust {
	t, _ := r.Context().Value(keyProxies).(*config.ProxyTrust)
	return t
}

// peerTrusted reports whether the connecting peer may supply forwarding
// headers and a forward-auth identity. A peer address that does not
// parse is never trusted by a restricted policy.
func peerTrusted(r *http.Request) bool {
	t := proxyPolicy(r)
	if t == nil || !t.Restricted() {
		return true
	}
	addr, err := netip.ParseAddr(peerAddr(r))
	return err == nil && t.Trusts(addr)
}

// peerAddr is the host the connection came from, whatever the
// forwarding headers say.
func peerAddr(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b [8]byte
		_, _ = rand.Read(b[:])
		id := hex.EncodeToString(b[:])
		w.Header().Set("X-Request-Id", id)
		next.ServeHTTP(w, r.WithContext(rlog.WithRequestID(r.Context(), id)))
	})
}

// requestIDFrom returns the ID RequestID stored on ctx ("" if none). The
// id lives in internal/log's context key so the layers below httpapi (the
// index, git, S3 and plugin traces) can read it too.
func requestIDFrom(ctx context.Context) string { return rlog.RequestIDFrom(ctx) }

func Recover(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					log.Error("panic", "err", fmt.Sprint(rec), "method", r.Method, "path", r.URL.Path,
						"request_id", requestIDFrom(r.Context()), "stack", string(debug.Stack()))
					writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

type statusWriter struct {
	http.ResponseWriter
	code  int
	bytes int64
	// excerpt holds the start of a 5xx body (the client-facing error
	// message) so the request line says why, even for the many handlers
	// that return a 500 without logging the cause themselves.
	excerpt []byte
}

const maxExcerpt = 256

func (sw *statusWriter) WriteHeader(code int) {
	sw.code = code
	sw.ResponseWriter.WriteHeader(code)
}

func (sw *statusWriter) Write(p []byte) (int, error) {
	n, err := sw.ResponseWriter.Write(p)
	sw.bytes += int64(n)
	if sw.code >= 500 && len(sw.excerpt) < maxExcerpt {
		room := maxExcerpt - len(sw.excerpt)
		if room > n {
			room = n
		}
		sw.excerpt = append(sw.excerpt, p[:room]...)
	}
	return n, err
}

// Flush keeps streaming handlers (SSE, exports) working through the logger.
func (sw *statusWriter) Flush() {
	if f, ok := sw.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sw *statusWriter) Unwrap() http.ResponseWriter { return sw.ResponseWriter }

// maxLoggedHeader bounds client-controlled values (X-Auth-User,
// X-Forwarded-For) that end up in the request log.
const maxLoggedHeader = 128

func clip(s string) string {
	if len(s) > maxLoggedHeader {
		return s[:maxLoggedHeader] + "..."
	}
	return s
}

// requestLogLevel grades a finished request: failures are loud (5xx
// Error, 4xx Warn) so they survive a raised NOTEROOT_LOG_LEVEL, while
// health probes and static-asset hits are Debug noise.
func requestLogLevel(path string, status int) slog.Level {
	switch {
	case status >= 500:
		return slog.LevelError
	case status >= 400:
		return slog.LevelWarn
	case path == "/healthz" || path == "/readyz":
		return slog.LevelDebug
	}
	for _, p := range []string{"/n/", "/api/", "/hooks/", "/admin/"} {
		if strings.HasPrefix(path, p) {
			return slog.LevelInfo
		}
	}
	return slog.LevelDebug
}

// clientIP is the address the request claims to come from. With no
// trusted-proxy restriction it is the first X-Forwarded-For hop, then
// X-Real-IP, then the peer. With one, forwarding headers count only from
// a trusted peer, and X-Forwarded-For is read from the right: hops added
// by trusted proxies are skipped and the first one that is not trusted
// is the client, so a hop the client forged on the left is never reached.
func clientIP(r *http.Request) string {
	if !peerTrusted(r) {
		return peerAddr(r)
	}
	t := proxyPolicy(r)
	restricted := t != nil && t.Restricted()
	if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
		hops := strings.Split(xff, ",")
		if !restricted {
			if ip := strings.TrimSpace(hops[0]); ip != "" {
				return ip
			}
		} else {
			leftmost := ""
			for i := len(hops) - 1; i >= 0; i-- {
				ip := strings.TrimSpace(hops[i])
				if ip == "" {
					continue
				}
				leftmost = ip
				if addr, err := netip.ParseAddr(ip); err != nil || !t.Trusts(addr) {
					return ip
				}
			}
			if leftmost != "" {
				return leftmost
			}
		}
	}
	if xrip := strings.TrimSpace(r.Header.Get("X-Real-IP")); xrip != "" {
		return xrip
	}
	return peerAddr(r)
}

// throttleKey is the address a per-client limit (the login throttle) is
// keyed on. Forwarding headers are client-controlled unless a configured
// trusted proxy vouches for them, so with NOTEROOT_TRUSTED_PROXIES unset
// the key is the real peer: rotating X-Forwarded-For buys no fresh budget.
func throttleKey(r *http.Request) string {
	ip := peerAddr(r)
	if t := proxyPolicy(r); t != nil && t.Restricted() && peerTrusted(r) {
		ip = clientIP(r)
	}
	return throttleBucket(ip)
}

// throttleBucket folds an IPv6 address to its /64: one subscriber holds
// a whole /64 and can rotate through it freely, so keying on the full
// address would give an attacker a fresh budget per guess. IPv4 and
// unparsable values are returned as they are.
func throttleBucket(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil || a.Is4() || a.Is4In6() {
		return ip
	}
	p, err := a.WithZone("").Prefix(64)
	if err != nil {
		return ip
	}
	return p.String()
}

// Log writes one line per request. user is the identity Auth or a
// bearer token established, never the raw X-Auth-User header: Log runs
// on every route, including the ones nothing authenticates. ip is the
// client the forwarding headers claim and remote_addr the peer that
// actually connected; only the second cannot be forged.
//
// Warn lines for 4xx answers are limited per peer (see warnLimiter) except
// 401 and 403, which are the signal that someone is probing access and are
// always kept; past its allowance a peer's lines drop to Debug and one
// Warn line says so.
func Log(log *slog.Logger) func(http.Handler) http.Handler {
	return logWith(log, newWarnLimiter(time.Now, warnBurst, warnWindow))
}

func logWith(log *slog.Logger, lim *warnLimiter) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			who := &principal{}
			r = r.WithContext(context.WithValue(r.Context(), keyPrincipal, who))
			sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			finished := false
			// Deferred so a panic (answered with a 500 by Recover, which sits
			// outside this middleware) still leaves a request line.
			defer func() {
				status := sw.code
				if !finished {
					status = http.StatusInternalServerError
				}
				attrs := []any{"method", r.Method, "path", r.URL.Path,
					"status", status, "dur_ms", time.Since(start).Milliseconds(),
					"bytes", sw.bytes, "ip", clip(clientIP(r)), "remote_addr", clip(peerAddr(r)),
					"request_id", requestIDFrom(r.Context())}
				if who.user != "" {
					attrs = append(attrs, "user", clip(who.user))
				}
				if who.ignoredIdentity {
					attrs = append(attrs, "forwarded_identity_ignored", true)
				}
				if len(sw.excerpt) > 0 {
					attrs = append(attrs, "response", string(sw.excerpt))
				}
				level := requestLogLevel(r.URL.Path, status)
				if level == slog.LevelWarn && status != http.StatusUnauthorized && status != http.StatusForbidden {
					ok, firstDrop, suppressed := lim.admit(peerAddr(r))
					if suppressed > 0 {
						attrs = append(attrs, "suppressed", suppressed)
					}
					if !ok {
						level = slog.LevelDebug
					}
					if firstDrop {
						log.Warn("request warnings rate limited", "peer", clip(peerAddr(r)),
							"limit", lim.limit, "window", lim.window.String())
					}
				}
				log.Log(r.Context(), level, "req", attrs...)
			}()
			next.ServeHTTP(sw, r)
			finished = true
		})
	}
}

// Auth trusts Traefik forward-auth, which strips client-supplied
// headers and sets X-Auth-User after successful authentication. When
// NOTEROOT_TRUSTED_PROXIES is set (see TrustProxies) the header is
// believed only from a listed peer.
func Auth(mode config.AuthMode) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if mode == config.AuthNone {
				next.ServeHTTP(w, r)
				return
			}
			user := r.Header.Get("X-Auth-User")
			if user != "" && !peerTrusted(r) {
				// A direct client (or an unlisted hop) cannot sign
				// itself in; only the configured proxies can.
				if p, ok := r.Context().Value(keyPrincipal).(*principal); ok {
					p.ignoredIdentity = true
				}
				user = ""
			}
			if user == "" {
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthenticated"})
				return
			}
			setPrincipal(r.Context(), user)
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), keyUser, user)))
		})
	}
}

func Chain(h http.Handler, mw ...func(http.Handler) http.Handler) http.Handler {
	for i := len(mw) - 1; i >= 0; i-- {
		h = mw[i](h)
	}
	return h
}

// CSRF guards mutating routes against cross-site form and fetch attacks.
// Browsers cannot send these content types cross-origin without a CORS
// preflight, which the server never grants; top-level navigations and forms
// always carry an Origin or Referer that must match. Bare API clients send
// neither header and pass through.
func CSRF(publicOrigins []string) func(http.Handler) http.Handler {
	return csrfWithOpts(publicOrigins, false)
}

// CSRFAllowMultipart is like CSRF but permits multipart/form-data. File
// uploads (drag-and-drop) use multipart from same-origin fetch, which
// carries a matching Origin; the content-type block only guards against
// cross-origin HTML forms, which the Origin check already covers.
func CSRFAllowMultipart(publicOrigins []string) func(http.Handler) http.Handler {
	return csrfWithOpts(publicOrigins, true)
}

func csrfWithOpts(publicOrigins []string, allowMultipart bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ct := r.Header.Get("Content-Type"); ct != "" {
				media := ct
				if i := strings.IndexByte(ct, ';'); i >= 0 {
					media = ct[:i]
				}
				if media = strings.TrimSpace(media); media == "application/x-www-form-urlencoded" ||
					(!allowMultipart && media == "multipart/form-data") {
					writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden content type"})
					return
				}
			}
			// Origin is the browser's own word; Referer (a full URL) is only
			// looked at when Origin is absent.
			value := r.Header.Get("Origin")
			if value == "" {
				value = r.Header.Get("Referer")
			}
			if value != "" && !originAllowed(value, publicOrigins, requestHosts(r)...) {
				slog.Warn("cross-origin request refused",
					"origin", loggedOrigin(value), "public_origins", strings.Join(publicOrigins, ","), "host", clip(r.Host),
					"forwarded_host", clip(r.Header.Get("X-Forwarded-Host")), "request_id", requestIDFrom(r.Context()))
				writeJSON(w, http.StatusForbidden, map[string]string{
					"error": "cross-origin forbidden",
					"hint": "the browser sent origin " + loggedOrigin(value) + "; add exactly that (scheme, host and port, " +
						"for example https://notes.example.com:30000) to the comma separated list NOTEROOT_PUBLIC_ORIGIN; " +
						"the port is part of the origin; see docs/traefik-auth.md",
				})
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// loggedOrigin is what a refusal logs of an Origin or Referer: the origin
// only (a Referer path or query may name a note), or a clipped raw value when
// it is not a URL at all.
func loggedOrigin(value string) string {
	if o, ok := originOf(value); ok {
		return clip(o)
	}
	return clip(value)
}

// requestHosts are the host names this request may legitimately be addressed
// as: the Host header and, from a trusted proxy, the forwarded one. Used only
// when no public origin is set. Unlike the Host guard, honouring a spoofed
// X-Forwarded-Host here is harmless: a page can only match an Origin that is
// its own, and under DNS rebinding its Host already equals that Origin; a
// cross-site page cannot add the header without a preflight the server refuses.
func requestHosts(r *http.Request) []string {
	hosts := []string{r.Host}
	if fh := r.Header.Get("X-Forwarded-Host"); fh != "" && peerTrusted(r) {
		first, _, _ := strings.Cut(fh, ",")
		hosts = append(hosts, strings.TrimSpace(first))
	}
	return hosts
}

// originOf reduces an Origin or Referer value to scheme://host[:port], lower
// case, without the default port. ok is false for anything that is not an
// absolute http(s) URL.
func originOf(value string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if port == "" || (u.Scheme == "http" && port == "80") || (u.Scheme == "https" && port == "443") {
		return u.Scheme + "://" + hostWithBrackets(host), true
	}
	return u.Scheme + "://" + hostWithBrackets(host) + ":" + port, true
}

func hostWithBrackets(h string) string {
	if strings.Contains(h, ":") {
		return "[" + h + "]"
	}
	return h
}

// originAllowed reports whether an Origin or Referer value is this site. With
// public origins configured it must equal one of them (compared as scheme,
// host and port, so a trailing slash, a Referer path, letter case or a default
// port do not matter); otherwise its host must be the request's own.
func originAllowed(value string, publicOrigins []string, hosts ...string) bool {
	got, ok := originOf(value)
	if !ok {
		return false
	}
	if len(publicOrigins) > 0 {
		for _, p := range publicOrigins {
			if want, ok := originOf(p); ok && got == want {
				return true
			}
		}
		return false
	}
	u, _ := url.Parse(strings.TrimSpace(value))
	for _, h := range hosts {
		if h != "" && strings.EqualFold(u.Host, h) {
			return true
		}
	}
	return false
}

// SharedArrayBuffer enables SharedArrayBuffer for vim.wasm (Web Worker +
// Atomics blocking wait). Browsers require Cross-Origin-Opener-Policy and
// Cross-Origin-Embedder-Policy headers to expose SharedArrayBuffer.
func SharedArrayBuffer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Embedder-Policy", "credentialless")
		next.ServeHTTP(w, r)
	})
}
