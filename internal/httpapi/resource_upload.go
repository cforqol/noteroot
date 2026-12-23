package httpapi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"noteroot/internal/notebooks"
	"noteroot/internal/resources"
)

// Resumable attachment uploads (#117).
//
// POST /n/{slug}/resources takes a whole file in one request, so a
// connection that drops at 95% costs the full 95%. These routes take
// the same file in pieces instead, with the same offset fencing as the
// import jobs in transfer.go: every chunk names the offset it starts
// at, and a chunk that does not start where the staged bytes end gets
// 409 with the true offset rather than a gap or a duplicate. A client
// that lost a reply asks where the upload is and carries on from there.
//
// An upload is a pending row in the resource journal — the upload id is
// the journal entry id — so it holds its quota reservation exactly like
// a one-request upload does, plus a staging directory under the
// notebook's transfers dir for the bytes received so far. "Complete"
// hashes the staged bytes, checks them against the checksum the client
// declared, and hands them to the same Store.Put / Journal.Commit the
// one-request path uses; from there on a chunked upload is
// indistinguishable from any other attachment.
//
// The routes live under /n/{slug}/uploads rather than
// /n/{slug}/resources/uploads: the latter is ambiguous with
// /n/{slug}/resources/{sha}/thumb and friends, which ServeMux refuses
// to register.

const (
	uploadDataName = "upload.part"

	// maxUploadChunkSize bounds one PATCH body, which is read into
	// memory before it is appended. The web client sends 4 MiB chunks;
	// the ceiling leaves room for other clients without letting one
	// request pin much more than that.
	maxUploadChunkSize = 16 << 20
)

func uploadJobDir(nb *notebooks.Notebook, id string) string {
	return filepath.Join(nb.Layout.Transfers(), "upload", id)
}

// keyedMutex is one mutex per key, created on first use and dropped
// when its last holder lets go — upload ids are random and unbounded
// over a server's lifetime, so the map must not keep them.
type keyedMutex struct {
	mu sync.Mutex
	m  map[string]*keyedLock
}

type keyedLock struct {
	mu   sync.Mutex
	refs int
}

func (k *keyedMutex) lock(key string) (unlock func()) {
	k.mu.Lock()
	if k.m == nil {
		k.m = make(map[string]*keyedLock)
	}
	l := k.m[key]
	if l == nil {
		l = &keyedLock{}
		k.m[key] = l
	}
	l.refs++
	k.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		k.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(k.m, key)
		}
		k.mu.Unlock()
	}
}

// extendUploadDeadline overrides the server-wide ReadTimeout and
// WriteTimeout, which are sized for ordinary API calls, with the longer
// UploadTimeout for this request only — a large attachment on a slow
// connection can easily run past 10s without this (#114). Unsupported
// on ResponseWriters that don't expose the underlying connection (e.g.
// in tests); that error is intentionally ignored, same as the stdlib
// examples do.
func (s *Server) extendUploadDeadline(w http.ResponseWriter) {
	if s.uploadTimeout <= 0 {
		return
	}
	deadline := time.Now().Add(s.uploadTimeout)
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)
}

// policyErrorStatus maps a resources.Policy.Validate error to its HTTP
// status.
func policyErrorStatus(err error) int {
	switch {
	case errors.Is(err, resources.ErrTooLarge):
		return http.StatusRequestEntityTooLarge
	case errors.Is(err, resources.ErrBadMIME), errors.Is(err, resources.ErrBadName):
		return http.StatusUnsupportedMediaType
	}
	return http.StatusBadRequest
}

// storeErrorStatus maps a Store.Put error to its HTTP status: 502 when
// the backend refused the bytes, 500 for anything else.
func storeErrorStatus(err error) int {
	if strings.Contains(err.Error(), "write:") || strings.Contains(err.Error(), "hash:") {
		return http.StatusBadGateway
	}
	return http.StatusInternalServerError
}

