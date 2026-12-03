package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Limits on a client error report. Everything in one is the browser's
// word, so every field is bounded before it reaches the log, and so is
// the number of reports.
const (
	maxClientErrorBody    = 8 << 10
	maxClientErrorMessage = 2048
	maxClientErrorPage    = 256
	clientErrorBurst      = 30
	clientErrorWindow     = time.Minute
)

// windowLimiter admits limit events per window, for the whole server:
// its job is to bound how much client-written text reaches the log,
// not to be fair between clients.
type windowLimiter struct {
	mu    sync.Mutex
	now   func() time.Time
	start time.Time
	n     int
}

// allow reports whether one more event fits in the current window, and
// whether this is the first one turned away in it.
func (l *windowLimiter) allow(limit int, window time.Duration) (ok, firstDrop bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if now := l.now(); now.Sub(l.start) >= window {
		l.start, l.n = now, 0
	}
	l.n++
	return l.n <= limit, l.n == limit+1
}

// clipText cuts s to at most max bytes, on a rune boundary.
func clipText(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max] + "..."
}

// clientError records an uncaught error a browser reported, so a page
// that "just stopped working" leaves a trace on the server: the report
// is logged at Warn, which also puts it in the recent-errors ring the
// diagnostics bundle reads.
func (s *Server) clientError(w http.ResponseWriter, r *http.Request) {
	ok, firstDrop := s.clientErrs.allow(clientErrorBurst, clientErrorWindow)
	if !ok {
		if firstDrop {
			s.log.Warn("client error reports dropped: rate limit reached",
				"limit", clientErrorBurst, "window", clientErrorWindow.String())
		}
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many reports"})
		return
	}

	var body struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
		Page    string `json:"page"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxClientErrorBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "report too large"})
			return
		}
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
		return
	}
	if _, err := dec.Token(); err != io.EOF {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
		return
	}
	if body.Kind != "error" && body.Kind != "unhandledrejection" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown kind"})
		return
	}
	body.Message = strings.TrimSpace(body.Message)
	if body.Message == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "message required"})
		return
	}

	attrs := []any{"kind", body.Kind, "message", clipText(body.Message, maxClientErrorMessage),
		"page", clipText(body.Page, maxClientErrorPage), "user_agent", clip(r.UserAgent()),
		"request_id", requestIDFrom(r.Context())}
	if user, _ := r.Context().Value(keyUser).(string); user != "" {
		attrs = append(attrs, "user", clip(user))
	}
	s.log.Warn("client error", attrs...)
	w.WriteHeader(http.StatusNoContent)
}
