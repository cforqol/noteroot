// Package server is the sidecar's HTTP surface (design 5.1, 8.4, 8.5).
//
// Every route except /hook requires the shared secret that only noteroot's
// proxy adds (X-Noteroot-AI-Secret), compared in constant time: without it any
// web page could fire a cross-origin POST at a loopback port. /hook is called
// by noteroot's outbound webhook and is authenticated by the HMAC over the raw
// body instead. A webhook is only a hint to re-read one path; the reconcile
// sweep stays the correctness path, so the signature's lack of a timestamp
// (it does not cover ts) is not compensated with a skew check that would add
// nothing.
package server

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"noteroot/internal/ai/chat"
	"noteroot/internal/ai/config"
	"noteroot/internal/ai/indexer"
)

// Header names shared with noteroot's proxy (internal/httpapi/ai_proxy.go).
const (
	SecretHeader   = "X-Noteroot-AI-Secret"
	NotebookHeader = "X-Noteroot-Notebook"
	hookSigHeader  = "X-Noteroot-Signature"
	hookSlugHeader = "X-Noteroot-Slug"
)

const (
	defaultHookBody = 64 << 10
	defaultDedupe   = 4096
)

var (
	slugRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	deliveryRe = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
	streamRe   = regexp.MustCompile(`^/chat/([A-Za-z0-9_-]{1,64})/stream$`)
	saveRe     = regexp.MustCompile(`^/chat/([A-Za-z0-9_-]{1,64})/save$`)
)

const (
	maxChatBody   = 16 << 10
	defaultRuns   = 50
	streamTimeout = 6 * time.Minute
)

// Index is what the server needs from one notebook's indexer.
type Index interface {
	Hint(indexer.Hint)
	Trigger()
	Status() indexer.Status
}

// Notebook is one allowlisted notebook. An empty HookSecret leaves its webhook
// inert: no delivery is accepted.
type Notebook struct {
	Index      Index
	HookSecret string
	Chat       *chat.Chat // nil: the chat routes answer 503
}

// Options configure a Server.
type Options struct {
	ProxySecret    string
	Notebooks      map[string]Notebook
	MaxHookBody    int64
	DedupeSize     int
	RemoteEmbedder bool
	Provider       bool // an [ai.provider] is configured (generation exists)
	Log            *slog.Logger
}

// Server is the HTTP handler set.
type Server struct {
	secretSum [32]byte
	nbs       map[string]Notebook
	maxBody   int64
	remote    bool
	provider  bool
	log       *slog.Logger

	mu    sync.Mutex
	seen  map[string]struct{}
	order []string
	cap   int
}

// New builds a Server.
func New(o Options) *Server {
	s := &Server{
		secretSum: sha256.Sum256([]byte(o.ProxySecret)), nbs: o.Notebooks, maxBody: o.MaxHookBody,
		remote: o.RemoteEmbedder, provider: o.Provider, log: o.Log, seen: map[string]struct{}{}, cap: o.DedupeSize,
	}
	if s.maxBody <= 0 {
		s.maxBody = defaultHookBody
	}
	if s.cap <= 0 {
		s.cap = defaultDedupe
	}
	if s.log == nil {
		s.log = slog.New(slog.DiscardHandler)
	}
	return s
}

// Handler returns the routes.
func (s *Server) Handler() http.Handler { return http.HandlerFunc(s.serve) }

// HTTPServer returns an http.Server with the timeouts and header cap set.
func (s *Server) HTTPServer() *http.Server {
	return &http.Server{
		Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, ReadTimeout: 30 * time.Second,
		WriteTimeout: 60 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]string{"error": msg})
}

// secretOK compares digests, so neither the value nor its length is leaked by timing.
func (s *Server) secretOK(got string) bool {
	sum := sha256.Sum256([]byte(got))
	return subtle.ConstantTimeCompare(sum[:], s.secretSum[:]) == 1
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/hook" {
		s.hook(w, r)
		return
	}
	if !s.secretOK(r.Header.Get(SecretHeader)) {
		s.log.Warn("request rejected: missing or wrong shared secret", "method", r.Method)
		fail(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	var handle func(http.ResponseWriter, *http.Request, string, Notebook)
	route := func(m string, h func(http.ResponseWriter, *http.Request, string, Notebook)) bool {
		if r.Method != m {
			fail(w, http.StatusMethodNotAllowed, "method not allowed")
			return false
		}
		handle = h
		return true
	}
	p := r.URL.Path
	switch {
	case p == "/health":
		if r.Method != http.MethodGet {
			fail(w, http.StatusNotFound, "not found")
			return
		}
		handle = s.health
	case p == "/index/reconcile":
		if !route(http.MethodPost, s.reconcile) {
			return
		}
	case p == "/chat":
		if !route(http.MethodPost, s.chatStart) {
			return
		}
	case p == "/runs":
		if !route(http.MethodGet, s.runs) {
			return
		}
	case p == "/usage":
		if !route(http.MethodGet, s.usage) {
			return
		}
	case streamRe.MatchString(p):
		id := streamRe.FindStringSubmatch(p)[1]
		if !route(http.MethodGet, func(w http.ResponseWriter, r *http.Request, _ string, nb Notebook) {
			s.chatStream(w, r, nb, id)
		}) {
			return
		}
	case saveRe.MatchString(p):
		id := saveRe.FindStringSubmatch(p)[1]
		if !route(http.MethodPost, func(w http.ResponseWriter, r *http.Request, slug string, nb Notebook) {
			s.chatSave(w, r, slug, nb, id)
		}) {
			return
		}
	default:
		fail(w, http.StatusNotFound, "not found")
		return
	}
	slug := r.Header.Get(NotebookHeader)
	if !slugRe.MatchString(slug) {
		fail(w, http.StatusBadRequest, "missing or invalid notebook")
		return
	}
	nb, ok := s.nbs[slug]
	if !ok {
		fail(w, http.StatusNotFound, "notebook is not enabled for the assistant")
		return
	}
	handle(w, r, slug, nb)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request, slug string, nb Notebook) {
	st := nb.Index.Status()
	emb := "ok"
	if st.State == indexer.StatePaused && st.Reason == indexer.ReasonEmbedderDown {
		emb = "down"
	}
	var last string
	if !st.LastReconcile.IsZero() {
		last = st.LastReconcile.UTC().Format(time.RFC3339)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"notebook": slug,
		"locked":   st.State == indexer.StateLocked,
		"provider": s.provider,
		"embedder": map[string]any{"state": emb, "model": st.Model, "remote": s.remote},
		"index": map[string]any{
			"state": st.State, "reason": st.Reason, "files": st.Files, "chunks": st.Chunks,
			"failed": st.Failed, "last_reconcile": last,
		},
	})
}

