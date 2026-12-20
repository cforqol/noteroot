package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// Encryption at rest (#93). Everything here is about the on-disk bytes of
// notes and attachments; it is independent of the content lock in
// contentlock.go, which is only a UI gate. Passwords arrive in a request
// body, are used once to derive a key and are never stored or logged.

const (
	jobRunning = "running"
	jobDone    = "done"
	jobFailed  = "failed"
	// jobCanceled is a run the owner stopped (#278): the pending marker stays,
	// so resume finishes it, and writes are allowed meanwhile.
	jobCanceled = "canceled"

	dirEncrypt = "encrypt"
	dirDecrypt = "decrypt"

	maxUnlockFailures = 5
	unlockWindow      = time.Minute
)

// encJob is the observable state of one conversion run.
type encJob struct {
	State     string `json:"state"`
	Direction string `json:"direction"`
	Done      int    `json:"done"`
	Total     int    `json:"total"`
	// Paused is true while the run waits for the object store to return.
	Paused bool   `json:"paused,omitempty"`
	Error  string `json:"error,omitempty"`
}

// encManager tracks conversion jobs and failed unlock attempts per
// notebook. It is in-memory: a restart forgets finished jobs, while the
// manifest's pending marker remembers unfinished ones.
type encManager struct {
	mu       sync.Mutex
	jobs     map[string]*encJob
	failures map[string][]time.Time
	now      func() time.Time
	// cancels stops a running job; wanted remembers a cancel that arrived
	// before the run registered its context; canceledBy remembers that the
	// owner, not a shutdown, ended the run.
	cancels    map[string]context.CancelFunc
	wanted     map[string]bool
	canceledBy map[string]bool
}

func newEncManager() *encManager {
	return &encManager{jobs: map[string]*encJob{}, failures: map[string][]time.Time{}, now: time.Now,
		cancels: map[string]context.CancelFunc{}, wanted: map[string]bool{}, canceledBy: map[string]bool{}}
}

// tryStart reserves the notebook for a conversion; false if one is running.
func (m *encManager) tryStart(slug, dir string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[slug]; j != nil && j.State == jobRunning {
		return false
	}
	m.jobs[slug] = &encJob{State: jobRunning, Direction: dir}
	delete(m.wanted, slug)
	delete(m.canceledBy, slug)
	return true
}

// register gives the run its own context, ended by cancel. A cancel that
// came first ends the context at once.
func (m *encManager) register(slug string, parent context.Context) context.Context {
	ctx, cancel := context.WithCancel(parent)
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cancels[slug] = cancel
	if m.wanted[slug] {
		m.canceledBy[slug] = true
		cancel()
	}
	return ctx
}

// release frees the run's context (callers hold mu).
func (m *encManager) release(slug string) {
	if c := m.cancels[slug]; c != nil {
		c()
	}
	delete(m.cancels, slug)
	delete(m.wanted, slug)
}

// cancel asks the running job of a notebook to stop; false when none runs.
func (m *encManager) cancel(slug string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[slug]
	if j == nil || j.State != jobRunning {
		return false
	}
	m.wanted[slug] = true
	if c := m.cancels[slug]; c != nil {
		m.canceledBy[slug] = true
		c()
	}
	return true
}

// userCanceled reports that the owner asked this run to stop.
func (m *encManager) userCanceled(slug string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.canceledBy[slug]
}

// finishCanceled ends the job as canceled.
func (m *encManager) finishCanceled(slug string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[slug]; j != nil {
		j.State, j.Paused = jobCanceled, false
	}
	m.release(slug)
}

func (m *encManager) markRunning(slug string) { m.tryStart(slug, dirEncrypt) }

func (m *encManager) clear(slug string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.jobs, slug)
}

func (m *encManager) busy(slug string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	j := m.jobs[slug]
	return j != nil && j.State == jobRunning
}

func (m *encManager) snapshot(slug string) *encJob {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[slug]; j != nil {
		cp := *j
		return &cp
	}
	return nil
}

func (m *encManager) progress(slug string, p notebooks.Progress) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if j := m.jobs[slug]; j != nil {
		j.Done, j.Total, j.Paused = p.Done, p.Total, p.Paused
	}
}

