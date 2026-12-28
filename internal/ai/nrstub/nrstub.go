// Package nrstub is a contract stub of the noteroot routes the sidecar uses
// (design 8.1): GET tree with the explicit encrypted flag, and GET raw with an
// ETag, with the answers noteroot gives for a content lock (423), an encryption
// lock (423 encryption_locked), an expired token (401), an AI token on an
// encrypted notebook (403 ai_encrypted_refused) and an outage (5xx). It lets the
// sidecar's tests run without a real noteroot.
package nrstub

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
)

// Flag modes for SetEncrypted.
const (
	FlagFalse  = "false"  // explicit false
	FlagTrue   = "true"   // explicit true: an encrypted notebook that is unlocked
	FlagAbsent = "absent" // an older noteroot: no flag at all
	FlagString = "string" // an unexpected type
)

type file struct {
	body  string
	mtime int64
}

// Stub is one notebook served over httptest.
type Stub struct {
	mu       sync.Mutex
	srv      *httptest.Server
	slug     string
	token    string
	files    map[string]file
	clock    int64
	enc      string
	nbLocked bool
	locks    map[string]bool
	expired  bool
	down     bool
	calls    map[string]int
	rawPaths []string
	queries  []string
	failPuts int
	failCode int
}

// New starts a stub for one notebook and one bearer token.
func New(t testing.TB, slug, token string) *Stub {
	t.Helper()
	s := &Stub{slug: slug, token: token, files: map[string]file{}, enc: FlagFalse, locks: map[string]bool{}, calls: map[string]int{}, clock: 1_700_000_000}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/n/{slug}/tree", s.tree)
	mux.HandleFunc("GET /api/v1/n/{slug}/raw", s.raw)
	mux.HandleFunc("GET /api/v1/n/{slug}/search", s.search)
	mux.HandleFunc("PUT /api/v1/n/{slug}/note", s.put)
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the base URL to give nrclient.
func (s *Stub) URL() string { return s.srv.URL }

// ETag is the validator noteroot sends: sha256 of the stored bytes.
func ETag(body string) string {
	sum := sha256.Sum256([]byte(body))
	return hex.EncodeToString(sum[:])
}

// Put creates or rewrites a note and moves its mtime forward.
func (s *Stub) Put(path, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clock += 10
	s.files[path] = file{body: body, mtime: s.clock}
}

// Remove deletes a note.
func (s *Stub) Remove(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.files, path)
}

// SetEncrypted selects the flag mode (FlagFalse, FlagTrue, FlagAbsent, FlagString).
func (s *Stub) SetEncrypted(mode string) { s.set(func() { s.enc = mode }) }

// LockNotebook makes every route answer 423 encryption_locked.
func (s *Stub) LockNotebook(on bool) { s.set(func() { s.nbLocked = on }) }

// LockPath content-locks a note, or a folder and everything below it.
func (s *Stub) LockPath(p string) { s.set(func() { s.locks[p] = true }) }

// UnlockPath removes a content lock.
func (s *Stub) UnlockPath(p string) { s.set(func() { delete(s.locks, p) }) }

// ExpireToken makes every route answer 401 token expired.
func (s *Stub) ExpireToken() { s.set(func() { s.expired = true }) }

// SetDown makes every route answer 503.
func (s *Stub) SetDown(on bool) { s.set(func() { s.down = on }) }

// FailNextPuts answers status to the next n PUTs (retries count).
func (s *Stub) FailNextPuts(n, status int) {
	s.set(func() { s.failPuts, s.failCode = n, status })
}

func (s *Stub) set(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
}

// Calls is the number of requests seen for a route ("tree" or "raw").
func (s *Stub) Calls(route string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.calls[route]
}

// RawPaths lists, in order, the paths asked of GET raw.
func (s *Stub) RawPaths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.rawPaths...)
}

func write(w http.ResponseWriter, code int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(body)
}