func (s *Server) reconcile(w http.ResponseWriter, _ *http.Request, slug string, nb Notebook) {
	nb.Index.Trigger()
	s.log.Info("reconcile requested", "notebook", slug)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

type hookPayload struct {
	Event    string         `json:"event"`
	Slug     string         `json:"slug"`
	Path     string         `json:"path"`
	Actor    string         `json:"actor"`
	Delivery string         `json:"delivery"`
	Data     map[string]any `json:"data"`
}

func (s *Server) hook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	slug := r.Header.Get(hookSlugHeader)
	nb, ok := s.nbs[slug]
	if !ok || nb.HookSecret == "" {
		// Same answer as a bad signature, so an unauthenticated caller cannot
		// enumerate the allowlisted slugs.
		fail(w, http.StatusUnauthorized, "bad signature")
		return
	}
	if r.ContentLength > s.maxBody {
		fail(w, http.StatusRequestEntityTooLarge, "body too large")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			fail(w, http.StatusRequestEntityTooLarge, "body too large")
		} else {
			fail(w, http.StatusBadRequest, "unreadable body")
		}
		return
	}
	if !verify(nb.HookSecret, body, r.Header.Get(hookSigHeader)) {
		s.log.Warn("webhook signature rejected", "notebook", slug)
		fail(w, http.StatusUnauthorized, "bad signature")
		return
	}
	var p hookPayload
	if json.Unmarshal(body, &p) != nil || p.Slug != slug || !deliveryRe.MatchString(p.Delivery) {
		s.log.Warn("webhook payload rejected", "notebook", slug)
		fail(w, http.StatusBadRequest, "bad payload")
		return
	}
	if !s.firstSight(slug + "/" + p.Delivery) {
		s.log.Debug("webhook duplicate dropped", "notebook", slug, "delivery", p.Delivery)
		writeJSON(w, http.StatusOK, map[string]string{"status": "duplicate"})
		return
	}
	h := indexer.Hint{Event: p.Event, Path: p.Path, Actor: p.Actor}
	h.SHA, _ = p.Data["sha"].(string)
	h.From, _ = p.Data["from"].(string)
	nb.Index.Hint(h)
	s.log.Info("webhook accepted", "notebook", slug, "event", p.Event, "delivery", p.Delivery)
	writeJSON(w, http.StatusAccepted, map[string]string{"status": "accepted"})
}

// verify checks "sha256=<hex>" over the raw body in constant time.
func verify(secret string, body []byte, header string) bool {
	hexSum, ok := strings.CutPrefix(header, "sha256=")
	if !ok || len(hexSum) != 64 {
		return false
	}
	got, err := hex.DecodeString(hexSum)
	if err != nil {
		return false
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write(body)
	return hmac.Equal(got, m.Sum(nil))
}

// firstSight records a delivery id and reports whether it was new. Only
// verified deliveries are recorded, so a forged request cannot burn an id. The
// table is a bounded FIFO.
func (s *Server) firstSight(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, dup := s.seen[id]; dup {
		return false
	}
	s.seen[id] = struct{}{}
	s.order = append(s.order, id)
	for len(s.order) > s.cap {
		delete(s.seen, s.order[0])
		s.order = s.order[1:]
	}
	return true
}

func (s *Server) dedupeLen() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

// Listen opens the sidecar's listener: loopback TCP, or a unix socket (mode
// 0600, in a directory that only the owner can enter). Anything routable is
// refused.
func Listen(bind string) (net.Listener, error) {
	if err := config.CheckBind(bind); err != nil {
		return nil, err
	}
	sock, isUnix := strings.CutPrefix(bind, "unix:")
	if !isUnix {
		return net.Listen("tcp", bind)
	}
	dir := filepath.Dir(sock)
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() || fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("server: socket directory %q must exist with mode 0700", filepath.Base(dir))
	}
	if st, err := os.Lstat(sock); err == nil && st.Mode()&os.ModeSocket != 0 {
		_ = os.Remove(sock) // a stale socket of an earlier run
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		_ = ln.Close()
		return nil, err
	}
	return ln, nil
}