func (m *encManager) finish(slug, errMsg string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.release(slug)
	if j := m.jobs[slug]; j != nil {
		j.Paused = false
		if errMsg != "" {
			j.State, j.Error = jobFailed, errMsg
		} else {
			j.State, j.Paused = jobDone, false
			j.Done = j.Total
		}
	}
}

// attempt admits one password try unless the recent failures already reach
// the limit, and counts it at once, before the slow key derivation: tries
// in flight together cannot all pass a check that none has yet recorded. A
// right password gives the try back (resetFailures).
func (m *encManager) attempt(slug string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cut := m.now().Add(-unlockWindow)
	kept := m.failures[slug][:0]
	for _, t := range m.failures[slug] {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxUnlockFailures {
		m.failures[slug] = kept
		return false
	}
	m.failures[slug] = append(kept, m.now())
	return true
}

func (m *encManager) resetFailures(slug string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.failures, slug)
}

// conversionGuard pauses every write to a notebook while it is being
// encrypted or decrypted, whichever route (browser, bearer API, webhook)
// the write comes in on. Reads and the encryption endpoints stay open.
func (s *Server) conversionGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet, http.MethodHead, http.MethodOptions:
			next.ServeHTTP(w, r)
			return
		}
		slug, rest, ok := notebookRoute(r.URL.Path)
		if !ok || strings.HasPrefix(rest, "encryption") {
			next.ServeHTTP(w, r)
			return
		}
		rid := requestIDFrom(r.Context())
		if s.enc.busy(slug) {
			s.log.Info("write refused during encryption conversion", "notebook", slug, "method", r.Method, "request_id", rid)
			w.Header().Set("Retry-After", "5")
			writeJSON(w, http.StatusLocked, map[string]string{"error": "notebook is being encrypted or decrypted; writes are paused"})
			return
		}
		// A locked notebook cannot be written: its plaintext view (notes,
		// reference scans, GC) would be empty or wrong without the key.
		if nb, found := s.reg.Get(slug); found && nb.Manifest.Encrypted() && !s.reg.Unlocked(slug) {
			s.log.Debug("write refused: notebook is locked", "notebook", slug, "method", r.Method, "request_id", rid)
			writeEncryptionLocked(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// notebookRoute splits /n/{slug}/rest, /api/v1/n/{slug}/rest and
// /hooks/{slug}/rest.
func notebookRoute(p string) (slug, rest string, ok bool) {
	for _, prefix := range []string{"/api/v1/n/", "/n/", "/hooks/"} {
		if strings.HasPrefix(p, prefix) {
			tail := strings.TrimPrefix(p, prefix)
			slug, rest, _ = strings.Cut(tail, "/")
			return slug, rest, slug != ""
		}
	}
	return "", "", false
}

// writeEncryptionLocked answers 423 with a code the client uses to tell
// "encrypted notebook needs its password" from a content lock (which
// also answers 423 but names a path).
func writeEncryptionLocked(w http.ResponseWriter) {
	writeJSON(w, http.StatusLocked, map[string]string{"error": "notebook is locked", "code": "encryption_locked"})
}

type encStatusBody struct {
	Enabled bool    `json:"enabled"`
	Locked  bool    `json:"locked"`
	Pending string  `json:"pending"`
	Job     *encJob `json:"job"`
	// NamesHidden is true once the notebook uses the opaque layout (ADR
	// 0006). An encrypted notebook that says false keeps plain file names
	// on disk until the owner asks to hide them.
	NamesHidden bool `json:"namesHidden"`
	// KeysVisible is true when notes live in the object store (S3 notes
	// opt-in) and the notebook is not opaque: the note paths are then the
	// object keys, readable by whoever operates the bucket (#269).
	KeysVisible bool `json:"keysVisible"`
}

func (s *Server) encStatusOf(nb *notebooks.Notebook) encStatusBody {
	slug := nb.Manifest.Slug
	st := encStatusBody{Enabled: nb.Manifest.Encrypted(), Job: s.enc.snapshot(slug)}
	// A conversion that has not finished still leaves plain names behind.
	st.KeysVisible = s.noteRemoteEnabled() && (!vault.IsOpaque(nb.Layout.Vault()) || nb.Manifest.Encrypted() && nb.Manifest.Encryption.Pending != "")
	if st.Enabled {
		st.Locked = !s.reg.Unlocked(slug)
		st.Pending = nb.Manifest.Encryption.Pending
		st.NamesHidden = vault.IsOpaque(nb.Layout.Vault())
	}
	return st
}

func (s *Server) encNotebook(w http.ResponseWriter, r *http.Request) (*notebooks.Notebook, bool) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
	}
	return nb, ok
}

