package httpapi

import (
	"bytes"
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"sync"
	"syscall"
	"time"

	"noteroot/internal/config"
)

// The browser reaches the AI assistant sidecar only through this proxy
// (design 5.1, 8.5; ADR 0016). It is registered only when NOTEROOT_AI_URL is
// set. The route list is fixed in server.go; the upstream path is built here
// from a fixed template, never from the request path, so /hook (the
// sidecar's webhook receiver) cannot be reached from a browser.

const (
	// aiSecretHeader carries the shared secret to the sidecar, which compares
	// it in constant time. aiNotebookHeader names the notebook the request is for.
	aiSecretHeader   = "X-Noteroot-AI-Secret"
	aiNotebookHeader = "X-Noteroot-Notebook"

	aiChatPerMinute   = 10
	aiMaxBodyBytes    = 64 << 10
	aiRequestTimeout  = 30 * time.Second
	aiStreamTimeout   = 5 * time.Minute
	aiRateKeysMax     = 1024
	aiUpstreamIdleMax = 4
	aiReconcilePerMin = 6
	aiStreamsPerKey   = 3
	aiStreamsTotal    = 16
)

type aiRoute int

const (
	aiHealth aiRoute = iota
	aiRuns
	aiUsage
	aiChat
	aiStream
	aiSave
	aiReconcile
)

var aiRunIDRe = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// aiLimits are the caps on the hop: a per-session rate limit on POST /chat,
// the request body size and the time one request, or one stream, may take.
type aiLimits struct {
	chat           *rateWindow
	reconcile      *rateWindow
	streams        *streamGate
	maxBody        int64
	requestTimeout time.Duration
	streamTimeout  time.Duration
}

// rateWindow admits limit events per key in any window-long span.
type rateWindow struct {
	mu     sync.Mutex
	now    func() time.Time
	limit  int
	window time.Duration
	hits   map[string][]time.Time
}

// allow records an event for key, or reports how long until one is free.
func (l *rateWindow) allow(key string) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	kept := l.hits[key][:0]
	for _, t := range l.hits[key] {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.limit {
		l.hits[key] = kept
		return false, l.window - now.Sub(kept[0])
	}
	if len(l.hits) >= aiRateKeysMax {
		for k, ts := range l.hits {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= l.window {
				delete(l.hits, k)
			}
		}
	}
	l.hits[key] = append(kept, now)
	return true, 0
}

// streamGate caps the open event streams, per identity and in all: each one
// holds an upstream connection for up to five minutes.
type streamGate struct {
	mu        sync.Mutex
	perKey    map[string]int
	total     int
	maxPerKey int
	maxTotal  int
}

func (g *streamGate) acquire(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.total >= g.maxTotal || g.perKey[key] >= g.maxPerKey {
		return false
	}
	g.total++
	g.perKey[key]++
	return true
}

func (g *streamGate) release(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.total--
	if g.perKey[key]--; g.perKey[key] <= 0 {
		delete(g.perKey, key)
	}
}

// loopbackOnly is a net.Dialer Control: whatever a host name resolved to, the
// connection goes only to a loopback address.
func loopbackOnly(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return errors.New("the AI sidecar address is not loopback")
	}
	return nil
}

type aiProxy struct {
	rp     *httputil.ReverseProxy
	secret string
}

type aiCall struct{ slug, requestID string }

const keyAICall ctxKey = "ai_call"

var errAIBadResponse = errors.New("unexpected response from the AI sidecar")

