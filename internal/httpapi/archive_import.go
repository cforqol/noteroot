package httpapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"noteroot/internal/archiveimport"
	"noteroot/internal/frontmatter"
	"noteroot/internal/git"
	rlog "noteroot/internal/log"
	"noteroot/internal/notebooks"
	"noteroot/internal/resources"
	"noteroot/internal/vault"
)

// Limits for importing a foreign archive (#140). The upload is spooled to
// disk, so the cap is on disk, not RAM; notes are capped at what the vault
// can read back and attachments at the resource policy's maximum.
const (
	maxForeignArchiveUpload = 2 << 30
	maxForeignNoteSize      = vault.MaxReadBytes
)

// archiveNoteResult is one note's outcome in the foreign-archive import.
type archiveNoteResult struct {
	Source      string   `json:"source"`
	Path        string   `json:"path"`
	Status      string   `json:"status"` // "created"|"error"
	Message     string   `json:"message,omitempty"`
	Attachments int      `json:"attachments"`
	Skipped     []string `json:"skippedRefs,omitempty"`
}

type archiveImportSummary struct {
	Notes       int `json:"notes"`
	Attachments int `json:"attachments"`
	SkippedRefs int `json:"skippedRefs"`
	Errors      int `json:"errors"`
}

// importForeignArchive handles POST /n/{slug}/import/archive: it accepts a
// zip, tar or tar.gz of notes written by some other application
// (multipart "file" or raw body; optional ?dest=<folder>, ?dry_run=true).
// Every note becomes a note under dest, attachments found in the archive
// (in a resource folder of any name) are uploaded through the resource
// pipeline and the note links rewritten; an unresolvable link is skipped
// and left as written. The archive is fully extracted and validated into a
// scratch directory before the vault is touched, so a bad archive writes
// nothing.
func (s *Server) importForeignArchive(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	reqID := requestIDFrom(r.Context())
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	dryRun := r.URL.Query().Get("dry_run") == "true"
	dest := strings.Trim(strings.TrimSpace(r.URL.Query().Get("dest")), "/")
	if dest != "" {
		clean, err := vault.Rel(dest)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid destination folder"})
			return
		}
		dest = clean
	}
	gate, gok := s.importGateFor(w, r, slug)
	if !gok {
		return
	}
	s.log.Info("import archive: start", "notebook", slug, "dest", dest, "dry_run", dryRun, "request_id", reqID)

	scratch, err := s.importStaging(nb)
	if errors.Is(err, errNoSecureTemp) {
		s.log.Warn("import archive: no memory-backed temp dir for an encrypted notebook", "notebook", slug, "request_id", reqID)
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "importing into an encrypted notebook needs a memory-backed temporary directory on the server"})
		return
	}
	if err != nil {
		s.log.Error("import archive: scratch dir failed", "notebook", slug, "err", err, "request_id", reqID)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "import unavailable"})
		return
	}
	defer func() { _ = os.RemoveAll(scratch) }()

	srcPath := filepath.Join(scratch, "upload")
	name, status, msg := s.spoolArchive(w, r, srcPath)
	if status != 0 {
		writeJSON(w, status, map[string]string{"error": msg})
		return
	}
	root := filepath.Join(scratch, "x")
	if err := os.Mkdir(root, 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "import unavailable"})
		return
	}

	format, res, err := archiveimport.Extract(srcPath, name, root, archiveimport.Limits{
		MaxEntrySize: s.resourcePolicy().MaxSize,
	}, s.log)
	if err != nil {
		code := http.StatusBadRequest
		switch {
		case errors.Is(err, archiveimport.ErrUnsupported):
			code = http.StatusUnsupportedMediaType
		case errors.Is(err, archiveimport.ErrTooLarge), errors.Is(err, archiveimport.ErrTooMany):
			code = http.StatusRequestEntityTooLarge
		}
		s.log.Warn("import archive: rejected", "notebook", slug, "err", err, "status", code, "request_id", reqID)
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	s.log.Debug("import archive: extracted", "notebook", slug, "format", format,
		"files", len(res.Files), "ignored", res.Ignored, "request_id", reqID)

	imp := &foreignImport{s: s, r: r, nb: nb, root: root, dryRun: dryRun, gate: gate, index: archiveimport.NewIndex(res.Files),
		v: vault.Open(nb.Layout.Vault()), taken: map[string]bool{}, shas: map[string]string{}, bad: map[string]string{}}
	defer imp.close()
	if !dryRun {
		wv, err := s.vaultForWrite(r.Context(), nb)
		if err != nil {
			s.vaultError(w, r, err)
			return
		}
		imp.v = wv
	}
	imp.loadManifest(res.Files)

	var results []archiveNoteResult
	var sum archiveImportSummary
	for _, member := range res.Files {
		if !archiveimport.IsNoteFile(member) {
			continue
		}
		nr := imp.note(member, dest)
		results = append(results, nr)
		if nr.Status == "created" {
			sum.Notes++
			sum.Attachments += nr.Attachments
			sum.SkippedRefs += len(nr.Skipped)
		} else {
			sum.Errors++
		}
	}
	if len(results) == 0 {
		s.log.Warn("import archive: no notes", "notebook", slug, "format", format, "request_id", reqID)
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "archive contains no notes (.md, .markdown, .txt, .html)"})
		return
	}

	if !dryRun && sum.Notes > 0 {
		s.reindex(r.Context(), nb, imp.v)
		s.markGitDirty(nb, git.Op{Action: "import", Actor: actorFrom(r)})
		s.emit(r, nb, "notebook.import", "", map[string]any{"entries": sum.Notes, "source": "archive", "format": string(format)})
	}
	s.log.Info("import archive: done", "notebook", slug, "format", format, "dry_run", dryRun,
		"notes", sum.Notes, "attachments", sum.Attachments, "links_rewritten", imp.rewrites,
		"skipped_refs", sum.SkippedRefs, "errors", sum.Errors, "request_id", reqID)
	writeJSON(w, http.StatusOK, map[string]any{
		"dryRun": dryRun, "format": format, "notes": results, "summary": sum,
	})
}