type passwordBody struct {
	Password string `json:"password"`
	Confirm  bool   `json:"confirm"`
}

func readPassword(w http.ResponseWriter, r *http.Request) (passwordBody, bool) {
	var b passwordBody
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&b); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return b, false
	}
	return b, true
}

func (s *Server) encryptionStatus(w http.ResponseWriter, r *http.Request) {
	if nb, ok := s.encNotebook(w, r); ok {
		writeJSON(w, http.StatusOK, s.encStatusOf(nb))
	}
}

func (s *Server) encryptionEstimate(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	est, err := notebooks.EstimateConversion(nb.Layout)
	if err != nil {
		s.log.Error("encryption estimate failed", "notebook", nb.Manifest.Slug, "err", err, "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not estimate"})
		return
	}
	writeJSON(w, http.StatusOK, est)
}

func (s *Server) enableEncryption(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	slug := nb.Manifest.Slug
	body, ok := readPassword(w, r)
	if !ok {
		return
	}
	if len(body.Password) < crypt.MinPasswordLen {
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("password must be at least %d characters", crypt.MinPasswordLen)})
		return
	}
	if nb.Manifest.Encrypted() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notebook is already encrypted"})
		return
	}
	if !s.enc.tryStart(slug, dirEncrypt) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	fail := func(msg string, err error) {
		s.enc.clear(slug)
		s.log.Error("encryption enable failed", "notebook", slug, "err", err, "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": msg})
	}
	params, err := s.encParams()
	if err != nil {
		fail("could not prepare encryption", err)
		return
	}
	key, params, err := crypt.Setup([]byte(body.Password), params)
	if err != nil {
		s.enc.clear(slug)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid encryption settings"})
		return
	}
	enc := notebooks.NewEncryption(params)
	enc.Pending = notebooks.PendingEncrypt
	nb, err = s.reg.SetEncryption(slug, enc)
	s.idxc.drop(slug)
	if err != nil {
		key.Zero()
		fail("could not save the setting", err)
		return
	}
	for _, root := range nb.Layout.CryptRoots() {
		crypt.Keys.Unlock(root, key)
	}
	key.Zero()
	s.log.Info("encryption enable started", "notebook", slug, "request_id", requestIDFrom(r.Context()))
	s.startConversion(nb, dirEncrypt, actorFrom(r))
	writeJSON(w, http.StatusAccepted, s.encStatusOf(nb))
}

// verifyPassword unlocks the notebook with the request's password,
// answering 403 (wrong) or 429 (too many recent failures) itself.
func (s *Server) verifyPassword(w http.ResponseWriter, r *http.Request, slug, password string) bool {
	rid := requestIDFrom(r.Context())
	if !s.enc.attempt(slug) {
		s.log.Warn("encryption unlock throttled", "notebook", slug, "request_id", rid)
		w.Header().Set("Retry-After", "60")
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many failed attempts; try again shortly"})
		return false
	}
	pw := []byte(password)
	defer clear(pw) // the request's copy of the password; the string stays until GC
	err := s.reg.Unlock(slug, pw)
	switch {
	case err == nil:
		s.enc.resetFailures(slug)
		return true
	case errors.Is(err, crypt.ErrWrongPassword):
		s.log.Warn("encryption unlock rejected", "notebook", slug, "request_id", rid)
		writeJSON(w, http.StatusForbidden, map[string]string{"error": "wrong password"})
	case errors.Is(err, notebooks.ErrNotEncrypted):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notebook is not encrypted"})
	default:
		s.log.Error("encryption unlock failed", "notebook", slug, "err", err, "request_id", rid)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "encryption settings are unreadable"})
	}
	return false
}

func (s *Server) unlockEncryption(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	body, ok := readPassword(w, r)
	if !ok {
		return
	}
	if !nb.Manifest.Encrypted() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notebook is not encrypted"})
		return
	}
	if !s.verifyPassword(w, r, nb.Manifest.Slug, body.Password) {
		return
	}
	s.log.Info("notebook unlocked", "notebook", nb.Manifest.Slug, "request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, s.encStatusOf(nb))
}

