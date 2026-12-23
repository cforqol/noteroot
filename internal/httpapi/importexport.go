package httpapi

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"noteroot/internal/crypt"
	"noteroot/internal/frontmatter"
	"noteroot/internal/git"
	"noteroot/internal/index"
	rlog "noteroot/internal/log"
	"noteroot/internal/markdown"
	"noteroot/internal/notebooks"
	"noteroot/internal/resources"
	"noteroot/internal/vault"
)

// Attachments travel in the archive as resources/<sha> blobs plus a
// resources.json manifest (filename and MIME per blob). The manifest is
// written first so an importer can stream the blobs that follow.
const (
	resourceManifestName = "resources.json"
	resourceDirPrefix    = "resources/"
	historyBundleName    = "history.bundle"
)

// shaPattern matches 64-character lowercase hex strings (SHA-256 digests).
var shaPattern = regexp.MustCompile(`\b[0-9a-f]{64}\b`)

type resourceMeta struct {
	SHA      string `json:"sha"`
	Filename string `json:"filename"`
	MIME     string `json:"mime"`
	Size     int64  `json:"size"`
}

// exportResourcesTo writes the notebook's committed attachments into tw.
// Trouble here is logged and skipped: the notes already written must
// still come out as a valid archive.
func (s *Server) exportResourcesTo(nb *notebooks.Notebook, tw *tar.Writer) {
	slug := nb.Manifest.Slug
	store, journal, cleanup, err := s.openResources(context.Background(), nb)
	if err != nil {
		s.log.Warn("export: resources unavailable", "notebook", slug, "err", err)
		return
	}
	defer cleanup()
	entries, err := journal.List(resources.StateCommitted, 1<<20)
	if err != nil {
		s.log.Warn("export: journal read failed", "notebook", slug, "err", err)
		return
	}
	var metas []resourceMeta
	seen := map[string]bool{}
	for _, e := range entries { // newest first: the newest filename wins
		if e.SHA == "" || seen[e.SHA] || !store.Has(e.SHA) {
			continue
		}
		size, serr := store.Size(e.SHA)
		if serr != nil {
			continue
		}
		seen[e.SHA] = true
		metas = append(metas, resourceMeta{SHA: e.SHA, Filename: e.Filename, MIME: e.MIME, Size: size})
	}
	if len(metas) == 0 {
		return
	}
	mf, _ := json.Marshal(metas)
	if tw.WriteHeader(&tar.Header{Name: resourceManifestName, Mode: 0o644, Size: int64(len(mf))}) != nil {
		return
	}
	if _, err := tw.Write(mf); err != nil {
		return
	}
	for _, m := range metas {
		rc, gerr := store.Get(m.SHA)
		if gerr != nil {
			// Listed in the manifest but unreadable: stop rather than
			// write a short entry that would corrupt the stream.
			s.log.Error("export: blob unreadable", "sha", m.SHA, "err", gerr)
			return
		}
		herr := tw.WriteHeader(&tar.Header{Name: resourceDirPrefix + m.SHA, Mode: 0o644, Size: m.Size})
		if herr == nil {
			_, herr = io.CopyN(tw, rc, m.Size)
		}
		_ = rc.Close()
		if herr != nil {
			s.log.Error("export: blob copy failed", "sha", m.SHA, "err", herr)
			return
		}
	}
}

// noteResourceSHAs returns the set of resource SHAs referenced in content
// that are present as committed blobs in the store. The scan is a simple
// substring search: any 64-char hex run that is a known blob is included.
func noteResourceSHAs(content []byte, store resources.Store, journal *resources.Journal) []resourceMeta {
	matches := shaPattern.FindAll(content, -1)
	if len(matches) == 0 {
		return nil
	}
	var shas []string
	seen := map[string]bool{}
	for _, m := range matches {
		s := string(m)
		if !seen[s] && store.Has(s) {
			seen[s] = true
			shas = append(shas, s)
		}
	}
	if len(shas) == 0 {
		return nil
	}
	mimeMap, err := journal.MIMEBySHA(shas...)
	if err != nil {
		mimeMap = map[string]string{}
	}
	entries, err := journal.List(resources.StateCommitted, 1<<20)
	if err != nil {
		entries = nil
	}
	// Build filename lookup from journal entries (newest filename wins).
	type meta struct{ filename, mime string }
	filenameBySHA := map[string]meta{}
	for _, e := range entries {
		if _, ok := seen[e.SHA]; ok {
			if _, already := filenameBySHA[e.SHA]; !already {
				filenameBySHA[e.SHA] = meta{filename: e.Filename, mime: e.MIME}
			}
		}
	}
	var out []resourceMeta
	for _, sha := range shas {
		size, serr := store.Size(sha)
		if serr != nil {
			continue
		}
		m := filenameBySHA[sha]
		mime := m.mime
		if mime == "" {
			mime = mimeMap[sha]
		}
		filename := m.filename
		if filename == "" {
			filename = sha
		}
		out = append(out, resourceMeta{SHA: sha, Filename: filename, MIME: mime, Size: size})
	}
	return out
}

// maxArchiveComments bounds how many comment notes (#363) one single-note
// archive carries.
var maxArchiveComments = 1000

// linkedCommentPaths lists the comment notes the note at rel links to, by the
// index's resolved links, so a note moved away from its comments still brings
// them along. A comment behind an unopened content lock is left out, and so is every
// comment when the lock state cannot be read. Index
// trouble is logged and answers no comments: the note itself still exports.
func (s *Server) linkedCommentPaths(r *http.Request, nb *notebooks.Notebook, v *vault.Vault, rel string) []string {
	ctx := r.Context()
	slug := nb.Manifest.Slug
	h, err := s.idxc.open(ctx, nb)
	if err != nil {
		s.log.Warn("note export: comments unavailable, index open failed", "notebook", slug, "reason", "index_open")
		return nil
	}
	defer func() { _ = h.Close() }()
	if err := h.Refresh(ctx, v, refreshThrottled); err != nil {
		s.log.Warn("note export: comments unavailable, index refresh failed", "notebook", slug, "reason", "index_refresh")
		return nil
	}
	links, err := h.Index().Outgoing(ctx, rel)
	if err != nil {
		s.log.Warn("note export: comments unavailable, index query failed", "notebook", slug, "reason", "index_query")
		return nil
	}
	ls, lok := s.openLockState(r, slug)
	if !lok {
		// a second, independent open: when it fails no comment is exported
		s.log.Warn("note export: comments unavailable, lock state unreadable", "notebook", slug, "reason", "lock_state")
		return nil
	}
	defer ls.close()
	var out []string
	seen := map[string]bool{rel: true}
	for _, l := range links {
		if !index.IsCommentPath(l.Path) || seen[l.Path] {
			continue
		}
		seen[l.Path] = true
		// an unreadable lock check leaves the comment out
		if blocked, berr := lockBlocked(ls, r, l.Path); berr != nil || blocked {
			continue
		}
		if commentHidden(ctx, ls, r, h.Index(), l.Path) {
			continue // another note that links to it is locked
		}
		if len(out) == maxArchiveComments {
			s.log.Warn("note export: too many comments, the rest are left out", "notebook", slug, "max", maxArchiveComments)
			break
		}
		out = append(out, l.Path)
	}
	sort.Strings(out)
	return out
}