// errNoSecureTemp: an encrypted notebook's plaintext may only be staged in
// RAM and the host has no such directory.
var errNoSecureTemp = errors.New("no memory-backed temporary directory")

// staleImportAge is how old a staging directory must be before the next
// import removes it as the leftover of a killed request.
const staleImportAge = 24 * time.Hour

// importStaging makes the scratch directory of one archive import (#303). A
// plain notebook stages in its `.notebook/.import` folder, outside the vault
// and on the same disk as the data; an encrypted notebook only in the
// memory-backed directory of transforms (secureTempDir), so its plaintext
// never reaches disk. The caller removes the returned directory.
func (s *Server) importStaging(nb *notebooks.Notebook) (string, error) {
	base, ok := secureTempDir(nb)
	if !ok {
		return "", errNoSecureTemp
	}
	if base != "" {
		return os.MkdirTemp(base, "noteroot-archive-import-*")
	}
	base = nb.Layout.Import()
	if err := os.MkdirAll(base, 0o700); err != nil {
		return "", err
	}
	if left, err := os.ReadDir(base); err == nil {
		for _, e := range left {
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > staleImportAge {
				_ = os.RemoveAll(filepath.Join(base, e.Name()))
			}
		}
	}
	return os.MkdirTemp(base, "import-*")
}

// spoolArchive copies the upload (multipart "file" or raw body) to dst and
// returns the client's file name when known. status != 0 means an error
// response is due.
func (s *Server) spoolArchive(w http.ResponseWriter, r *http.Request, dst string) (name string, status int, msg string) {
	var src io.Reader
	name = r.URL.Query().Get("name")
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		r.Body = http.MaxBytesReader(w, r.Body, maxForeignArchiveUpload)
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			return "", http.StatusBadRequest, "bad multipart"
		}
		f, hdr, err := r.FormFile("file")
		if err != nil {
			return "", http.StatusBadRequest, "missing file field"
		}
		defer func() { _ = f.Close() }()
		if name == "" {
			name = hdr.Filename
		}
		src = f
	} else {
		src = http.MaxBytesReader(w, r.Body, maxForeignArchiveUpload)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", http.StatusInternalServerError, "import unavailable"
	}
	_, copyErr := io.Copy(out, src)
	closeErr := out.Close()
	if copyErr != nil {
		var tooBig *http.MaxBytesError
		if errors.As(copyErr, &tooBig) {
			return "", http.StatusRequestEntityTooLarge, "archive too large"
		}
		s.log.Warn("import archive: upload read failed", "err", rlog.RedactURLs(copyErr), "request_id", requestIDFrom(r.Context()))
		return "", http.StatusBadRequest, "upload failed"
	}
	if closeErr != nil {
		return "", http.StatusInternalServerError, "import unavailable"
	}
	return name, 0, ""
}