func (s *Server) lockEncryption(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	slug := nb.Manifest.Slug
	if !nb.Manifest.Encrypted() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notebook is not encrypted"})
		return
	}
	if s.enc.busy(slug) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is running"})
		return
	}
	// Stop a running index build before the key and the in-memory index go.
	s.idxc.drop(slug)
	_ = s.reg.Lock(slug)
	s.wipeTransient(nb)
	s.log.Info("notebook locked", "notebook", slug, "request_id", requestIDFrom(r.Context()))
	writeJSON(w, http.StatusOK, s.encStatusOf(nb))
}

// hideNames converts a notebook that was encrypted before the opaque layout
// existed (#218): the same resumable job enabling encryption runs, over
// notes that are already ciphertext. The password is required even when the
// notebook is unlocked: this rewrites every file and replaces the git
// history, so it is a deliberate act.
func (s *Server) hideNames(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	slug := nb.Manifest.Slug
	body, ok := readPassword(w, r)
	if !ok {
		return
	}
	switch {
	case !nb.Manifest.Encrypted():
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notebook is not encrypted"})
		return
	case nb.Manifest.Encryption.Pending != "":
		writeJSON(w, http.StatusConflict, map[string]string{"error": "finish the unfinished run first"})
		return
	case vault.IsOpaque(nb.Layout.Vault()):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "names are already hidden"})
		return
	case s.enc.busy(slug):
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	if !s.verifyPassword(w, r, slug, body.Password) {
		return
	}
	if !s.enc.tryStart(slug, dirEncrypt) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	enc := *nb.Manifest.Encryption
	enc.Pending = notebooks.PendingEncrypt
	nb, err := s.reg.SetEncryption(slug, &enc)
	s.idxc.drop(slug)
	if err != nil {
		s.enc.clear(slug)
		s.log.Error("hide names failed to start", "notebook", slug, "err", err, "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the setting"})
		return
	}
	s.log.Info("hide names started", "notebook", slug, "request_id", requestIDFrom(r.Context()))
	s.startConversion(nb, dirEncrypt, actorFrom(r))
	writeJSON(w, http.StatusAccepted, s.encStatusOf(nb))
}

func (s *Server) disableEncryption(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	slug := nb.Manifest.Slug
	body, ok := readPassword(w, r)
	if !ok {
		return
	}
	if !body.Confirm || body.Password == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "password and confirm are required to decrypt"})
		return
	}
	if !nb.Manifest.Encrypted() {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "notebook is not encrypted"})
		return
	}
	if s.enc.busy(slug) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	if !s.verifyPassword(w, r, slug, body.Password) {
		return
	}
	if !s.enc.tryStart(slug, dirDecrypt) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	enc := *nb.Manifest.Encryption
	enc.Pending = notebooks.PendingDecrypt
	nb, err := s.reg.SetEncryption(slug, &enc)
	s.idxc.drop(slug)
	if err != nil {
		s.enc.clear(slug)
		s.log.Error("encryption disable failed", "notebook", slug, "err", err, "request_id", requestIDFrom(r.Context()))
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "could not save the setting"})
		return
	}
	s.log.Info("encryption disable started", "notebook", slug, "request_id", requestIDFrom(r.Context()))
	s.startConversion(nb, dirDecrypt, actorFrom(r))
	writeJSON(w, http.StatusAccepted, s.encStatusOf(nb))
}

// resumeEncryption restarts a conversion that was interrupted or failed.
func (s *Server) resumeEncryption(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.encNotebook(w, r)
	if !ok {
		return
	}
	slug := nb.Manifest.Slug
	body, ok := readPassword(w, r)
	if !ok {
		return
	}
	if !nb.Manifest.Encrypted() || nb.Manifest.Encryption.Pending == "" {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "nothing to resume"})
		return
	}
	if s.enc.busy(slug) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	if !s.reg.Unlocked(slug) && !s.verifyPassword(w, r, slug, body.Password) {
		return
	}
	dir := nb.Manifest.Encryption.Pending
	if !s.enc.tryStart(slug, dir) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "a conversion is already running"})
		return
	}
	s.log.Info("encryption resume started", "notebook", slug, "direction", dir, "request_id", requestIDFrom(r.Context()))
	s.startConversion(nb, dir, actorFrom(r))
	writeJSON(w, http.StatusAccepted, s.encStatusOf(nb))
}

