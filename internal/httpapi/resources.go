package httpapi

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
	"noteroot/internal/resources"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// resourcePolicy returns the policy applied to uploads. It reads limits
// from environment-style overrides on the config later; for now it uses
// the recommended defaults.
func (s *Server) resourcePolicy() resources.Policy {
	return resources.DefaultPolicy()
}

// openResources opens (or reuses) the per-notebook resource store and
// journal. The store backend is selected by config: S3 when configured,
// LocalStore otherwise. The journal borrows the notebook's state DB for
// the request duration.
func (s *Server) openResources(ctx context.Context, nb *notebooks.Notebook) (
	resources.Store, *resources.Journal, func(), error,
) {
	store, journal, cleanup, err := s.openResourcesRaw(ctx, nb)
	if err != nil {
		// Handlers turn this into a bare "resources unavailable" 500;
		// this is where an unreachable S3 or an unopenable state DB
		// leaves its only server-side trace.
		s.log.Error("open resources failed", "notebook", nb.Manifest.Slug, "err", err)
	}
	return store, journal, cleanup, err
}

func (s *Server) openResourcesRaw(ctx context.Context, nb *notebooks.Notebook) (
	resources.Store, *resources.Journal, func(), error,
) {
	s3Cfg := resources.S3Config{
		Endpoint:  s.cfg.S3Endpoint,
		Bucket:    s.cfg.S3Bucket,
		Region:    s.cfg.S3Region,
		AccessKey: s.cfg.S3AccessKey,
		SecretKey: s.cfg.S3SecretKey,
		PathStyle: s.cfg.S3PathStyle,
		SSE:       s.cfg.S3SSE,
		SSEKeyID:  s.cfg.S3SSEKeyID,
		Transport: s.transport,
	}
	if s.attachmentsLocal(nb) {
		// the notes were moved back to this server's disks (#359, per
		// notebook #360): the attachments are there too. S3 stays configured
		// for offsite backups.
		s3Cfg = resources.S3Config{}
	}
	store, err := resources.NewStore(nb.Layout.Resources(), s3Cfg)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open store: %w", err)
	}
	store = resources.BindRequest(store, ctx)
	db, rebuilt, err := state.OpenFor(ctx, nb.Layout.StateDB(), nb.Layout.Vault())
	if err != nil {
		return nil, nil, nil, fmt.Errorf("open state: %w", err)
	}
	journal := resources.NewJournal(db.DB).WithNames(db)
	if rebuilt {
		s.reconcileAfterRebuild(ctx, nb, journal, store)
	}
	cleanup := func() { _ = db.Close() }
	return store, journal, cleanup, nil
}

// quotaCutoff returns the earliest updated_at a pending journal entry
// can have and still reserve quota. It must exceed the longest
// presigned-upload window (2× the configured TTL, with a floor of
// resources.ReservationTTL) so an in-flight direct upload never loses
// its reservation to the age cutoff.
func (s *Server) quotaCutoff() time.Time {
	age := resources.ReservationTTL
	if s.cfg.S3PresignTTL != "" {
		if d, err := time.ParseDuration(s.cfg.S3PresignTTL); err == nil && d > 0 && 2*d > age {
			age = 2 * d
		}
	}
	return time.Now().Add(-age)
}

// fitsQuota reports ErrQuotaExceeded when size more bytes would pass
// the notebook quota (committed bytes + in-flight reservations). A
// storage error is logged and treated as "fits": quota is best-effort
// under DB trouble, availability wins. Callers must hold uploadMu when
// the answer feeds a reservation.
func (s *Server) fitsQuota(ctx context.Context, journal *resources.Journal, size int64) error {
	if s.cfg.QuotaBytes <= 0 {
		return nil
	}
	used, reserved, err := journal.QuotaSnapshot(ctx, s.quotaCutoff())
	if err != nil {
		s.log.Warn("quota check failed", "err", err)
		return nil
	}
	if used+reserved+size > s.cfg.QuotaBytes {
		return fmt.Errorf("%w: %d of %d bytes used", ErrQuotaExceeded, used+reserved, s.cfg.QuotaBytes)
	}
	return nil
}