// foreignImport carries the per-request state of one archive import.
type foreignImport struct {
	s      *Server
	r      *http.Request
	nb     *notebooks.Notebook
	v      *vault.Vault
	root   string
	dryRun bool
	index  *archiveimport.Index
	gate   importGate // the paths the request may not write (SEC-14)

	taken map[string]bool   // vault paths claimed by this import
	shas  map[string]string // archive member -> committed sha
	bad   map[string]string // archive member -> why it could not be uploaded

	// manifest is noteroot's own resources.json (sha -> original filename
	// and MIME type) when the archive came from its zip export; empty for
	// archives written by other apps.
	manifest map[string]resourceMeta
	rewrites int

	store   resources.Store
	journal *resources.Journal
	cleanup func()
	openErr error
}

func (f *foreignImport) close() {
	if f.cleanup != nil {
		f.cleanup()
	}
}

func (f *foreignImport) openRes() bool {
	if f.store != nil {
		return true
	}
	if f.openErr != nil {
		return false
	}
	f.store, f.journal, f.cleanup, f.openErr = f.s.openResources(f.r.Context(), f.nb)
	if f.openErr != nil {
		f.store = nil
		return false
	}
	return true
}

// freePath returns a vault path for want that neither exists nor was
// claimed by an earlier note of this import ("a.md" -> "a (2).md").
func (f *foreignImport) freePath(want string) string {
	ext := path.Ext(want)
	stem := strings.TrimSuffix(want, ext)
	for i := 1; ; i++ {
		p := want
		if i > 1 {
			p = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		if f.taken[p] {
			continue
		}
		// Only an existing note (or folder) forces a new name; any other
		// read failure is left for the write to report on this note alone.
		if _, err := f.v.Read(p); err != nil && !errors.Is(err, vault.ErrNotFile) {
			f.taken[p] = true
			return p
		}
	}
}

// note imports one note member and returns its outcome. It never aborts
// the import: every failure is that note's own error entry.
func (f *foreignImport) note(member, dest string) archiveNoteResult {
	s, slug, reqID := f.s, f.r.PathValue("slug"), requestIDFrom(f.r.Context())
	nr := archiveNoteResult{Source: member}
	fail := func(msg string) archiveNoteResult {
		nr.Status, nr.Message = "error", msg
		s.log.Warn("import archive: note failed", "notebook", slug, "member", member, "reason", msg, "request_id", reqID)
		return nr
	}
	rel, err := vault.Rel(archiveimport.NotePath(dest, member))
	if err != nil {
		nr.Path = archiveimport.NotePath(dest, member)
		return fail("invalid path")
	}
	// Where the note would go is decided before the vault is asked for a free
	// name: a locked folder, notebook or note answers the same whether or not
	// the name is taken, so the import is no way to probe or write behind a lock.
	if f.gate.blocked(rel) {
		nr.Path = rel
		return fail(importLockedMessage)
	}
	nr.Path = f.freePath(rel)
	if f.gate.blocked(nr.Path) { // a numbered name can sit behind a lock of its own
		return fail(importLockedMessage)
	}
	raw, err := os.ReadFile(filepath.Join(f.root, filepath.FromSlash(member)))
	if err != nil {
		return fail("read failed")
	}
	text := archiveimport.ToMarkdown(member, raw)
	if archiveimport.IsMarkdown(member) {
		// the other application's tags become noteroot tags (#303); the
		// attachment links below only change the body
		text = archiveimport.ConvertFrontmatter(text)
	}

	text = archiveimport.RewriteRefs(text, func(target string) (string, bool) {
		att, ok := f.index.Resolve(member, target)
		if !ok {
			nr.Skipped = append(nr.Skipped, target)
			s.log.Debug("import archive: link skipped", "notebook", slug, "member", member, "target", target, "reason", "not in archive", "request_id", reqID)
			return "", false
		}
		sha, err := f.attachment(att)
		if err != nil {
			nr.Skipped = append(nr.Skipped, target)
			s.log.Warn("import archive: attachment skipped", "notebook", slug, "member", member, "attachment", att, "reason", err.Error(), "request_id", reqID)
			return "", false
		}
		nr.Attachments++
		f.rewrites++
		s.log.Debug("import archive: link rewritten", "notebook", slug, "member", member,
			"target", target, "attachment", att, "sha", sha, "request_id", reqID)
		return "/n/" + slug + "/resources/" + sha, true
	})

	body := []byte(text)
	if len(body) > maxForeignNoteSize {
		return fail("note too large")
	}
	nr.Status = "created"
	if f.dryRun {
		return nr
	}
	id := frontmatter.NewID()
	if fm := frontmatter.Parse(body); frontmatter.ValidID(fm.ID) {
		id = fm.ID
	} else {
		body = frontmatter.WithID(body, id)
	}
	if _, err := f.v.Write(nr.Path, body, vault.WriteOpts{Actor: actorFrom(f.r)}); err != nil {
		nr.Attachments, nr.Skipped = 0, nil
		return fail(s.importVaultFailure(f.r, slug, "write", nr.Path, err))
	}
	s.upsertIdentity(f.r.Context(), f.nb, nr.Path, id)
	s.log.Debug("import archive: note written", "notebook", slug, "member", s.logPathSlug(slug, member), "path", s.logPathSlug(slug, nr.Path),
		"attachments", nr.Attachments, "skipped_refs", len(nr.Skipped), "request_id", reqID)
	return nr
}

// attachment uploads one archive member through the resource pipeline
// (policy, quota, dedup, journal) once and returns its sha. In a dry run it
// only validates against the policy.
func (f *foreignImport) attachment(member string) (string, error) {
	if sha, ok := f.shas[member]; ok {
		return sha, nil
	}
	if why, ok := f.bad[member]; ok {
		return "", errors.New(why)
	}
	sha, err := f.upload(member)
	if err != nil {
		f.bad[member] = err.Error()
		return "", err
	}
	f.shas[member] = sha
	return sha, nil
}

func (f *foreignImport) upload(member string) (string, error) {
	s, slug := f.s, f.r.PathValue("slug")
	p := filepath.Join(f.root, filepath.FromSlash(member))
	info, err := os.Stat(p)
	if err != nil {
		return "", errors.New("unreadable")
	}
	policy := s.resourcePolicy()
	filename, mimeType := f.attachmentType(member, p)
	name, err := policy.Validate(filename, info.Size(), mimeType)
	if err != nil {
		return "", err
	}
	if err := checkAudioFile(p, mimeType); err != nil {
		return "", err
	}
	reqID := requestIDFrom(f.r.Context())
	if mimeType == "application/octet-stream" {
		s.log.Warn("import archive: attachment type unknown", "notebook", slug, "member", member,
			"filename", name, "mime", mimeType, "hint", "no known extension and unrecognised content", "request_id", reqID)
	}
	s.log.Debug("import archive: attachment stored", "notebook", slug, "member", member,
		"filename", name, "mime", mimeType, "size", info.Size(), "dry_run", f.dryRun, "request_id", reqID)
	if f.dryRun {
		return strings.Repeat("0", 64), nil
	}
	if !f.openRes() {
		return "", errors.New("attachments unavailable")
	}
	file, err := os.Open(p)
	if err != nil {
		return "", errors.New("unreadable")
	}
	defer func() { _ = file.Close() }()
	sha, _, created, err := f.store.Put(io.LimitReader(file, policy.MaxSize+1))
	if err != nil {
		s.log.Error("import archive: store failed", "notebook", slug, "err", rlog.RedactURLs(err), "request_id", requestIDFrom(f.r.Context()))
		return "", errors.New("store failed")
	}
	if !created {
		if m, err := f.journal.MIMEBySHA(sha); err == nil && m[sha] != "" {
			return sha, nil // deduplicated against an already committed blob
		}
	}
	id, err := s.reserveQuota(f.r.Context(), f.journal, name, mimeType, info.Size())
	if err != nil {
		if created {
			s.undo(f.r.Context(), slug, "blob delete", f.store.Delete(sha), "sha", sha)
		}
		if errors.Is(err, ErrQuotaExceeded) {
			return "", errors.New("quota exceeded")
		}
		return "", errors.New("journal begin failed")
	}
	if err := f.journal.Commit(id, sha); err != nil {
		s.log.Error("import archive: journal commit failed", "notebook", slug, "sha", sha, "err", err)
	}
	return sha, nil
}

// checkAudioFile applies resources.CheckAudio to the first bytes of a
// staged archive member (#94). Non-audio types return nil without a read.
func checkAudioFile(path, mimeType string) error {
	if base, ok := resources.BaseMIME(mimeType); !ok || !strings.HasPrefix(base, "audio/") {
		return nil
	}
	file, err := os.Open(path)
	if err != nil {
		return errors.New("unreadable")
	}
	defer func() { _ = file.Close() }()
	head := make([]byte, resources.AudioHeadLen)
	n, _ := io.ReadFull(file, head)
	return resources.CheckAudio(mimeType, head[:n])
}

const maxArchiveManifest = 8 << 20

// loadManifest reads noteroot's resources.json from the archive root, if
// any. It is only a hint for attachment names and types: a malformed or
// oversized manifest is ignored, never an import error.
func (f *foreignImport) loadManifest(files []string) {
	f.manifest = map[string]resourceMeta{}
	slug, reqID := f.r.PathValue("slug"), requestIDFrom(f.r.Context())
	for _, m := range files {
		if m != resourceManifestName {
			continue
		}
		file, err := os.Open(filepath.Join(f.root, resourceManifestName))
		if err != nil {
			return
		}
		defer func() { _ = file.Close() }()
		var metas []resourceMeta
		if err := json.NewDecoder(io.LimitReader(file, maxArchiveManifest)).Decode(&metas); err != nil {
			f.s.log.Warn("import archive: manifest ignored", "notebook", slug,
				"reason", "unreadable resources.json", "request_id", reqID)
			return
		}
		for _, meta := range metas {
			if shaPattern.MatchString(meta.SHA) {
				f.manifest[meta.SHA] = meta
			}
		}
		f.s.log.Debug("import archive: manifest loaded", "notebook", slug,
			"entries", len(f.manifest), "request_id", reqID)
		return
	}
}

// attachmentType decides the stored filename and MIME type of one archive
// member: the manifest's original name and type when it describes the
// member (an exported blob is named by its sha), else the member's own
// name; the type falls back from the manifest to the extension to the
// file's content, and is application/octet-stream only when none knows it.
func (f *foreignImport) attachmentType(member, diskPath string) (filename, mimeType string) {
	filename = path.Base(member)
	if meta, ok := f.manifest[filename]; ok {
		if meta.Filename != "" && meta.Filename != meta.SHA {
			filename = meta.Filename
		}
		if t, _, err := mime.ParseMediaType(meta.MIME); err == nil && strings.Contains(t, "/") {
			mimeType = t
		}
	}
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = resources.SniffMIME(filename)
	}
	if mimeType == "application/octet-stream" {
		if t := sniffContentType(diskPath); t != "" {
			mimeType = t
		}
	}
	return filename, mimeType
}

// sniffContentType detects the type from the first bytes of the file; ""
// when nothing more specific than a binary stream is recognised.
func sniffContentType(p string) string {
	file, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer func() { _ = file.Close() }()
	head := make([]byte, 512)
	n, _ := io.ReadFull(file, head)
	t, _, err := mime.ParseMediaType(http.DetectContentType(head[:n]))
	if err != nil || t == "application/octet-stream" {
		return ""
	}
	return t
}