// cancelEncryption stops a running or paused conversion (#278). The pending
// marker stays, so resume finishes the run later, and writes to the notebook
// are allowed again as soon as the run has stopped. It answers 409 when no
// conversion is running, with the status (the job reads canceled) once the
// run has stopped, or 202 if it is still stopping.
func (s *Server) cancelEncryption(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	if !s.enc.cancel(slug) {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "no conversion is running"})
		return
	}
	s.log.Info("encryption cancel requested", "notebook", slug, "request_id", requestIDFrom(r.Context()))
	s.emitAs(r.Context(), actorFrom(r), "http", 0, nb, "encryption.canceled", "", nil)
	deadline := time.Now().Add(cancelWait)
	for s.enc.busy(slug) && time.Now().Before(deadline) && r.Context().Err() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	code := http.StatusOK
	if s.enc.busy(slug) {
		code = http.StatusAccepted
	}
	writeJSON(w, code, s.encStatusOf(nb))
}

// cancelWait is how long a cancel waits for the run to stop before
// answering 202 (a note being converted finishes first).
const cancelWait = 5 * time.Second

// startConversion runs the job in the background. The caller has already
// reserved the notebook with tryStart.
func (s *Server) startConversion(nb *notebooks.Notebook, dir, actor string) {
	s.encWG.Add(1)
	go func() {
		defer s.encWG.Done()
		s.runConversion(nb, dir, actor)
	}()
}

func (s *Server) runConversion(nb *notebooks.Notebook, dir, actor string) {
	slug := nb.Manifest.Slug
	start := time.Now()
	defer func() {
		if rec := recover(); rec != nil {
			s.log.Error("encryption conversion panicked", "notebook", slug, "panic", fmt.Sprint(rec))
			s.enc.finish(slug, "internal error")
		}
	}()
	encrypt := dir == dirEncrypt
	ctx := s.enc.register(slug, s.encCtx)
	// failed ends the job as failed, or as canceled when the owner stopped it
	// (a server shutdown is never a cancel).
	failed := func(msg string) {
		if s.encCtx.Err() == nil && s.enc.userCanceled(slug) {
			s.log.Info("encryption conversion canceled", "notebook", slug, "direction", dir,
				"duration_ms", time.Since(start).Milliseconds())
			s.enc.finishCanceled(slug)
			return
		}
		s.enc.finish(slug, msg)
	}

	// Repeat until a pass changes nothing: a write that raced a pass
	// (for example from a plugin) is picked up by the next one.
	changed := 0
	// Backup files are rewritten by a conversion: signed manifests naming
	// them are signed again with the configured key.
	signer := s.backupSigner()
	defer signer.Zero()
	for pass := 0; pass < 5; pass++ {
		res, err := notebooks.ConvertNotebookWith(ctx, nb.Layout, encrypt,
			notebooks.ConvertOptions{Signer: signer, Remote: s.conversionRemote(nb), Notebook: slug},
			func(p notebooks.Progress) { s.enc.progress(slug, p) })
		changed += res.Changed
		if err != nil {
			s.log.Error("encryption conversion failed", "notebook", slug, "direction", dir,
				"files_changed", changed, "duration_ms", time.Since(start).Milliseconds(), "err", err)
			failed(publicConvertError(err))
			return
		}
		s.log.Debug("encryption conversion pass", "notebook", slug, "direction", dir, "pass", pass, "changed", res.Changed)
		if res.Changed == 0 {
			break
		}
	}

	if encrypt {
		s.wipeTransient(nb)
	}
	if err := s.finishHistory(ctx, nb, encrypt); err != nil {
		s.log.Error("encryption history step failed", "notebook", slug, "direction", dir, "err", err)
		failed("could not move the git history; resume to retry")
		return
	}

	var err error
	if encrypt {
		cur := *nb.Manifest.Encryption
		cur.Pending = ""
		_, err = s.reg.SetEncryption(slug, &cur)
		s.idxc.drop(slug)
		if err == nil && s.cfg.S3Enabled() {
			pctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			s.purgeOffsitePlaintext(pctx, nil, nb)
			cancel()
		}
	} else {
		_, err = s.reg.SetEncryption(slug, nil)
		s.idxc.drop(slug)
	}
	if err != nil {
		s.log.Error("encryption finalise failed", "notebook", slug, "direction", dir, "err", err)
		s.enc.finish(slug, "could not save the final state")
		return
	}
	s.log.Info("encryption conversion finished", "notebook", slug, "direction", dir,
		"files_changed", changed, "duration_ms", time.Since(start).Milliseconds())
	typ := "encryption.enabled"
	if !encrypt {
		typ = "encryption.disabled"
	}
	// Audit before publishing "done", so a client that sees "done" knows
	// the run has fully finished writing.
	s.emitAs(context.Background(), actor, "http", 0, nb, typ, "", map[string]any{"filesChanged": changed})
	s.enc.finish(slug, "")
}