// reserveQuota atomically checks both the per-notebook and global
// quotas and journals a pending reservation of checkSize. The mutex
// makes check+Begin one reservation window across every upload path
// for every notebook — not just this one — so two racing requests,
// even against different notebooks, can never both pass the same
// free-space check against the global ceiling. Returns
// ErrQuotaExceeded when it does not fit; the entry ID is valid only on
// success.
func (s *Server) reserveQuota(ctx context.Context, journal *resources.Journal, filename, mime string, checkSize int64) (string, error) {
	if s.cfg.QuotaBytes <= 0 && s.cfg.GlobalQuotaBytes <= 0 {
		return journal.Begin(filename, checkSize, mime)
	}
	s.uploadMu.Lock()
	defer s.uploadMu.Unlock()
	if err := s.fitsQuota(ctx, journal, checkSize); err != nil {
		return "", err
	}
	if err := s.fitsGlobalQuota(ctx, checkSize); err != nil {
		return "", err
	}
	return journal.Begin(filename, checkSize, mime)
}

// ErrQuotaExceeded is returned by reserveQuota when the upload would
// not fit a notebook's own quota or the global one; the HTTP layer
// maps it to 507.
var ErrQuotaExceeded = errors.New("quota exceeded")

// fitsGlobalQuota reports ErrQuotaExceeded when size more bytes would
// pass NOTEROOT_GLOBAL_QUOTA_BYTES: committed + reserved bytes summed
// across every notebook's own resource journal, on top of (not
// instead of) each notebook's individual QuotaBytes. Same best-effort
// posture as fitsQuota: a storage error is logged and treated as
// "fits" rather than failing the request. Callers must hold uploadMu
// when the answer feeds a reservation.
func (s *Server) fitsGlobalQuota(ctx context.Context, size int64) error {
	if s.cfg.GlobalQuotaBytes <= 0 {
		return nil
	}
	used, reserved := s.globalUsedAndReserved(ctx)
	if used+reserved+size > s.cfg.GlobalQuotaBytes {
		return fmt.Errorf("%w: %d of %d bytes used globally", ErrQuotaExceeded, used+reserved, s.cfg.GlobalQuotaBytes)
	}
	return nil
}

// globalUsedAndReserved sums committed and in-flight resource bytes
// across every notebook's own journal — the basis for the global
// disk budget. A notebook whose state DB cannot be opened right now
// is skipped and logged rather than failing the caller: availability
// wins over precise accounting, same as fitsQuota degrades under DB
// trouble. Each notebook's journal is opened and closed fresh, even
// the caller's own notebook (already open elsewhere in the request):
// that's a redundant but harmless extra connection, and far simpler
// than threading the caller's already-open journal through here.
func (s *Server) globalUsedAndReserved(ctx context.Context) (used, reserved int64) {
	cutoff := s.quotaCutoff()
	for _, nb := range s.reg.List() {
		db, _, err := state.OpenFor(ctx, nb.Layout.StateDB(), nb.Layout.Vault())
		if err != nil {
			s.log.Warn("global quota: state open failed", "notebook", nb.Manifest.Slug, "err", err)
			continue
		}
		u, r, err := resources.NewJournal(db.DB).QuotaSnapshot(ctx, cutoff)
		_ = db.Close()
		if err != nil {
			s.log.Warn("global quota: snapshot failed", "notebook", nb.Manifest.Slug, "err", err)
			continue
		}
		used += u
		reserved += r
	}
	return used, reserved
}