// exportNoteArchive handles GET /n/{slug}/note/export/archive?path=... —
// streams a .tar.gz containing the note's markdown plus any attachment blobs
// it references (same layout as the notebook-level export) and the comment
// notes it links to (#363), so the [[id|text]] links keep their targets when
// the archive is imported elsewhere.
func (s *Server) exportNoteArchive(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	v := vault.Open(nb.Layout.Vault())
	if !s.lockGuard(w, r, slug, path) || !s.commentGuard(w, r, slug, v, path) {
		return
	}

	content, err := v.Read(path)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}

	// Comments are read before the response starts: an unreadable one is
	// logged and skipped like an unreadable attachment.
	type commentEntry struct {
		path    string
		content []byte
	}
	var comments []commentEntry
	for _, cp := range s.linkedCommentPaths(r, nb, v, path) {
		cc, cerr := v.Read(cp)
		if cerr != nil {
			s.log.Warn("note export: comment unreadable", "notebook", slug, "reason", "vault_read")
			continue
		}
		comments = append(comments, commentEntry{cp, cc})
	}

	baseName := strings.TrimSuffix(filepath.Base(path), ".md")
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+safeFilename(baseName)+`.tar.gz"`)
	w.WriteHeader(http.StatusOK)

	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)

	// Write the note itself.
	_ = tw.WriteHeader(&tar.Header{Name: path, Mode: 0o644, Size: int64(len(content))})
	_, _ = tw.Write(content)
	for _, c := range comments {
		if tw.WriteHeader(&tar.Header{Name: c.path, Mode: 0o644, Size: int64(len(c.content))}) == nil {
			_, _ = tw.Write(c.content)
		}
	}

	// Write referenced attachments (best-effort: failures are logged and skipped).
	store, journal, cleanup, resErr := s.openResources(r.Context(), nb)
	if resErr == nil {
		defer cleanup()
		metas := noteResourceSHAs(content, store, journal)
		if len(metas) > 0 {
			mf, _ := json.Marshal(metas)
			if tw.WriteHeader(&tar.Header{Name: resourceManifestName, Mode: 0o644, Size: int64(len(mf))}) == nil {
				_, _ = tw.Write(mf)
			}
			for _, m := range metas {
				rc, gerr := store.Get(m.SHA)
				if gerr != nil {
					s.log.Error("note export: blob unreadable", "sha", m.SHA, "err", gerr)
					continue
				}
				herr := tw.WriteHeader(&tar.Header{Name: resourceDirPrefix + m.SHA, Mode: 0o644, Size: m.Size})
				if herr == nil {
					_, herr = io.CopyN(tw, rc, m.Size)
				}
				_ = rc.Close()
				if herr != nil {
					s.log.Error("note export: blob copy failed", "sha", m.SHA, "err", herr)
				}
			}
		}
	}

	_ = tw.Close()
	_ = gz.Close()
}