// finishHistory handles git, the one place plaintext can hide that file
// conversion does not reach. Encrypting archives the old history
// (encrypted) and starts a fresh repository; decrypting restores the
// archive as an ordinary bundle.
func (s *Server) finishHistory(ctx context.Context, nb *notebooks.Notebook, encrypt bool) error {
	slug := nb.Manifest.Slug
	key, err := crypt.Keys.Lookup(nb.Layout.Vault()).Require()
	if err != nil {
		return err
	}
	defer key.Zero()
	// Stop autocommit first: it must not touch a repository being replaced.
	s.pauseGit(slug)
	// Before the repository changes, so the mark survives a crash after it:
	// the next ship then replaces the shipped plaintext history.
	s.markGitRewritten(nb)
	if encrypt {
		s.markOffsitePurge(nb)
	}
	if !encrypt {
		restored, err := notebooks.RestoreHistory(nb.Layout, key)
		if err == nil && restored {
			s.log.Info("git history archive restored", "notebook", slug)
			s.kickGitShip(slug)
		}
		return err
	}
	archived, err := notebooks.ArchiveHistory(ctx, nb.Layout, key)
	if err == nil && archived {
		s.log.Info("git history archived and repository reset", "notebook", slug)
		s.kickGitShip(slug)
	}
	return err
}

// wipeTransient deletes derived and staged data that may hold plaintext
// of an encrypted notebook: cached thumbnails (written before encryption
// was on) and half-finished upload/import/export staging. All of it is
// regenerable or restartable. Best effort; failures are logged.
func (s *Server) wipeTransient(nb *notebooks.Notebook) {
	slug := nb.Manifest.Slug
	if err := os.RemoveAll(transformCacheDir(nb)); err != nil {
		s.log.Warn("could not remove cached transforms", "notebook", slug, "err", err)
	}
	for _, dir := range []string{nb.Layout.Transfers(), nb.Layout.Import()} {
		ents, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range ents {
			if err := os.RemoveAll(filepath.Join(dir, e.Name())); err != nil {
				s.log.Warn("could not remove staged transfers", "notebook", slug, "err", err)
			}
		}
	}
	s.log.Debug("transient plaintext removed", "notebook", slug)
}

// pauseGit flushes and drops a notebook's autocommit flusher; the next
// write creates a fresh one.
func (s *Server) pauseGit(slug string) {
	s.gitMu.Lock()
	defer s.gitMu.Unlock()
	if f := s.git[slug]; f != nil {
		if err := f.Close(); err != nil {
			s.log.Warn("git flush failed", "notebook", slug, "err", err)
		}
		delete(s.git, slug)
	}
}

// publicConvertError describes a failure without absolute paths or
// content. The notebook-relative file name is safe to show.
func publicConvertError(err error) string {
	var ce *notebooks.ConvertError
	reason := "i/o error"
	switch {
	case errors.Is(err, context.Canceled):
		return "interrupted by shutdown; resume to continue"
	case errors.Is(err, crypt.ErrDecrypt):
		reason = "authentication failed (file is corrupt or was changed)"
	case errors.Is(err, crypt.ErrLocked):
		reason = "notebook is locked"
	case errors.Is(err, os.ErrNotExist):
		reason = "file is missing"
	}
	if errors.As(err, &ce) {
		return fmt.Sprintf("stopped at %s: %s", ce.Path, reason)
	}
	return reason
}