// uploadResource handles POST /n/{slug}/resources.
//
// Two request shapes are accepted:
//   - multipart/form-data with a "file" field (browser drag-and-drop).
//   - raw body with an X-Filename query parameter (scripts, curl).
//
// The flow is: policy → journal.Begin → store.Put → journal.Commit.
// Any failure aborts the journal entry and returns a structured error.
func (s *Server) uploadResource(w http.ResponseWriter, r *http.Request) {
	s.extendUploadDeadline(w)

	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	policy := s.resourcePolicy()
	store, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	var (
		src      io.Reader
		filename string
		size     int64
		mime     string
	)

	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/form-data") {
		// Cap the multipart read at MaxSize+1 so an oversized file is
		// rejected before buffering it all.
		maxSize := policy.MaxSize
		if maxSize <= 0 {
			maxSize = resources.DefaultMaxSize
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxSize+1)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad multipart: " + err.Error()})
			return
		}
		file, header, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file field"})
			return
		}
		defer func() { _ = file.Close() }()
		filename = header.Filename
		size = header.Size
		mime = header.Header.Get("Content-Type")
		if mime == "" || mime == "application/octet-stream" {
			mime = resources.SniffMIME(filename)
		}
		src = file
	} else {
		// Raw body upload: filename from query, size from Content-Length.
		filename = r.URL.Query().Get("filename")
		if filename == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing filename"})
			return
		}
		size = r.ContentLength
		mime = r.Header.Get("Content-Type")
		// The client sends file.type verbatim, which browsers leave ""
		// (not "application/octet-stream") when they don't recognize an
		// extension — but app.js's uploadResource() substitutes
		// "application/octet-stream" client-side for that empty case,
		// so both must fall back to sniffing by extension here, same as
		// the multipart branch above, or audio/video files land with no
		// MIME a player (or the image lightbox) can recognize.
		if mime == "" || mime == "application/octet-stream" {
			mime = resources.SniffMIME(filename)
		}
		maxSize := policy.MaxSize
		if maxSize <= 0 {
			maxSize = resources.DefaultMaxSize
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxSize+1)
		src = r.Body
	}

	// Policy check.
	sanitizedName, err := policy.Validate(filename, size, mime)
	if err != nil {
		writeJSON(w, policyErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}
	// Audio must be an allowlisted type whose bytes are that container
	// (#94). Peeked before any journal row or blob exists.
	if base, ok := resources.BaseMIME(mime); ok && strings.HasPrefix(base, "audio/") {
		br := bufio.NewReaderSize(src, 4096)
		head, _ := br.Peek(resources.AudioHeadLen)
		if err := resources.CheckAudio(mime, head); err != nil {
			writeJSON(w, policyErrorStatus(err), map[string]string{"error": err.Error()})
			return
		}
		src = br
	}

	// Quota check + journal begin as one atomic reservation. An unknown
	// size (chunked upload, Content-Length -1) is charged at the policy
	// maximum so it cannot slip past; Commit records the real stored
	// size below.
	checkSize := size
	if checkSize < 0 {
		checkSize = policy.MaxSize
		if checkSize <= 0 {
			checkSize = resources.DefaultMaxSize
		}
	}
	entryID, err := s.reserveQuota(r.Context(), journal, sanitizedName, mime, checkSize)
	if err != nil {
		if errors.Is(err, ErrQuotaExceeded) {
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "journal begin failed"})
		return
	}

	// Store the blob.
	sha, storedSize, created, err := store.Put(src)
	if err != nil {
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", journal.Abort(entryID), "entry", entryID)
		s.serverError(w, r, storeErrorStatus(err), "store failed", err, "notebook", nb.Manifest.Slug)
		return
	}

	// Verify size matches what policy allowed (guards against a lying
	// Content-Length that snuck past MaxBytesReader).
	if size > 0 && storedSize != size {
		if created {
			s.undo(r.Context(), r.PathValue("slug"), "blob delete", store.Delete(sha), "sha", sha)
		}
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", journal.Abort(entryID), "entry", entryID)
		writeJSON(w, http.StatusBadRequest, map[string]string{
			"error": fmt.Sprintf("size mismatch: declared %d, stored %d", size, storedSize),
		})
		return
	}

	// Corruption check (#114): the client may already have computed a
	// sha256 of the file locally (app.js's presignUpload() does this to
	// probe for dedup/S3 even when the eventual upload is a direct
	// server-side one) and declares it here. store.Put's sha is derived
	// from the bytes actually received, so comparing the two catches a
	// transfer mangled in flight that a size check alone would miss.
	// Only delete the just-written blob (created) — never a dedup hit,
	// which is unrelated pre-existing content that happens to share the
	// (wrong) hash the corrupted bytes landed on.
	if want := strings.ToLower(r.Header.Get("X-Content-SHA256")); want != "" && want != sha {
		if created {
			s.undo(r.Context(), r.PathValue("slug"), "blob delete", store.Delete(sha), "sha", sha)
		}
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", journal.Abort(entryID), "entry", entryID)
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{
			"error": "upload corrupted in transit: checksum mismatch, please retry",
		})
		return
	}

	// Journal commit. Record the real stored size first — the
	// reservation may have been charged at the policy maximum when the
	// declared size was unknown.
	if storedSize != checkSize {
		if err := journal.SetSize(entryID, storedSize); err != nil {
			s.log.Warn("journal size update failed", "notebook", nb.Manifest.Slug, "entry", entryID, "err", err)
		}
	}
	if err := journal.Commit(entryID, sha); err != nil {
		// The blob is stored; commit failure is a DB issue, not a user error.
		s.log.Error("journal commit failed", "notebook", nb.Manifest.Slug, "sha", sha, "err", err)
	}

	s.emit(r, nb, "resource.upload", sanitizedName, map[string]any{"sha": sha, "size": storedSize, "created": created})
	writeJSON(w, http.StatusCreated, map[string]any{
		"id":       entryID,
		"sha":      sha,
		"filename": sanitizedName,
		"size":     storedSize,
		"mime":     mime,
		"created":  created, // false = dedup hit, already present
	})
}