// gate answers the failures that apply to every route. It reports whether the
// request was already answered.
func (s *Stub) gate(w http.ResponseWriter, r *http.Request, route string) bool {
	s.calls[route]++
	switch {
	case r.PathValue("slug") != s.slug:
		write(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
	case r.Header.Get("Authorization") != "Bearer "+s.token:
		write(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
	case s.expired:
		write(w, http.StatusUnauthorized, map[string]string{"error": "token expired"})
	case s.down:
		write(w, http.StatusServiceUnavailable, map[string]string{"error": "down"})
	case s.nbLocked:
		write(w, http.StatusLocked, map[string]string{"error": "notebook is locked", "code": "encryption_locked"})
	default:
		return false
	}
	return true
}

func (s *Stub) covered(path string) (lock string, ok bool) {
	for l := range s.locks {
		if path == l || strings.HasPrefix(path, l+"/") {
			return l, true
		}
	}
	return "", false
}

type node struct {
	Name      string  `json:"name"`
	Path      string  `json:"path"`
	IsDir     bool    `json:"isDir"`
	Size      int64   `json:"size,omitempty"`
	ModTime   int64   `json:"modTime,omitempty"`
	Locked    bool    `json:"locked,omitempty"`
	Encrypted any     `json:"encrypted,omitempty"`
	Children  []*node `json:"children,omitempty"`
}

func (s *Stub) tree(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate(w, r, "tree") {
		return
	}
	root := &node{Name: s.slug, IsDir: true}
	switch s.enc {
	case FlagFalse:
		root.Encrypted = false
		w.Header().Set("X-Noteroot-Encrypted", "false")
	case FlagTrue:
		root.Encrypted = true
		w.Header().Set("X-Noteroot-Encrypted", "true")
		write(w, http.StatusOK, root) // the AI token sees the flag and nothing else
		return
	case FlagString:
		root.Encrypted = "no"
	}
	dirs := map[string]*node{"": root}
	var mk func(dir string) *node
	mk = func(dir string) *node {
		if n, ok := dirs[dir]; ok {
			return n
		}
		parent := mk(dir[:max(strings.LastIndex(dir, "/"), 0)])
		n := &node{Name: dir[strings.LastIndex(dir, "/")+1:], Path: dir, IsDir: true}
		parent.Children = append(parent.Children, n)
		dirs[dir] = n
		return n
	}
	paths := make([]string, 0, len(s.files))
	for p := range s.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		if l, ok := s.covered(p); ok {
			if l != p { // a folder lock: the folder is listed, its children are not
				mk(l).Locked = true
				continue
			}
		}
		dir := ""
		if i := strings.LastIndex(p, "/"); i >= 0 {
			dir = p[:i]
		}
		f := s.files[p]
		mk(dir).Children = append(mk(dir).Children, &node{Name: p[strings.LastIndex(p, "/")+1:], Path: p, Size: int64(len(f.body)), ModTime: f.mtime, Locked: s.locks[p]})
	}
	write(w, http.StatusOK, root)
}

// put is the create-only write the sidecar uses: it needs If-None-Match: *,
// is scoped to the ai folder like the token, answers 412 with the current sha
// when the file exists and 201 when it stores it.
func (s *Stub) put(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate(w, r, "put") {
		return
	}
	if s.failPuts > 0 {
		s.failPuts--
		write(w, s.failCode, map[string]string{"error": "injected"})
		return
	}
	if r.Header.Get("If-None-Match") != "*" {
		write(w, http.StatusBadRequest, map[string]string{"error": "If-None-Match: * required"})
		return
	}
	p := r.URL.Query().Get("path")
	if !strings.HasPrefix(p, "ai/") {
		write(w, http.StatusForbidden, map[string]string{"error": "forbidden", "code": "forbidden"})
		return
	}
	if f, ok := s.files[p]; ok {
		write(w, http.StatusPreconditionFailed, map[string]string{"error": "already exists", "currentSha": ETag(f.body)})
		return
	}
	b, _ := io.ReadAll(io.LimitReader(r.Body, 2<<20))
	s.clock += 10
	s.files[p] = file{body: string(b), mtime: s.clock}
	write(w, http.StatusCreated, map[string]any{"ok": true})
}

func (s *Stub) raw(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate(w, r, "raw") {
		return
	}
	p := r.URL.Query().Get("path")
	s.rawPaths = append(s.rawPaths, p)
	if s.enc == FlagTrue {
		write(w, http.StatusForbidden, map[string]string{"error": "forbidden", "code": "ai_encrypted_refused"})
		return
	}
	if _, ok := s.covered(p); ok {
		write(w, http.StatusLocked, map[string]string{"error": "locked", "path": p})
		return
	}
	f, ok := s.files[p]
	if !ok {
		write(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	tag := ETag(f.body)
	w.Header().Set("ETag", `"`+tag+`"`)
	// Like the real handler (internal/httpapi/notes.go raw): the ETag header is
	// always sent with a 200, and If-None-Match is ignored.
	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	_, _ = w.Write([]byte(f.body))
}