// initAI builds the proxy from the configuration; false leaves the feature
// off (the config was already validated by config.Load).
func (s *Server) initAI() bool {
	up, err := config.ParseAIURL(s.cfg.AIURL)
	if err != nil {
		s.log.Error("AI proxy disabled", "err", err)
		return false
	}
	base, err := url.Parse(up.BaseURL)
	if err != nil {
		s.log.Error("AI proxy disabled", "err", "the upstream address is not a valid URL")
		return false
	}
	tr := &http.Transport{
		Proxy:               nil, // the sidecar is local; never via an environment proxy
		MaxIdleConnsPerHost: aiUpstreamIdleMax,
		MaxConnsPerHost:     aiStreamsTotal + 8,
		IdleConnTimeout:     30 * time.Second,
	}
	if up.Socket != "" {
		sock := up.Socket
		tr.DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "unix", sock)
		}
	} else {
		tr.DialContext = (&net.Dialer{Timeout: 5 * time.Second, Control: loopbackOnly}).DialContext
	}
	p := &aiProxy{secret: s.cfg.AISecret}
	p.rp = &httputil.ReverseProxy{
		Transport:     tr,
		FlushInterval: -1, // SSE reaches the browser as it is produced
		Rewrite: func(pr *httputil.ProxyRequest) {
			call, _ := pr.In.Context().Value(keyAICall).(aiCall)
			pr.SetURL(base)
			// A fresh header set, not a filtered copy: Cookie, Authorization,
			// forward-auth identity, hop and forwarding headers and any
			// client-supplied secret never reach the sidecar.
			h := http.Header{}
			for _, k := range []string{"Content-Type", "Accept", "Last-Event-Id"} {
				if v := pr.In.Header.Get(k); v != "" {
					h.Set(k, v)
				}
			}
			h.Set(aiSecretHeader, p.secret)
			h.Set(aiNotebookHeader, call.slug)
			h.Set("X-Request-Id", call.requestID)
			pr.Out.Header = h
		},
		ModifyResponse: forceAIResponse,
		ErrorHandler:   s.aiError,
	}
	s.ai = p
	s.aiLimits = aiLimits{
		chat:           &rateWindow{now: time.Now, limit: aiChatPerMinute, window: time.Minute, hits: map[string][]time.Time{}},
		reconcile:      &rateWindow{now: time.Now, limit: aiReconcilePerMin, window: time.Minute, hits: map[string][]time.Time{}},
		streams:        &streamGate{perKey: map[string]int{}, maxPerKey: aiStreamsPerKey, maxTotal: aiStreamsTotal},
		maxBody:        aiMaxBodyBytes,
		requestTimeout: aiRequestTimeout,
		streamTimeout:  aiStreamTimeout,
	}
	return true
}

// forceAIResponse lets only the two content types the panel understands
// through, forces the header to its canonical value, and drops every other
// upstream header (Set-Cookie, CSP, CORS, Location...).
func forceAIResponse(resp *http.Response) error {
	mt, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return errAIBadResponse
	}
	h := http.Header{}
	switch mt {
	case "application/json":
		h.Set("Content-Type", "application/json; charset=utf-8")
	case "text/event-stream":
		h.Set("Content-Type", "text/event-stream")
		h.Set("X-Accel-Buffering", "no")
	default:
		return errAIBadResponse
	}
	h.Set("X-Content-Type-Options", "nosniff")
	// Answers quote notes: never cached, never kept by the offline cache.
	h.Set("Cache-Control", "no-store")
	h.Set(offlineCacheHeader, offlineCacheDeny)
	if v := resp.Header.Get("Retry-After"); v != "" {
		h.Set("Retry-After", v)
	}
	resp.Header = h
	resp.Trailer = nil // upstream trailers would follow the body past the header set above
	return nil
}

func (s *Server) aiError(w http.ResponseWriter, r *http.Request, err error) {
	call, _ := r.Context().Value(keyAICall).(aiCall)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large", "code": "ai_body_too_large"})
	case errors.Is(err, context.DeadlineExceeded):
		s.log.Warn("AI sidecar timed out", "notebook", call.slug, "request_id", call.requestID)
		writeJSON(w, http.StatusGatewayTimeout, map[string]string{"error": "the AI assistant took too long to answer", "code": "ai_timeout"})
	case errors.Is(err, context.Canceled):
		// The browser went away; nothing to answer.
	case errors.Is(err, errAIBadResponse):
		s.log.Warn("AI sidecar sent an unexpected response", "notebook", call.slug, "request_id", call.requestID)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the AI assistant sent an unexpected response", "code": "ai_bad_response"})
	default:
		s.log.Warn("AI sidecar unreachable", "notebook", call.slug, "request_id", call.requestID, "err", err)
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "the AI assistant is not reachable", "code": "ai_unavailable"})
	}
}