// resourceMaterializeLimit caps how large a blob may be to materialize
// for Range serving. Uploads are ≤50 MiB (DefaultPolicy), so normal
// traffic never falls back to whole-body streaming.
const resourceMaterializeLimit = 100 << 20

// getResource serves GET /n/{slug}/resources/{sha}.
//
// The blob is spooled to a temp file and handed to http.ServeContent so
// Range/If-Range requests get 206 responses — HTML5 media players need
// seeking. Content is immutable (content-addressed), so ETag+immutable
// caching stays correct regardless of Range handling.
func (s *Server) getResource(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	sha := strings.ToLower(r.PathValue("sha"))
	store, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	rc, err := store.Get(sha)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		if errors.Is(err, crypt.ErrLocked) {
			writeEncryptionLocked(w)
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "read failed"})
		return
	}
	defer func() { _ = rc.Close() }()

	// Look up the recorded MIME from the journal's committed entries. A
	// direct lookup, not List: List is capped, and a blob outside the
	// newest rows would be served as octet-stream (+nosniff), which the
	// browser will neither draw as an image nor play as audio.
	mime := "application/octet-stream"
	if m, err := journal.MIMEBySHA(sha); err == nil && m[sha] != "" {
		mime = m[sha]
	}

	size, _ := store.Size(sha)
	// The MIME is client- or remote-chosen: only a short allowlist of
	// passive types is rendered inline, anything else (svg, html, xml,
	// script, unknown) is a download, and the sandbox CSP keeps even an
	// inline document from running script same-origin.
	served, inline := resources.InlineSafe(mime)
	w.Header().Set("Content-Type", served)
	w.Header().Set("ETag", `"`+sha+`"`)
	w.Header().Set("Cache-Control", s.resourceCacheControl(r, nb, "private, max-age=31536000, immutable"))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	// Chromium's PDF viewer refuses a sandboxed document, so a PDF is
	// the one inline type served without the sandbox CSP (nosniff stays).
	if served != "application/pdf" {
		w.Header().Set("Content-Security-Policy", "sandbox")
	}
	if !inline {
		name := ""
		if e, err := journal.NameBySHA(sha); err == nil {
			name = e
		}
		w.Header().Set("Content-Disposition", contentDispositionAttachment(name, sha))
	}

	if size >= 0 && size <= resourceMaterializeLimit && nb.Manifest.Encrypted() {
		// Plaintext of an encrypted notebook stays in memory: no temp file.
		if data, rerr := io.ReadAll(rc); rerr == nil {
			http.ServeContent(w, r, sha, time.Time{}, bytes.NewReader(data))
			return
		}
	} else if size >= 0 && size <= resourceMaterializeLimit {
		if tmp, terr := os.CreateTemp("", "nr-resource-*"); terr == nil {
			defer func() { _ = tmp.Close(); _ = os.Remove(tmp.Name()) }()
			if _, cerr := io.Copy(tmp, rc); cerr == nil {
				_, _ = tmp.Seek(0, io.SeekStart)
				// Handles Range → 206, If-None-Match → 304, Content-Length.
				http.ServeContent(w, r, sha, time.Time{}, tmp)
				return
			}
		}
	}
	// Fallback: oversized blob or temp-file trouble — stream whole.
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