// exportSelection handles GET /n/{slug}/export/selection?path=&path=...
// — a sidebar multi-select download. Each path is either a note (exact
// match) or a folder (every note under it, recursively); duplicates and
// overlaps collapse naturally since the result is a vault walk filtered
// by prefix, not a per-path lookup. Streams a .zip (not .tar.gz, unlike
// the other archive exports here) because that is what was asked for —
// double-clickable on every OS without extra tooling. attachments=1
// adds every referenced resource blob at exactly the path its note links
// to (#190: /n/<slug>/resources/<sha> becomes n/<slug>/resources/<sha>,
// a relative link is resolved against the note's folder), plus a
// resources.json manifest with each blob's original filename and MIME
// type that the archive import reads back (#191). Notes are exported
// unchanged.
func (s *Server) exportSelection(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	selected := r.URL.Query()["path"]
	if len(selected) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "at least one path required"})
		return
	}
	includeAttachments := r.URL.Query().Get("attachments") == "1"

	matches := func(notePath string) bool {
		for _, p := range selected {
			if notePath == p || strings.HasPrefix(notePath, p+"/") {
				return true
			}
		}
		return false
	}

	v := vault.Open(nb.Layout.Vault())
	hidden, _, releaseHider := s.readHider(r, nb, v)
	defer releaseHider()
	var notePaths []string
	skipped := 0
	_ = v.WalkNotes(func(rel string) error {
		if !matches(rel) {
			return nil
		}
		// A lock on the note or any ancestor this session hasn't opened
		// excludes it — a bulk download must not be a way to read around a
		// lock the tree already hides the note behind — and so does a
		// comment of a locked note (#363). What was left out is counted.
		if hidden(rel) {
			skipped++
			return nil
		}
		notePaths = append(notePaths, rel)
		return nil
	})
	if len(notePaths) == 0 {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "nothing to export"})
		return
	}
	sort.Strings(notePaths)

	archiveName := safeFilename(nb.Manifest.Slug)
	if len(selected) == 1 {
		archiveName = safeFilename(strings.TrimSuffix(filepath.Base(strings.TrimSuffix(selected[0], "/")), ".md"))
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="`+archiveName+`.zip"`)
	w.Header().Set(exportSkippedHeader, strconv.Itoa(skipped))
	w.WriteHeader(http.StatusOK)

	reqID := requestIDFrom(r.Context())
	s.log.Info("selection export: start", "notebook", slug, "paths", len(selected),
		"notes", len(notePaths), "attachments", includeAttachments, "request_id", reqID)

	zw := zip.NewWriter(w)
	defer func() { _ = zw.Close() }()

	noteSet := map[string]bool{}
	contents := map[string][]byte{}
	for _, rel := range notePaths {
		content, rerr := v.Read(rel)
		if rerr != nil {
			s.log.Warn("selection export: note unreadable", "notebook", slug, "note", rel, "request_id", reqID)
			continue
		}
		f, cerr := zw.Create(rel)
		if cerr != nil {
			continue
		}
		_, _ = f.Write(content)
		noteSet[rel] = true
		contents[rel] = content
	}

	if !includeAttachments {
		s.log.Info("selection export: done", "notebook", slug, "notes", len(noteSet), "resources", 0, "request_id", reqID)
		return
	}
	store, journal, cleanup, rerr := s.openResources(r.Context(), nb)
	if rerr != nil {
		s.log.Warn("selection export: resources unavailable", "notebook", slug, "err", rerr, "request_id", reqID)
		return
	}
	defer cleanup()

	// Each resource is written at exactly the path its note links to
	// (#190), once per distinct path, so links resolve after extraction.
	// resources.json keeps the original filename and MIME for re-import.
	seen := map[string]bool{}
	written := map[string]bool{}
	var metas []resourceMeta
	metaBySHA := map[string]resourceMeta{}
	type entry struct{ sha, path string }
	var entries []entry
	for _, rel := range notePaths {
		content, ok := contents[rel]
		if !ok {
			continue
		}
		known := map[string]bool{}
		for _, m := range noteResourceSHAs(content, store, journal) {
			known[m.SHA] = true
			if !seen[m.SHA] {
				seen[m.SHA] = true
				metas = append(metas, m)
				metaBySHA[m.SHA] = m
			}
		}
		for _, ref := range noteResourceRefs(rel, content, func(sha string) bool { return known[sha] }) {
			switch {
			case ref.Err != nil:
				s.log.Warn("selection export: resource path rejected", "notebook", slug, "note", rel,
					"sha", ref.SHA, "reason", ref.Err.Error(), "request_id", reqID)
			case noteSet[ref.Path]:
				s.log.Warn("selection export: resource path collides with a note", "notebook", slug, "note", rel,
					"sha", ref.SHA, "request_id", reqID)
			case !written[ref.Path]:
				written[ref.Path] = true
				entries = append(entries, entry{ref.SHA, ref.Path})
			}
		}
	}
	if len(metas) == 0 {
		s.log.Info("selection export: done", "notebook", slug, "notes", len(noteSet), "resources", 0, "request_id", reqID)
		return
	}
	if mf, merr := json.Marshal(metas); merr == nil {
		if f, cerr := zw.Create(resourceManifestName); cerr == nil {
			_, _ = f.Write(mf)
		}
	}
	added := 0
	for _, e := range entries {
		rc, gerr := store.Get(e.sha)
		if gerr != nil {
			s.log.Error("selection export: blob unreadable", "notebook", slug, "sha", e.sha, "err", gerr, "request_id", reqID)
			continue
		}
		f, cerr := zw.Create(e.path)
		if cerr == nil {
			_, _ = io.Copy(f, rc)
			added++
			s.log.Debug("selection export: resource added", "notebook", slug, "sha", e.sha, "entry", e.path,
				"filename", metaBySHA[e.sha].Filename, "mime", metaBySHA[e.sha].MIME, "request_id", reqID)
		}
		_ = rc.Close()
	}
	s.log.Info("selection export: done", "notebook", slug, "notes", len(noteSet), "resources", added, "request_id", reqID)
}

// importNoteArchive handles POST /n/{slug}/note/import — accepts a .tar.gz
// produced by exportNoteArchive and writes the note and its attachments.
// Supports dry_run=true. Returns the same importEntry slice as importNotebook.
// Caps on a direct (single-request) import. Variables so tests can lower
// them; the archive is spooled to disk, so these bound disk, not RAM.
var (
	maxImportUpload       int64 = 2 << 30 // request body
	maxNoteArchiveEntries       = 10000   // tar entries read
	maxNoteArchiveBytes   int64 = 1 << 30 // sum of declared entry sizes
	// maxArchiveCommentBytes bounds the comment notes (#363) one archive
	// stages, in total, before anything is written.
	maxArchiveCommentBytes int64 = 16 << 20
)

// stagedNote is a note of a single-note archive waiting for the lock check.
type stagedNote struct {
	path    string
	content []byte
	sha     string
	result  int // index of its entry in results
}

// importableNotes keeps the staged notes the request may write and marks the
// others as locked errors in results. It reports false, with nothing decided,
// when the lock state cannot be opened: the caller answers 503.
func (s *Server) importableNotes(r *http.Request, slug string, staged []*stagedNote, results []importEntry) ([]*stagedNote, bool) {
	ls, lok := s.openLockState(r, slug)
	if !lok {
		return nil, false
	}
	defer ls.close()
	var notes []*stagedNote
	for _, n := range staged {
		if blocked, berr := lockBlocked(ls, r, n.path); berr != nil || blocked {
			results[n.result].Status = "error"
			results[n.result].Message = importLockedMessage
			continue
		}
		notes = append(notes, n)
	}
	return notes, true
}

func (s *Server) importNoteArchive(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	dryRun := r.URL.Query().Get("dry_run") == "true"
	// the locks are read first: without them nothing of the archive is looked at
	if _, gok := s.importGateFor(w, r, nb.Manifest.Slug); !gok {
		return
	}

	var archiveReader io.Reader
	r.Body = http.MaxBytesReader(w, r.Body, maxImportUpload)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad multipart"})
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file field"})
			return
		}
		defer func() { _ = f.Close() }()
		archiveReader = f
	} else {
		archiveReader = r.Body
	}

	gz, err := gzip.NewReader(archiveReader)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": s.archiveFault(r, "not a gzip archive", err)})
		return
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)

	const maxEntrySize = 8 << 20

	var validNote *stagedNote
	var commentNotes []*stagedNote // comment notes (#363) travel beside the note
	var commentBytes int64
	var results []importEntry
	var archiveEntries int
	var archiveBytes int64

	var (
		resStore   resources.Store
		resJournal *resources.Journal
		resOpenErr error
		resCleanup func()
		manifest   = map[string]resourceMeta{}
	)
	defer func() {
		if resCleanup != nil {
			resCleanup()
		}
	}()
	openRes := func() bool {
		if resStore != nil {
			return true
		}
		if resOpenErr != nil {
			return false
		}
		resStore, resJournal, resCleanup, resOpenErr = s.openResources(r.Context(), nb)
		if resOpenErr != nil {
			resStore = nil
			return false
		}
		return true
	}

	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": s.archiveFault(r, "corrupt archive", nextErr)})
			return
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			continue
		}
		archiveEntries++
		archiveBytes += hdr.Size
		if archiveEntries > maxNoteArchiveEntries || archiveBytes > maxNoteArchiveBytes {
			writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "archive too large"})
			return
		}
		rel := filepath.ToSlash(filepath.Clean(hdr.Name))
		if rel == resourceManifestName {
			var metas []resourceMeta
			if json.NewDecoder(io.LimitReader(tr, 8<<20)).Decode(&metas) == nil {
				for _, m := range metas {
					manifest[m.SHA] = m
				}
			}
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if strings.HasPrefix(rel, resourceDirPrefix) {
			results = append(results, s.importResource(r, tr, hdr, rel, dryRun, manifest, openRes, &resStore, &resJournal))
			continue
		}

		entry := importEntry{Path: rel, Size: hdr.Size}
		cleanRel, pathErr := vault.Rel(rel)
		if pathErr != nil || !vault.IsNote(cleanRel) {
			if pathErr != nil {
				entry.Message = fmt.Sprintf("invalid path: %v", pathErr)
			} else {
				entry.Message = "not a note (.md) file"
			}
			entry.Status = "error"
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if hdr.Size > maxEntrySize {
			entry.Status = "error"
			entry.Message = "file too large"
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		isComment := index.IsCommentPath(cleanRel)
		if isComment && (len(commentNotes) >= maxArchiveComments || commentBytes+hdr.Size > maxArchiveCommentBytes) {
			entry.Status = "error"
			entry.Message = "too many comments in the archive"
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		content, readErr := io.ReadAll(io.LimitReader(tr, maxEntrySize+1))
		if readErr != nil {
			entry.Status = "error"
			entry.Message = s.archiveFault(r, "read failed", readErr)
			results = append(results, entry)
			continue
		}
		sum := sha256.Sum256(content)
		entry.SHA = hex.EncodeToString(sum[:])
		entry.Size = int64(len(content))
		if isComment && strings.TrimSuffix(pathBase(cleanRel), ".md") != frontmatter.Parse(content).ID {
			// a comment is addressed by its id: a file named otherwise
			// could overwrite another comment or hide behind a false name
			entry.Status = "error"
			entry.Message = "comment file name must equal its id"
			results = append(results, entry)
			continue
		}
		st := &stagedNote{path: cleanRel, content: content, sha: entry.SHA, result: len(results)}
		if isComment {
			commentBytes += int64(len(content))
			commentNotes = append(commentNotes, st)
		} else {
			validNote = st
		}
		results = append(results, entry)
	}
	if validNote == nil && len(commentNotes) > 0 {
		// an archive of comments only: the last one stands in as the note
		validNote = commentNotes[len(commentNotes)-1]
		commentNotes = commentNotes[:len(commentNotes)-1]
	}

	if validNote == nil {
		// No note found; errors from resource entries (if any) are reported.
		if len(results) == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "no note file in archive"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"dryRun": dryRun, "entries": results})
		return
	}

	v := vault.Open(nb.Layout.Vault())
	// Every staged path, the note and its comments, must be one the request
	// may read: a blocked one is an error entry and is not written. The check
	// runs before the vault is looked at, so a blocked path answers the same
	// whether or not its content is identical (no oracle on locked content).
	// An unreadable lock state blocks too: a write is refused, not guessed.
	notes, lok := s.importableNotes(r, nb.Manifest.Slug, append([]*stagedNote{validNote}, commentNotes...), results)
	if !lok {
		s.lockStateUnavailable(w, nb.Manifest.Slug, "import refused")
		return
	}

	if dryRun {
		for _, n := range notes {
			existing, readErr := v.Read(n.path)
			e := &results[n.result]
			switch {
			case readErr == nil && sha256Hex(existing) == n.sha:
				e.Status = "skipped"
				e.Message = "identical content"
			case readErr == nil:
				e.Status = "updated"
			case errors.Is(readErr, vault.ErrNotFound):
				e.Status = "created"
			default:
				e.Status = "error"
				e.Message = s.importVaultFailure(r, nb.Manifest.Slug, "read", n.path, readErr)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"dryRun": true, "entries": results})
		return
	}

	// Apply the note and its comments.
	wv, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}
	v = wv
	for _, n := range notes {
		e := &results[n.result]
		existing, readErr := v.Read(n.path)
		if readErr == nil && sha256Hex(existing) == n.sha {
			e.Status = "skipped"
			e.Message = "identical content"
			continue
		}
		_, writeErr := v.Write(n.path, n.content, vault.WriteOpts{})
		switch {
		case writeErr != nil:
			e.Status = "error"
			e.Message = s.importVaultFailure(r, nb.Manifest.Slug, "write", n.path, writeErr)
		case errors.Is(readErr, vault.ErrNotFound):
			e.Status = "created"
		default:
			e.Status = "updated"
		}
	}

	s.reindex(r.Context(), nb, v)
	s.markGitDirty(nb, git.Op{Action: "import", Actor: actorFrom(r)})
	s.emit(r, nb, "notebook.import", validNote.path, map[string]any{"entries": len(results)})

	writeJSON(w, http.StatusOK, map[string]any{"dryRun": false, "entries": results})
}

// Headers of a whole-notebook export that left something out because of a
// content lock (SEC-16). They carry counts and a flag, never a path.
const (
	exportSkippedHeader = "X-Noteroot-Export-Skipped"
	exportHistoryHeader = "X-Noteroot-Export-History"
	exportHistoryOmit   = "omitted"
)

// exportPlan is what a whole-notebook export leaves out for this request.
type exportPlan struct {
	// skip names the notes behind a note, folder or notebook lock the request
	// has not opened, and the comments of such notes (#363).
	skip map[string]bool
	// includeHistory is whether the git history bundle goes into the archive.
	// The bundle holds every note, so it stays out while any lock is closed.
	includeHistory bool
	// historyOmitted is true when the client asked for the history and a closed
	// lock kept it out.
	historyOmitted bool
}

// planExport decides what the export of nb carries for r. wantHistory is what
// the client asked for.
func (s *Server) planExport(r *http.Request, nb *notebooks.Notebook, wantHistory bool) exportPlan {
	skip, closed := s.unreadableNoteSet(r, nb, vault.Open(nb.Layout.Vault()))
	return exportPlan{skip: skip, includeHistory: wantHistory && !closed, historyOmitted: wantHistory && closed}
}

// wantsHistory reads include_history: on unless it says false.
func wantsHistory(r *http.Request) bool { return r.URL.Query().Get("include_history") != "false" }

// announce writes the plan's headers; call it before the response starts.
func (p exportPlan) announce(w http.ResponseWriter) {
	w.Header().Set(exportSkippedHeader, strconv.Itoa(len(p.skip)))
	if p.historyOmitted {
		w.Header().Set(exportHistoryHeader, exportHistoryOmit)
	}
}

// exportNotebook handles GET /n/{slug}/export — streams a .tar.gz of all
// markdown notes in the vault plus notebook.toml. A note behind a lock the
// request has not opened is left out and counted in X-Noteroot-Export-Skipped;
// while any lock is closed the git history bundle is left out too.
func (s *Server) exportNotebook(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	// The notebook's own lock refuses the export outright; locks inside it
	// leave their notes out (planExport).
	if !s.lockGuard(w, r, r.PathValue("slug"), "") {
		return
	}

	plan := s.planExport(r, nb, wantsHistory(r))
	w.Header().Set("Content-Type", "application/gzip")
	w.Header().Set("Content-Disposition",
		`attachment; filename="`+safeFilename(nb.Manifest.Slug)+`.tar.gz"`)
	plan.announce(w)
	w.WriteHeader(http.StatusOK)

	// Headers are already sent, so the client just sees a truncated
	// archive; the log is the only place the failure surfaces.
	s.logExportResult(nb.Manifest.Slug, s.buildExportArchive(r.Context(), nb, w, plan.includeHistory, plan.skip))
}

func (s *Server) logExportResult(slug string, err error) {
	if err != nil {
		s.log.Error("streamed export failed (archive truncated)", "notebook", slug, "err", err)
	}
}

// buildExportArchive writes the notebook's export .tar.gz (notes,
// attachments, notebook.toml and, unless suppressed, git history) to out.
// Shared by the synchronous exportNotebook handler, which streams
// straight to the response and discards this error (nothing useful to do
// once bytes are already on the wire), and the export job builder
// (transfer.go), which streams to a file on disk and reports a write
// failure — e.g. disk full — as the job's error state instead of
// silently producing a truncated archive. skip names the notes left out
// because a lock the request has not opened covers them (SEC-16) or a locked
// note links to them (#363); the caller leaves the git history bundle out
// (includeHistory false) while any lock is closed, as it holds every note.
func (s *Server) buildExportArchive(ctx context.Context, nb *notebooks.Notebook, out io.Writer, includeHistory bool, skip map[string]bool) error {
	gz := gzip.NewWriter(out)
	tw := tar.NewWriter(gz)

	v := vault.Open(nb.Layout.Vault())
	walkErr := v.WalkNotes(func(rel string) error {
		if skip[rel] {
			return nil
		}
		content, readErr := v.ReadNote(rel)
		if errors.Is(readErr, crypt.ErrLocked) {
			return readErr
		}
		if readErr != nil {
			return nil
		}
		hdr := &tar.Header{Name: rel, Mode: 0o644, Size: int64(len(content))}
		if twErr := tw.WriteHeader(hdr); twErr != nil {
			return twErr
		}
		_, writeErr := tw.Write(content)
		return writeErr
	})
	if walkErr != nil {
		return walkErr
	}

	s.exportResourcesTo(nb, tw)

	// Include notebook.toml.
	if mf, readErr := os.ReadFile(nb.Layout.Manifest()); readErr == nil {
		hdr := &tar.Header{Name: "notebook.toml", Mode: 0o644, Size: int64(len(mf))}
		if twErr := tw.WriteHeader(hdr); twErr == nil {
			_, _ = tw.Write(mf)
		}
	}

	if includeHistory {
		s.exportHistoryBundle(ctx, nb.Layout.Vault(), tw)
	}

	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

// exportHistoryBundle writes the git history as a bundle entry into tw.
// Errors are logged and skipped so a missing/empty history never aborts export.
func (s *Server) exportHistoryBundle(ctx context.Context, vaultDir string, tw *tar.Writer) {
	var buf bytes.Buffer
	if err := git.Bundle(ctx, vaultDir, &buf); err != nil {
		if err != git.ErrNoHistory {
			s.log.Warn("export: git bundle failed", "err", err)
		}
		return
	}
	data := buf.Bytes()
	hdr := &tar.Header{Name: historyBundleName, Mode: 0o644, Size: int64(len(data))}
	if tw.WriteHeader(hdr) == nil {
		_, _ = tw.Write(data)
	}
}

// importLockedMessage is what an import entry says when a content lock the
// request has not opened covers its path. It is the same for an entry whose
// content is identical to the vault's and for one whose content differs, in a
// dry run and in an apply, so an import is no oracle on locked content.
const importLockedMessage = "locked: unlock it before importing here"

// importGate decides, for the entries of one import, which paths this request
// may write: the locks are read once and every path is checked in memory on its
// canonical form (SEC-14). A lock state that cannot be read refuses the whole
// import (importGateFor answers 503 lock_state_unavailable before anything is
// parsed); the zero importGate, which holds no lock list, blocks every path.
type importGate struct {
	g *lockGate
}

// importGateFor reads the gate of slug for r. It reports false after it has
// answered 503 lock_state_unavailable: an import whose locks cannot be read
// writes nothing and tells nothing about locked notes (dry run included).
func (s *Server) importGateFor(w http.ResponseWriter, r *http.Request, slug string) (importGate, bool) {
	g, ok := s.lockGateFor(r, slug)
	if !ok {
		s.lockStateUnavailable(w, slug, "import refused")
		return importGate{}, false
	}
	return importGate{g: g}, true
}

func (ig importGate) blocked(rel string) bool { return ig.g == nil || ig.g.blocks(rel) }

// historyAllowed reports whether the bundled git history may be grafted in: the
// bundle carries commits for every path, so it waits until no lock is closed.
func (ig importGate) historyAllowed() bool { return ig.g != nil && !ig.g.anyClosed() }

// importEntry describes the result of processing one archive member.
type importEntry struct {
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	SHA     string `json:"sha,omitempty"`
	Status  string `json:"status"`         // "created"|"updated"|"skipped"|"error"
	Kind    string `json:"kind,omitempty"` // "resource" for attachments; empty = note
	Message string `json:"message,omitempty"`
}

// importNotebook handles POST /n/{slug}/import — accepts a .tar.gz (multipart
// "file" field or raw body) and writes markdown files into the vault.
//
// Flow: validate ALL entries → (if dry_run) return plan → apply.
// Idempotent: files whose content is identical to the vault copy are skipped.
// Per-item isolation: one bad entry never aborts the rest.
func (s *Server) importNotebook(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	dryRun := r.URL.Query().Get("dry_run") == "true"

	var archiveReader io.Reader
	r.Body = http.MaxBytesReader(w, r.Body, maxImportUpload)
	if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
		if err := r.ParseMultipartForm(32 << 20); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad multipart"})
			return
		}
		f, _, err := r.FormFile("file")
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing file field"})
			return
		}
		defer func() { _ = f.Close() }()
		archiveReader = f
	} else {
		archiveReader = r.Body
	}

	s.importArchiveStream(w, r, nb, archiveReader, dryRun)
}

// importArchiveStream parses archiveReader as a notebook import .tar.gz and
// writes the JSON response, applying the same validate-all → (dry run) plan
// → apply flow as importNotebook's doc comment describes. It reports ok=true
// when it wrote a 200 (vs an error status), so a caller holding archiveReader
// open against other state — the import job's staged upload file, in
// transfer.go — knows whether the archive was actually consumed.
func (s *Server) importArchiveStream(w http.ResponseWriter, r *http.Request, nb *notebooks.Notebook, archiveReader io.Reader, dryRun bool) (ok bool) {
	gate, gok := s.importGateFor(w, r, nb.Manifest.Slug)
	if !gok {
		return false
	}
	gz, err := gzip.NewReader(archiveReader)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": s.archiveFault(r, "not a gzip archive", err)})
		return false
	}
	defer func() { _ = gz.Close() }()
	tr := tar.NewReader(gz)

	const maxEntrySize = 8 << 20
	const maxEntries = 10000
	// maxTotalSize bounds the staged bytes held in RAM. Per-entry caps
	// alone still allow 10000 x 8MiB ≈ 80GiB before any write.
	const maxTotalSize = 64 << 20

	type staged struct {
		path    string
		content []byte
		sha     string
		result  int // index of its entry in results
	}
	var validEntries []staged
	var results []importEntry
	var totalSize int64
	var historyBundle []byte
	const maxHistoryBundleSize = 128 << 20

	// Attachments are streamed straight into the store (never held in
	// RAM); the store is opened on the first one.
	var (
		resStore   resources.Store
		resJournal *resources.Journal
		resOpenErr error
		resCleanup func()
		manifest   = map[string]resourceMeta{}
	)
	defer func() {
		if resCleanup != nil {
			resCleanup()
		}
	}()
	openRes := func() bool {
		if resStore != nil {
			return true
		}
		if resOpenErr != nil {
			return false
		}
		resStore, resJournal, resCleanup, resOpenErr = s.openResources(r.Context(), nb)
		if resOpenErr != nil {
			resStore = nil
			return false
		}
		return true
	}

	for {
		hdr, nextErr := tr.Next()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		if nextErr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": s.archiveFault(r, "corrupt archive", nextErr)})
			return false
		}
		if hdr.Typeflag != tar.TypeReg && hdr.Typeflag != 0 {
			continue
		}
		rel := filepath.ToSlash(filepath.Clean(hdr.Name))
		if rel == "notebook.toml" {
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if rel == historyBundleName {
			if hdr.Size > maxHistoryBundleSize {
				_, _ = io.Copy(io.Discard, tr)
				s.log.Warn("import: history bundle too large", "size", hdr.Size)
				continue
			}
			if b, err := io.ReadAll(io.LimitReader(tr, maxHistoryBundleSize)); err == nil {
				historyBundle = b
			}
			continue
		}

		if rel == resourceManifestName {
			var metas []resourceMeta
			if json.NewDecoder(io.LimitReader(tr, 8<<20)).Decode(&metas) == nil {
				for _, m := range metas {
					manifest[m.SHA] = m
				}
			}
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if strings.HasPrefix(rel, resourceDirPrefix) {
			results = append(results, s.importResource(r, tr, hdr, rel, dryRun, manifest, openRes, &resStore, &resJournal))
			continue
		}

		entry := importEntry{Path: rel, Size: hdr.Size}
		cleanRel, pathErr := vault.Rel(rel)
		if pathErr != nil || !vault.IsNote(cleanRel) {
			if pathErr != nil {
				entry.Message = fmt.Sprintf("invalid path: %v", pathErr)
			} else {
				entry.Message = "not a note (.md) file"
			}
			entry.Status = "error"
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		// The decision comes before anything is read of the vault or of the
		// entry, so a locked path answers one way whatever its content is.
		if gate.blocked(cleanRel) {
			entry.Status = "error"
			entry.Message = importLockedMessage
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if hdr.Size > maxEntrySize {
			entry.Status = "error"
			entry.Message = "file too large"
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}
		if len(validEntries) >= maxEntries {
			entry.Status = "error"
			entry.Message = "import limit exceeded"
			results = append(results, entry)
			_, _ = io.Copy(io.Discard, tr)
			continue
		}

		content, readErr := io.ReadAll(io.LimitReader(tr, maxEntrySize+1))
		if readErr != nil {
			entry.Status = "error"
			entry.Message = s.archiveFault(r, "read failed", readErr)
			results = append(results, entry)
			continue
		}
		if totalSize+int64(len(content)) > maxTotalSize {
			entry.Status = "error"
			entry.Message = "import too large"
			results = append(results, entry)
			continue
		}
		totalSize += int64(len(content))
		sum := sha256.Sum256(content)
		entry.SHA = hex.EncodeToString(sum[:])
		entry.Size = int64(len(content))
		validEntries = append(validEntries, staged{path: cleanRel, content: content, sha: entry.SHA})
		results = append(results, entry)
	}

	v := vault.Open(nb.Layout.Vault())

	if dryRun {
		for i := range results {
			if results[i].Status != "" {
				continue
			}
			existing, readErr := v.Read(results[i].Path)
			switch {
			case readErr == nil && sha256Hex(existing) == results[i].SHA:
				results[i].Status = "skipped"
				results[i].Message = "identical content"
			case readErr == nil:
				results[i].Status = "updated"
			case errors.Is(readErr, vault.ErrNotFound):
				results[i].Status = "created"
			default:
				results[i].Status = "error"
				results[i].Message = s.importVaultFailure(r, nb.Manifest.Slug, "read", results[i].Path, readErr)
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"dryRun": true, "entries": results})
		return true
	}

	// Apply.
	wv, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return true
	}
	v = wv
	validIdx := 0
	for i := range results {
		if results[i].Status != "" {
			continue
		}
		e := validEntries[validIdx]
		validIdx++

		existing, readErr := v.Read(e.path)
		if readErr == nil && sha256Hex(existing) == e.sha {
			results[i].Status = "skipped"
			results[i].Message = "identical content"
			continue
		}
		_, writeErr := v.Write(e.path, e.content, vault.WriteOpts{})
		switch {
		case writeErr != nil:
			results[i].Status = "error"
			results[i].Message = s.importVaultFailure(r, nb.Manifest.Slug, "write", e.path, writeErr)
		case errors.Is(readErr, vault.ErrNotFound):
			results[i].Status = "created"
		default:
			results[i].Status = "updated"
		}
	}

	// Apply the bundled git history after the notes are written so the
	// working tree matches what the bundle's commits expect. A failure here
	// is non-fatal: the note writes are truth, history is recovery.
	// While a lock stays closed the bundle is left out: its commits name every
	// path, the locked ones included, and the response says so.
	historySkipped := len(historyBundle) > 0 && !gate.historyAllowed()
	if len(historyBundle) > 0 && !historySkipped {
		if err := s.applyHistoryBundle(r.Context(), nb, historyBundle); err != nil {
			s.log.Warn("import: history bundle apply failed", "notebook", nb.Manifest.Slug, "err", err)
		}
	}
	if historySkipped {
		s.log.Info("import: git history left out while a content lock is closed", "notebook", nb.Manifest.Slug)
	}

	s.reindex(r.Context(), nb, v)
	s.markGitDirty(nb, git.Op{Action: "import", Actor: actorFrom(r)})
	s.emit(r, nb, "notebook.import", "", map[string]any{"entries": len(results)})

	resp := map[string]any{"dryRun": false, "entries": results}
	if historySkipped {
		resp["historySkipped"] = true
	}
	writeJSON(w, http.StatusOK, resp)
	return true
}

// applyHistoryBundle writes a git bundle to a temp file and unbundles it
// into the notebook's vault git repo, grafting the imported history onto it.
// The repo is (re)initialised first so unbundle works on a notebook whose
// git repo was never created.
func (s *Server) applyHistoryBundle(ctx context.Context, nb *notebooks.Notebook, bundle []byte) error {
	if nb.Manifest.Encrypted() {
		// Imported commits would carry plaintext objects into the
		// encrypted notebook's repository; the notes themselves were
		// written (and encrypted) normally.
		s.log.Info("import: git history skipped for encrypted notebook", "notebook", nb.Manifest.Slug)
		return nil
	}
	vaultDir := nb.Layout.Vault()
	if err := git.Init(ctx, vaultDir); err != nil {
		return err
	}
	tmp, err := os.CreateTemp("", "noteroot-history-*.bundle")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer func() { _ = os.Remove(tmpPath) }()
	if _, err := tmp.Write(bundle); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return git.Unbundle(ctx, vaultDir, tmpPath)
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// importResource handles one resources/<sha> archive member. It always
// consumes the member's body and never aborts the import: every failure
// becomes an "error" entry for that blob alone.
func (s *Server) importResource(
	r *http.Request, tr *tar.Reader, hdr *tar.Header, rel string, dryRun bool,
	manifest map[string]resourceMeta, openRes func() bool,
	store *resources.Store, journal **resources.Journal,
) importEntry {
	sha := strings.TrimPrefix(rel, resourceDirPrefix)
	entry := importEntry{Path: rel, Size: hdr.Size, SHA: sha, Kind: "resource"}
	fail := func(msg string) importEntry {
		entry.Status = "error"
		entry.Message = msg
		_, _ = io.Copy(io.Discard, tr)
		return entry
	}
	if !resources.ValidSHA(sha) {
		return fail("invalid attachment name")
	}
	policy := s.resourcePolicy()
	maxSize := policy.MaxSize
	if maxSize <= 0 {
		maxSize = resources.DefaultMaxSize
	}
	if hdr.Size > maxSize {
		return fail("attachment too large")
	}
	if !openRes() {
		return fail("attachments unavailable")
	}
	meta := manifest[sha]
	filename := meta.Filename
	if filename == "" {
		filename = sha
	}
	mime := meta.MIME
	if mime == "" {
		mime = resources.SniffMIME(filename)
	}
	if (*store).Has(sha) {
		if m, err := (*journal).MIMEBySHA(sha); err == nil && m[sha] != "" {
			entry.Status = "skipped"
			entry.Message = "already present"
			_, _ = io.Copy(io.Discard, tr)
			return entry
		}
	}
	// The archive member order is not guaranteed: resources.json may appear
	// after this blob, so the manifest MIME is not always available yet. The
	// content hash is authoritative, so hash the body first and only then
	// judge the (possibly sniffed) MIME. A blob whose bytes do not hash to
	// its name must fail on that, never on a fallback MIME guess.
	if dryRun {
		// Hash the stream to confirm the name matches the content before
		// judging the (possibly sniffed) MIME — the manifest may not have
		// been read yet. A dry run must not write to the store.
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(tr, maxSize+1)); err != nil {
			return fail(s.archiveFault(r, "read failed", err))
		}
		if hex.EncodeToString(h.Sum(nil)) != sha {
			return fail("content does not match its name")
		}
		if _, err := policy.Validate(filename, hdr.Size, mime); err != nil {
			return fail(err.Error())
		}
		entry.Status = "created"
		return entry
	}
	// Stream the body into the content-addressed store, then verify it
	// hashes to its declared name before deciding anything else.
	got, _, created, err := (*store).Put(io.LimitReader(tr, maxSize+1))
	if err != nil {
		s.log.Error("import: store failed", "notebook", r.PathValue("slug"), "sha", sha,
			"err", rlog.RedactURLs(err), "request_id", requestIDFrom(r.Context()))
		return fail(withCause("store failed", err))
	}
	if got != sha {
		if created {
			s.undo(r.Context(), r.PathValue("slug"), "blob delete", (*store).Delete(got), "sha", got)
		}
		return fail("content does not match its name")
	}
	name, err := policy.Validate(filename, hdr.Size, mime)
	if err != nil {
		if created {
			s.undo(r.Context(), r.PathValue("slug"), "blob delete", (*store).Delete(got), "sha", got)
		}
		return fail(err.Error())
	}
	id, err := s.reserveQuota(r.Context(), *journal, name, mime, hdr.Size)
	if err != nil {
		if created {
			s.undo(r.Context(), r.PathValue("slug"), "blob delete", (*store).Delete(got), "sha", got)
		}
		if errors.Is(err, ErrQuotaExceeded) {
			return fail("quota exceeded")
		}
		return fail("journal begin failed")
	}
	if err := (*journal).Commit(id, sha); err != nil {
		s.log.Error("import: journal commit failed", "sha", sha, "err", err)
	}
	entry.Status = "created"
	return entry
}

// --- HTML Export ---

// exportNoteHTML renders a single note to HTML and returns it.
func (s *Server) exportNoteHTML(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	path := r.URL.Query().Get("path")
	if path == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	v := vault.Open(nb.Layout.Vault())
	if !s.lockGuard(w, r, slug, path) || !s.commentGuard(w, r, slug, v, path) {
		return
	}

	content, err := v.Read(path)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}

	// Resolve wikilinks to note URLs
	resolve := func(target string) (string, bool) {
		targetPath, ok := s.resolveWikilink(nb, target)
		if !ok {
			return "", false
		}
		return fmt.Sprintf("/n/%s/note?path=%s", slug, url.QueryEscape(targetPath)), true
	}

	renderedHTML, err := markdown.New().RenderWithResolver(content, resolve)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "render failed"})
		return
	}

	// Wrap in full HTML page with minimal styling
	title := path
	if idx := strings.LastIndex(title, "/"); idx >= 0 {
		title = title[idx+1:]
	}
	title = strings.TrimSuffix(title, ".md")

	page := fmt.Sprintf(`<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<title>%s</title>
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; line-height: 1.7; max-width: 800px; margin: 2rem auto; padding: 0 1rem; }
pre { background: #f4f4f4; border: 1px solid #ddd; padding: 1rem; overflow-x: auto; border-radius: 4px; }
code { font-family: monospace; background: #f4f4f4; padding: 0.1rem 0.4rem; border-radius: 3px; }
pre code { background: none; padding: 0; }
img { max-width: 100%%; border-radius: 4px; }
a { color: #0066cc; }
blockquote { margin: 1rem 0; padding: 0.5rem 1rem; border-left: 3px solid #ddd; color: #666; }
table { border-collapse: collapse; margin: 1rem 0; }
th, td { border: 1px solid #ddd; padding: 0.5rem 1rem; }
th { background: #f4f4f4; text-align: left; }
hr { border: 0; border-top: 1px solid #ddd; margin: 2rem 0; }
</style>
</head>
<body>
%s
</body>
</html>`, html.EscapeString(title), renderedHTML)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.html"`, safeFilename(strings.TrimSuffix(filepath.Base(path), ".md"))))
	w.WriteHeader(http.StatusOK)
	// Headers are out; a client that went away cannot be told anything.
	_, _ = w.Write([]byte(page))
}

// closeExportZip finishes a streamed zip. The status line is already
// sent, so a failure here (typically the client disconnecting) can only
// be logged.
func (s *Server) closeExportZip(zw *zip.Writer, slug string) {
	if err := zw.Close(); err != nil {
		s.log.Warn("export: zip not finished", "notebook", slug, "err", err)
	}
}

// exportNotebookHTML exports the entire notebook as a zip of HTML files.
func (s *Server) exportNotebookHTML(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	if !s.lockGuard(w, r, slug, "") {
		return
	}

	v := vault.Open(nb.Layout.Vault())
	skip, _ := s.unreadableNoteSet(r, nb, v)
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-html.zip"`, safeFilename(nb.Manifest.Slug)))
	exportPlan{skip: skip}.announce(w)
	w.WriteHeader(http.StatusOK)

	zw := zip.NewWriter(w)
	defer s.closeExportZip(zw, slug)

	err := v.WalkNotes(func(rel string) error {
		if skip[rel] {
			return nil
		}
		content, readErr := v.ReadNote(rel)
		if readErr != nil {
			return nil
		}

		resolve := func(target string) (string, bool) {
			targetPath, ok := s.resolveWikilink(nb, target)
			if !ok {
				return "", false
			}
			return fmt.Sprintf("%s.html", strings.TrimSuffix(targetPath, ".md")), true
		}

		renderedHTML, err := markdown.New().RenderWithResolver(content, resolve)
		if err != nil {
			return nil
		}

		title := strings.TrimSuffix(rel, ".md")
		page := fmt.Sprintf(`<!DOCTYPE html>
<html>
<head>
<meta charset="utf-8">
<title>%s</title>
<meta name="viewport" content="width=device-width, initial-scale=1">
<style>
body { font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, sans-serif; line-height: 1.7; max-width: 800px; margin: 2rem auto; padding: 0 1rem; }
pre { background: #f4f4f4; border: 1px solid #ddd; padding: 1rem; overflow-x: auto; border-radius: 4px; }
code { font-family: monospace; background: #f4f4f4; padding: 0.1rem 0.4rem; border-radius: 3px; }
pre code { background: none; padding: 0; }
img { max-width: 100%%; border-radius: 4px; }
a { color: #0066cc; }
blockquote { margin: 1rem 0; padding: 0.5rem 1rem; border-left: 3px solid #ddd; color: #666; }
table { border-collapse: collapse; margin: 1rem 0; }
th, td { border: 1px solid #ddd; padding: 0.5rem 1rem; }
th { background: #f4f4f4; text-align: left; }
hr { border: 0; border-top: 1px solid #ddd; margin: 2rem 0; }
</style>
</head>
<body>
%s
</body>
</html>`, html.EscapeString(title), renderedHTML)

		zipPath := strings.TrimSuffix(rel, ".md") + ".html"
		f, err := zw.Create(zipPath)
		if err != nil {
			return err
		}
		_, err = f.Write([]byte(page))
		return err
	})
	if err != nil {
		s.log.Warn("export HTML zip failed", "notebook", slug, "err", err)
	}
}

// safeFilename removes characters that are invalid in a quoted
// Content-Disposition filename parameter. A double-quote inside
// filename="…" terminates the value prematurely; stripping them
// prevents header corruption without changing anything meaningful
// because " is not a valid POSIX filename character anyway.
func safeFilename(name string) string {
	return strings.ReplaceAll(name, `"`, "")
}