// aiGuard is the notebook breaker's check without its bookkeeping: a broken
// notebook is refused like on every /n/{slug} route, but a failing sidecar
// never counts against the notebook.
func (s *Server) aiGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if slug := r.PathValue("slug"); slug != "" && !breakerGuard(s.breakers, slug, w) {
			return
		}
		next.ServeHTTP(w, r)
	})
}

// aiKey names who a request belongs to, for the rate limits: the
// authenticated identity only. A session cookie is never used; in forward and
// none modes nothing validates it, so a client could rotate it for fresh budgets.
func aiKey(r *http.Request) string {
	if u, _ := r.Context().Value(keyUser).(string); u != "" {
		return "u:" + u
	}
	return "anonymous"
}

// aiHandler serves one fixed route of the sidecar.
func (s *Server) aiHandler(route aiRoute) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		slug := r.PathValue("slug")
		nb, ok := s.reg.Get(slug)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
			return
		}
		// v1 does not support encrypted notebooks and fails closed (ADR 0016).
		if nb.Manifest.Encrypted() {
			if !s.reg.Unlocked(slug) {
				writeEncryptionLocked(w)
				return
			}
			writeJSON(w, http.StatusForbidden, map[string]string{
				"error": "the AI assistant does not support encrypted notebooks", "code": "ai_encrypted_unsupported"})
			return
		}
		if !s.lockGuardCanon(w, r, slug, "") {
			return
		}
		upPath := "/health"
		query := url.Values{}
		stream := false
		switch route {
		case aiRuns:
			upPath = "/runs"
			if l := r.URL.Query().Get("limit"); len(l) > 0 && len(l) <= 4 && isDigits(l) {
				query.Set("limit", l)
			}
		case aiUsage:
			upPath = "/usage"
		case aiChat:
			upPath = "/chat"
		case aiReconcile:
			upPath = "/index/reconcile"
		case aiStream, aiSave:
			run := r.PathValue("run")
			if !aiRunIDRe.MatchString(run) {
				writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such run"})
				return
			}
			upPath = "/chat/" + run + "/save"
			if route == aiStream {
				upPath, stream = "/chat/"+run+"/stream", true
			}
		}
		if lim := s.aiLimitFor(route); lim != nil {
			if ok, wait := lim.allow(aiKey(r)); !ok {
				secs := int(wait/time.Second) + 1
				w.Header().Set("Retry-After", strconv.Itoa(secs))
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many questions, wait a moment", "code": "ai_rate_limited"})
				return
			}
		}
		if stream {
			key := aiKey(r)
			if !s.aiLimits.streams.acquire(key) {
				writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many open answers, wait a moment", "code": "ai_rate_limited"})
				return
			}
			defer s.aiLimits.streams.release(key)
		}
		// The body is small and read whole, so an oversized one is refused
		// before the sidecar is contacted.
		var body []byte
		if r.Method == http.MethodPost {
			var err error
			if r.ContentLength > s.aiLimits.maxBody {
				err = &http.MaxBytesError{Limit: s.aiLimits.maxBody}
			} else {
				body, err = io.ReadAll(http.MaxBytesReader(w, r.Body, s.aiLimits.maxBody))
			}
			if err != nil {
				writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request too large", "code": "ai_body_too_large"})
				return
			}
		}
		limit := s.aiLimits.requestTimeout
		if stream {
			limit = s.aiLimits.streamTimeout
		}
		// The server's own write timeout would cut a stream off; this cap replaces it.
		_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(limit + 5*time.Second))
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		defer cancel()
		call := aiCall{slug: slug, requestID: requestIDFrom(r.Context())}
		out := r.Clone(context.WithValue(ctx, keyAICall, call))
		out.URL = &url.URL{Path: upPath, RawQuery: query.Encode()}
		out.RequestURI = ""
		out.Body, out.ContentLength = http.NoBody, 0
		if body != nil {
			out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
		}
		s.ai.rp.ServeHTTP(w, out)
	}
}

// aiLimitFor is the rate window that guards a route, nil for none.
func (s *Server) aiLimitFor(route aiRoute) *rateWindow {
	switch route {
	case aiChat:
		return s.aiLimits.chat
	case aiReconcile:
		return s.aiLimits.reconcile
	}
	return nil
}

func isDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}