// listResources serves GET /n/{slug}/resources — recent uploads.
func (s *Server) listResources(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	_, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	stateFilter := r.URL.Query().Get("state")
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	entries, err := journal.List(stateFilter, limit)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "list failed"})
		return
	}
	if entries == nil {
		entries = []resources.JournalEntry{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"resources": entries})
}

// resourceStats serves GET /n/{slug}/resources/stats.
func (s *Server) resourceStats(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	_, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	counts, err := journal.CountByState()
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "stats failed"})
		return
	}
	used, reserved, err := journal.QuotaSnapshot(r.Context(), s.quotaCutoff())
	if err != nil {
		s.log.Warn("stats: quota snapshot failed", "notebook", nb.Manifest.Slug, "err", err)
	}
	backend := "local"
	if s.cfg.S3Enabled() && !s.attachmentsLocal(nb) {
		backend = "s3"
	}
	var globalUsed, globalReserved int64
	if s.cfg.GlobalQuotaBytes > 0 {
		globalUsed, globalReserved = s.globalUsedAndReserved(r.Context())
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"backend":             backend,
		"journal":             counts,
		"usedBytes":           used,
		"reservedBytes":       reserved,
		"quotaBytes":          s.cfg.QuotaBytes,
		"globalUsedBytes":     globalUsed,
		"globalReservedBytes": globalReserved,
		"globalQuotaBytes":    s.cfg.GlobalQuotaBytes,
	})
}

// deleteResource serves DELETE /n/{slug}/resources/{sha}.
func (s *Server) deleteResource(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	sha := strings.ToLower(r.PathValue("sha"))
	store, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	if !store.Has(sha) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if err := store.Delete(sha); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "delete failed"})
		return
	}
	// Soft-mark in the journal so the audit trail is preserved.
	s.undo(r.Context(), r.PathValue("slug"), "journal mark deleted", journal.MarkDeleted(sha), "sha", sha)
	s.emit(r, nb, "resource.delete", sha, nil)
	writeJSON(w, http.StatusOK, map[string]string{"deleted": sha})
}

// errAudioUnreadable marks a store read failure while vetting audio: not
// a verdict on the bytes, so callers must not delete anything.
var errAudioUnreadable = errors.New("audio unreadable")

// checkStoredAudio applies resources.CheckAudio to the first bytes of a
// blob already in the store. Non-audio types return nil without a read.
func checkStoredAudio(store confirmStore, mime, sha string) error {
	if base, ok := resources.BaseMIME(mime); !ok || !strings.HasPrefix(base, "audio/") {
		return nil
	}
	rc, err := store.Get(sha)
	if err != nil {
		return fmt.Errorf("%w: %v", errAudioUnreadable, err)
	}
	defer func() { _ = rc.Close() }()
	head := make([]byte, resources.AudioHeadLen)
	n, _ := io.ReadFull(rc, head)
	return resources.CheckAudio(mime, head[:n])
}

type confirmStore interface {
	Get(sha string) (io.ReadCloser, error)
	Delete(sha string) error
}