// uploadOffset is the number of bytes received so far: the staged
// file's own size, never a separately tracked counter that could drift
// from it. A missing staging directory is os.ErrNotExist.
func uploadOffset(dir string) (int64, error) {
	if _, err := os.Stat(dir); err != nil {
		return 0, err
	}
	fi, err := os.Stat(filepath.Join(dir, uploadDataName))
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

// beginUpload handles POST /n/{slug}/uploads — checks the file against
// the upload policy and the quota before a single byte of it is sent,
// reserves its size, and opens a staging area for its chunks.
//
// Body: {"filename":"clip.mp4","size":123456,"mime":"video/mp4"}
func (s *Server) beginUpload(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	var req struct {
		Filename string `json:"filename"`
		Size     int64  `json:"size"`
		MIME     string `json:"mime"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	// Unlike the one-request upload, the size is never unknown here:
	// it is what "complete" checks the staged bytes against.
	if req.Filename == "" || req.Size <= 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "filename and a positive size required"})
		return
	}
	mime := req.MIME
	if mime == "" || mime == "application/octet-stream" {
		mime = resources.SniffMIME(req.Filename)
	}
	sanitizedName, err := s.resourcePolicy().Validate(req.Filename, req.Size, mime)
	if err != nil {
		writeJSON(w, policyErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}

	_, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	id, err := s.reserveQuota(r.Context(), journal, sanitizedName, mime, req.Size)
	if err != nil {
		if errors.Is(err, ErrQuotaExceeded) {
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "journal begin failed"})
		return
	}
	if err := os.MkdirAll(uploadJobDir(nb, id), 0o700); err != nil {
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", journal.Abort(id), "entry", id)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload create failed"})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":           id,
		"offset":       0,
		"size":         req.Size,
		"maxChunkSize": maxUploadChunkSize,
	})
}

// openUpload is one upload as a handler sees it, held under the
// upload's lock until release is called.
type openUpload struct {
	nb      *notebooks.Notebook
	id      string
	dir     string
	store   resources.Store
	journal *resources.Journal
	entry   resources.JournalEntry
	// offset is the number of staged bytes; -1 when the staging
	// directory is gone (an upload that is finished or was never
	// chunked).
	offset  int64
	release func()
}

// pending reports whether the upload can still take chunks. A pending
// journal entry alone is not enough: one-request and presigned uploads
// are pending entries too, and they have no staging directory.
func (u *openUpload) pending() bool {
	return u.entry.State == resources.StatePending && u.offset >= 0
}

// uploadTarget resolves the notebook and upload id of a per-upload
// request, answering 404 itself when either is not there. It touches
// neither the journal nor the lock, so appendUpload can turn away a
// request for an upload that does not exist before reading its body.
func (s *Server) uploadTarget(w http.ResponseWriter, r *http.Request) (*notebooks.Notebook, string, bool) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return nil, "", false
	}
	id := r.PathValue("id")
	if !validTransferID(id) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
		return nil, "", false
	}
	return nb, id, true
}

// openUpload takes the upload's lock and loads its journal entry and
// staged offset. Requests for one upload are serialized by it, so two
// chunks carrying the same offset cannot both find it current. The
// caller must call release when ok.
func (s *Server) openUpload(w http.ResponseWriter, r *http.Request, nb *notebooks.Notebook, id string) (*openUpload, bool) {
	store, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return nil, false
	}
	unlock := s.uploadLocks.lock(nb.Manifest.Slug + "/" + id)
	release := func() {
		unlock()
		cleanup()
	}
	entry, err := journal.Get(id)
	if err != nil {
		release()
		if errors.Is(err, resources.ErrEntryNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
			return nil, false
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload read failed"})
		return nil, false
	}
	dir := uploadJobDir(nb, id)
	offset, err := uploadOffset(dir)
	if errors.Is(err, os.ErrNotExist) {
		offset = -1
	} else if err != nil {
		release()
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload read failed"})
		return nil, false
	}
	return &openUpload{
		nb: nb, id: id, dir: dir,
		store: store, journal: journal, entry: entry,
		offset: offset, release: release,
	}, true
}

// renewUploadReservation keeps an upload's quota reservation alive. A
// pending entry only counts against the quota while it is younger than
// quotaCutoff, and a large file on a slow line, or one resumed the next
// morning, outlives that; every chunk therefore refreshes the entry.
// If the reservation has already lapsed, its bytes may have been given
// to someone else in the meantime, so it is taken out again like a new
// one — ErrQuotaExceeded when it no longer fits.
func (s *Server) renewUploadReservation(ctx context.Context, journal *resources.Journal, entry resources.JournalEntry) error {
	if s.cfg.QuotaBytes > 0 || s.cfg.GlobalQuotaBytes > 0 {
		s.uploadMu.Lock()
		defer s.uploadMu.Unlock()
		if entry.UpdatedAt.Before(s.quotaCutoff()) {
			if err := s.fitsQuota(ctx, journal, entry.Size); err != nil {
				return err
			}
			if err := s.fitsGlobalQuota(ctx, entry.Size); err != nil {
				return err
			}
		}
	}
	return journal.Touch(entry.ID)
}

// writeReservationError answers a failed renewUploadReservation.
func writeReservationError(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrQuotaExceeded) {
		writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload reservation failed"})
}

// appendUpload handles PATCH /n/{slug}/uploads/{id} — appends one chunk.
//
// The caller declares the offset it believes the upload is at via the
// X-Noteroot-Offset request header; a mismatch means its view is stale
// (the last chunk never reached the server, or reached it and the reply
// was lost) and gets 409 with the server's true offset.
func (s *Server) appendUpload(w http.ResponseWriter, r *http.Request) {
	s.extendUploadDeadline(w)
	nb, id, ok := s.uploadTarget(w, r)
	if !ok {
		return
	}
	if _, err := os.Stat(uploadJobDir(nb, id)); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
		return
	}
	offset, err := parseOffsetHeader(r.Header.Get("X-Noteroot-Offset"))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing or invalid X-Noteroot-Offset"})
		return
	}

	// The whole chunk is read before the lock is taken and before
	// anything is written: a request that dies part-way leaves the
	// upload exactly where it was, and a slow one holds nobody up.
	chunk, err := io.ReadAll(io.LimitReader(r.Body, maxUploadChunkSize+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "chunk read failed: " + err.Error()})
		return
	}
	if len(chunk) > maxUploadChunkSize {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "chunk too large"})
		return
	}

	u, ok := s.openUpload(w, r, nb, id)
	if !ok {
		return
	}
	defer u.release()
	if !u.pending() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
		return
	}
	if offset != u.offset {
		writeJSON(w, http.StatusConflict, map[string]any{"error": "offset mismatch", "offset": u.offset})
		return
	}
	if u.offset+int64(len(chunk)) > u.entry.Size {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "chunk runs past the declared size"})
		return
	}
	if err := s.renewUploadReservation(r.Context(), u.journal, u.entry); err != nil {
		writeReservationError(w, err)
		return
	}

	// A write that fails part-way leaves a prefix of the chunk behind.
	// That is still a correct prefix of the file, and the offset is the
	// staged file's size, so the client's next request resyncs to it.
	f, err := os.OpenFile(filepath.Join(u.dir, uploadDataName), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload write failed"})
		return
	}
	_, writeErr := f.Write(chunk)
	closeErr := f.Close()
	if writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		s.serverError(w, r, http.StatusInternalServerError, "write failed", writeErr,
			"notebook", r.PathValue("slug"), "upload", r.PathValue("id"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"offset": u.offset + int64(len(chunk))})
}

// uploadStatus handles GET /n/{slug}/uploads/{id} — the offset a
// resuming client should continue from.
func (s *Server) uploadStatus(w http.ResponseWriter, r *http.Request) {
	nb, id, ok := s.uploadTarget(w, r)
	if !ok {
		return
	}
	u, ok := s.openUpload(w, r, nb, id)
	if !ok {
		return
	}
	defer u.release()
	if !u.pending() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"id": id, "offset": u.offset, "size": u.entry.Size})
}

// completeUpload handles POST /n/{slug}/uploads/{id}/complete — turns
// the staged bytes into an attachment and answers exactly as the
// one-request upload does.
//
// The staged bytes are hashed before they go anywhere near the store,
// and compared with the X-Content-SHA256 the client computed from the
// file it meant to send. A mismatch means some chunk was mangled on
// the way; nothing is stored and the upload is discarded, since there
// is no telling which staged bytes are the bad ones.
//
// Completing is safe to repeat: a client that never saw the first
// reply gets the committed attachment back (200, created false) rather
// than a 404 for an upload that no longer exists.
func (s *Server) completeUpload(w http.ResponseWriter, r *http.Request) {
	s.extendUploadDeadline(w)
	nb, id, ok := s.uploadTarget(w, r)
	if !ok {
		return
	}
	want := strings.ToLower(r.Header.Get("X-Content-SHA256"))
	if want != "" && !resources.ValidSHA(want) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid X-Content-SHA256: must be 64 hex chars"})
		return
	}
	u, ok := s.openUpload(w, r, nb, id)
	if !ok {
		return
	}
	defer u.release()

	const corrupted = "upload corrupted in transit: checksum mismatch, please retry"
	if u.entry.State == resources.StateCommitted {
		if want != "" && want != u.entry.SHA {
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": corrupted})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":       id,
			"sha":      u.entry.SHA,
			"filename": u.entry.Filename,
			"size":     u.entry.Size,
			"mime":     u.entry.MIME,
			"created":  false,
		})
		return
	}
	if !u.pending() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
		return
	}
	if u.offset != u.entry.Size {
		writeJSON(w, http.StatusConflict, map[string]any{
			"error": "upload incomplete", "offset": u.offset, "size": u.entry.Size,
		})
		return
	}

	f, err := os.Open(filepath.Join(u.dir, uploadDataName))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload read failed"})
		return
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload read failed"})
		return
	}
	if got := hex.EncodeToString(h.Sum(nil)); want != "" && want != got {
		_ = f.Close()
		_ = os.RemoveAll(u.dir)
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", u.journal.Abort(id), "entry", id)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": corrupted})
		return
	}

	// Audio must be the container it claims to be (#94); a mismatch ends
	// the upload like a corrupted one.
	if base, ok := resources.BaseMIME(u.entry.MIME); ok && strings.HasPrefix(base, "audio/") {
		head := make([]byte, resources.AudioHeadLen)
		n, _ := f.ReadAt(head, 0)
		if err := resources.CheckAudio(u.entry.MIME, head[:n]); err != nil {
			_ = f.Close()
			_ = os.RemoveAll(u.dir)
			s.undo(r.Context(), r.PathValue("slug"), "journal abort", u.journal.Abort(id), "entry", id)
			writeJSON(w, policyErrorStatus(err), map[string]string{"error": err.Error()})
			return
		}
	}

	if err := s.renewUploadReservation(r.Context(), u.journal, u.entry); err != nil {
		writeReservationError(w, err)
		return
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload read failed"})
		return
	}
	// A store or journal failure from here on leaves the upload as it
	// is, staged bytes and all, so the client can simply complete again
	// once the backend is back — Put is idempotent for the same bytes.
	sha, storedSize, created, err := u.store.Put(f)
	if err != nil {
		s.serverError(w, r, storeErrorStatus(err), "store failed", err,
			"notebook", r.PathValue("slug"), "upload", r.PathValue("id"))
		return
	}
	if err := u.journal.Commit(id, sha); err != nil {
		s.log.Error("journal commit failed", "notebook", nb.Manifest.Slug, "sha", sha, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "journal commit failed"})
		return
	}
	_ = f.Close()
	_ = os.RemoveAll(u.dir)

	s.emit(r, nb, "resource.upload", u.entry.Filename, map[string]any{"sha": sha, "size": storedSize, "created": created})
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":       id,
		"sha":      sha,
		"filename": u.entry.Filename,
		"size":     storedSize,
		"mime":     u.entry.MIME,
		"created":  created, // false = dedup hit, already present
	})
}

// deleteUpload handles DELETE /n/{slug}/uploads/{id} — cancels an
// upload in progress: its staged bytes are discarded and its quota
// reservation released.
func (s *Server) deleteUpload(w http.ResponseWriter, r *http.Request) {
	nb, id, ok := s.uploadTarget(w, r)
	if !ok {
		return
	}
	u, ok := s.openUpload(w, r, nb, id)
	if !ok {
		return
	}
	defer u.release()
	if !u.pending() {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such upload"})
		return
	}
	if err := os.RemoveAll(u.dir); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "upload delete failed"})
		return
	}
	s.undo(r.Context(), r.PathValue("slug"), "journal abort", u.journal.Abort(id), "entry", id)
	writeJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

// sweepUploads removes uploads nobody has sent a chunk to for
// transferTTL and aborts their journal entries, which is what gives
// the reserved quota back for good. Staleness is judged as
// sweepTransfers judges it: from the staged data's mtime, or the
// directory's own when no chunk ever arrived.
func (s *Server) sweepUploads(nb *notebooks.Notebook, journal *resources.Journal) int {
	baseDir := filepath.Join(nb.Layout.Transfers(), "upload")
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return 0
	}
	cutoff := time.Now().Add(-transferTTL)
	n := 0
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		n += s.sweepUpload(nb, journal, baseDir, e.Name(), cutoff)
	}
	return n
}

// sweepUpload removes one upload if it is stale, under the upload's
// lock so a chunk arriving at the same moment either lands before the
// staleness check or finds the upload gone.
func (s *Server) sweepUpload(nb *notebooks.Notebook, journal *resources.Journal, baseDir, id string, cutoff time.Time) int {
	unlock := s.uploadLocks.lock(nb.Manifest.Slug + "/" + id)
	defer unlock()
	dir := filepath.Join(baseDir, id)
	modTime, ok := latestDataModTime(dir, []string{uploadDataName})
	if !ok || !modTime.Before(cutoff) {
		return 0
	}
	if err := os.RemoveAll(dir); err != nil {
		return 0
	}
	// Already committed or aborted (a crash between the journal write
	// and the directory removal) is fine: the directory was the debris.
	s.undo(context.Background(), nb.Manifest.Slug, "journal abort", journal.Abort(id), "entry", id)
	return 1
}