type confirmJournal interface {
	Get(id string) (resources.JournalEntry, error)
	MIMEBySHA(shas ...string) (map[string]string, error)
	Abort(id string) error
}

// vetConfirmedAudio checks the first bytes of a direct-to-S3 audio object
// before its entry is committed (#94). It returns (0, nil) to proceed.
// Only a real magic-number mismatch deletes the object, and only when no
// committed entry owns it; an ownership lookup error counts as owned.
// Any read failure (journal or store) is a 503 that destroys nothing.
func (s *Server) vetConfirmedAudio(ctx context.Context, slug string, store confirmStore, journal confirmJournal, entryID, sha string) (int, error) {
	entry, err := journal.Get(entryID)
	if errors.Is(err, resources.ErrEntryNotFound) {
		return 0, nil // Commit reports the missing entry
	}
	if err != nil {
		s.log.Warn("confirm: journal read failed", "notebook", slug, "entry", entryID, "err", err)
		return http.StatusServiceUnavailable, errors.New("upload check unavailable, retry")
	}
	herr := checkStoredAudio(store, entry.MIME, sha)
	if herr == nil {
		return 0, nil
	}
	if errors.Is(herr, errAudioUnreadable) {
		s.log.Warn("confirm: stored audio unreadable", "notebook", slug, "sha", sha, "err", herr)
		return http.StatusServiceUnavailable, errors.New("upload check unavailable, retry")
	}
	// Delete the object only when no committed entry owns it: a hostile
	// confirm must not remove somebody else's blob, and when ownership
	// cannot be established the blob is treated as owned.
	owned, oerr := journal.MIMEBySHA(sha)
	if oerr != nil {
		s.log.Warn("confirm: ownership lookup failed, keeping blob", "notebook", slug, "sha", sha, "err", oerr)
	} else if owned[sha] == "" {
		s.undo(ctx, slug, "blob delete", store.Delete(sha), "sha", sha)
	}
	s.undo(ctx, slug, "journal abort", journal.Abort(entryID), "entry", entryID)
	return policyErrorStatus(herr), herr
}

// presignUpload serves POST /n/{slug}/resources/presign.
//
// Body: {"sha":"<sha256>","size":123,"filename":"x.png","mime":"image/png"}
// Returns a presigned S3 PUT URL so the client can upload directly to
// object storage, bypassing the app server. When object storage is not
// configured, returns {"direct":true} so the client falls back to the
// normal server-side upload endpoint.
//
// Flow:
//  1. Client computes sha256 of the file.
//  2. Client POSTs here with {sha, size, filename, mime}.
//  3. Server validates policy + dedup check.
//  4. If blob exists → {"exists":true,"sha":...} (client skips upload).
//  5. If S3 configured → {"uploadURL":...,"sha":...,"entryID":...}.
//  6. If no S3 → {"direct":true} (client uses POST /resources instead).
//  7. After direct upload, client POSTs /resources/confirm {entryID, sha}.
func (s *Server) presignUpload(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}

	var req struct {
		SHA      string `json:"sha"`
		Size     int64  `json:"size"`
		Filename string `json:"filename"`
		MIME     string `json:"mime"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad JSON: " + err.Error()})
		return
	}
	if req.SHA == "" || req.Filename == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "sha and filename required"})
		return
	}
	// The sha becomes the object key in presigned URLs — reject anything
	// that is not a content hash before it can influence a key.
	if !resources.ValidSHA(req.SHA) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sha: must be 64 lowercase hex chars"})
		return
	}

	policy := s.resourcePolicy()
	_, err := policy.Validate(req.Filename, req.Size, req.MIME)
	if err != nil {
		writeJSON(w, policyErrorStatus(err), map[string]string{"error": err.Error()})
		return
	}

	store, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	// Early, read-only quota check: an upload that cannot fit is refused
	// on every backend, before dedup. No journal row yet.
	checkSize := req.Size
	if checkSize < 0 {
		checkSize = policy.MaxSize
		if checkSize <= 0 {
			checkSize = resources.DefaultMaxSize
		}
	}
	if err := s.fitsQuota(r.Context(), journal, checkSize); err != nil {
		writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": err.Error()})
		return
	}
	if err := s.fitsGlobalQuota(r.Context(), checkSize); err != nil {
		writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": err.Error()})
		return
	}

	// Dedup: blob already present → nothing new to store, so no
	// reservation and no journal row.
	if store.Has(req.SHA) {
		writeJSON(w, http.StatusOK, map[string]any{"exists": true, "sha": req.SHA})
		return
	}

	// Non-S3 store: client must use the server-side upload endpoint,
	// which does its own quota reservation.
	s3Store, isS3 := store.(*resources.S3Store)
	if !isS3 {
		writeJSON(w, http.StatusOK, map[string]any{"direct": true})
		return
	}

	// A new blob headed for S3: re-check and journal as one atomic
	// reservation (the early check above is advisory; concurrent
	// requests are serialized here). The pending row holds the quota
	// until confirm or until it ages out of the reservation window.
	entryID, err := s.reserveQuota(r.Context(), journal, req.Filename, req.MIME, checkSize)
	if err != nil {
		if errors.Is(err, ErrQuotaExceeded) {
			writeJSON(w, http.StatusInsufficientStorage, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "journal begin failed"})
		return
	}

	ttl := 15 * time.Minute
	if s.cfg.S3PresignTTL != "" {
		if d, err := time.ParseDuration(s.cfg.S3PresignTTL); err == nil && d > 0 {
			ttl = d
		}
	}

	uploadURL, err := s3Store.Presign(http.MethodPut, req.SHA, ttl)
	if err != nil {
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", journal.Abort(entryID), "entry", entryID)
		s.serverError(w, r, http.StatusInternalServerError, "presign failed", err, "notebook", nb.Manifest.Slug)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"direct":    false,
		"uploadURL": uploadURL,
		"sha":       req.SHA,
		"entryID":   entryID,
		"expiresIn": int(ttl.Seconds()),
	})
}

// confirmUpload serves POST /n/{slug}/resources/confirm.
//
// Body: {"entryID":"...","sha":"..."} — called by the client after it
// finishes a direct-to-S3 upload. The server verifies the blob exists
// and commits the journal entry.
func (s *Server) confirmUpload(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	var req struct {
		EntryID string `json:"entryID"`
		SHA     string `json:"sha"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&req); err != nil || req.EntryID == "" || req.SHA == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "entryID and sha required"})
		return
	}
	if !resources.ValidSHA(req.SHA) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sha: must be 64 lowercase hex chars"})
		return
	}

	store, journal, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	if !store.Has(req.SHA) {
		s.undo(r.Context(), r.PathValue("slug"), "journal abort", journal.Abort(req.EntryID), "entry", req.EntryID)
		writeJSON(w, http.StatusConflict, map[string]string{"error": "blob not found in store"})
		return
	}
	// Direct-to-S3 audio never passed through this server: check the
	// first bytes now, before the entry is committed (#94).
	if code, herr := s.vetConfirmedAudio(r.Context(), r.PathValue("slug"), store, journal, req.EntryID, req.SHA); herr != nil {
		writeJSON(w, code, map[string]string{"error": herr.Error()})
		return
	}
	if err := journal.Commit(req.EntryID, req.SHA); err != nil {
		writeJSON(w, http.StatusConflict, map[string]string{"error": err.Error()})
		return
	}
	s.emit(r, nb, "resource.upload", "", map[string]any{"sha": req.SHA})
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "sha": req.SHA})
}

// presignRead serves GET /n/{slug}/resources/{sha}/presign-read — returns
// a presigned GET URL for direct browser download from object storage.
// Falls back to {"direct":true} for local stores.
func (s *Server) presignRead(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	sha := strings.ToLower(r.PathValue("sha"))

	store, _, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	if !store.Has(sha) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}

	s3Store, isS3 := store.(*resources.S3Store)
	if !isS3 {
		writeJSON(w, http.StatusOK, map[string]any{"direct": true, "url": "/n/" + nb.Manifest.Slug + "/resources/" + sha})
		return
	}

	ttl := 15 * time.Minute
	if s.cfg.S3PresignTTL != "" {
		if d, err := time.ParseDuration(s.cfg.S3PresignTTL); err == nil && d > 0 {
			ttl = d
		}
	}
	readURL, err := s3Store.Presign(http.MethodGet, sha, ttl)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "presign failed"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"direct":    false,
		"url":       readURL,
		"expiresIn": int(ttl.Seconds()),
	})
}

// verifyResource serves GET /n/{slug}/resources/{sha}/verify — recomputes
// the blob's sha256 by streaming it from the store and compares it to the
// requested sha (which is also the content key), so a bit-rotted or
// truncated blob is caught even though Has/Size alone would not notice.
//
// Response (200):
//
//	{"sha":"...", "status":"ok"|"missing"|"corrupted", "size":1234}
//
// size is the number of bytes actually read; for "missing" it is 0, and
// for "corrupted" it is however many bytes were there (which may differ
// from what the journal recorded).
func (s *Server) verifyResource(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	sha := strings.ToLower(r.PathValue("sha"))
	if !resources.ValidSHA(sha) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sha"})
		return
	}
	store, _, cleanup, err := s.openResources(r.Context(), nb)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "resources unavailable"})
		return
	}
	defer cleanup()

	rc, err := store.Get(sha)
	if err != nil {
		if errors.Is(err, resources.ErrNotFound) {
			writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "status": "missing", "size": 0})
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "read failed"})
		return
	}
	defer func() { _ = rc.Close() }()

	h := sha256.New()
	n, err := io.Copy(h, rc)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "read failed"})
		return
	}
	status := "ok"
	if hex.EncodeToString(h.Sum(nil)) != sha {
		status = "corrupted"
	}
	writeJSON(w, http.StatusOK, map[string]any{"sha": sha, "status": status, "size": n})
}

// listResourceRefs serves GET /n/{slug}/resources/{sha}/refs.
//
// Scans all markdown files in the notebook vault for any occurrence of
// the given SHA and returns their vault-relative paths. The scan is
// bounded by a 3-second context timeout and capped at 2000 files to
// avoid blocking under very large vaults. Refs are lazily loaded by the
// Attachments settings page.
func (s *Server) listResourceRefs(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	sha := strings.ToLower(r.PathValue("sha"))
	if !resources.ValidSHA(sha) {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid sha"})
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	v := vault.Open(nb.Layout.Vault())
	hider := s.lazyReadHider(r, nb, v)
	defer hider.close()
	needle := []byte(sha)
	var refs []string
	scanned := 0
	const maxFiles = 2000

	_ = v.WalkNotes(func(rel string) error {
		if ctx.Err() != nil {
			return nil
		}
		if scanned >= maxFiles {
			return filepath.SkipAll
		}
		scanned++
		data, rerr := v.ReadNote(rel)
		if errors.Is(rerr, crypt.ErrLocked) {
			return rerr
		}
		if rerr != nil {
			return nil
		}
		if bytes.Contains(data, needle) && !hider.hide(rel) {
			refs = append(refs, rel)
		}
		return nil
	})

	if refs == nil {
		refs = []string{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"refs": refs})
}

// contentDispositionAttachment builds the download header for a stored
// attachment: the sanitised original name as a quoted ASCII filename plus
// an RFC 5987 filename*, or the sha when the journal has no name.
func contentDispositionAttachment(name, sha string) string {
	name = resources.SanitizeName(name, 0)
	if name == "" {
		return `attachment; filename="` + sha + `"`
	}
	var q, ext strings.Builder
	for _, r := range name {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			q.WriteByte('_')
		} else {
			q.WriteRune(r)
		}
	}
	for _, c := range []byte(name) {
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
			strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			ext.WriteByte(c)
		} else {
			fmt.Fprintf(&ext, "%%%02X", c)
		}
	}
	return `attachment; filename="` + q.String() + `"; filename*=UTF-8''` + ext.String()
}
