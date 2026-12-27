package httpapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"noteroot/internal/frontmatter"
	"noteroot/internal/git"
	"noteroot/internal/notebooks"
	"noteroot/internal/platform"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// upsertIdentity records the note's durable id after a successful write
// (design §3). Failure is logged, never surfaced: the note is already
// saved, and the backfill pass on index Update repairs the map. A uid
// already bound to another path (copy-pasted frontmatter) lands here
// too — the UNIQUE index keeps the first mapping.
func (s *Server) upsertIdentity(ctx context.Context, nb *notebooks.Notebook, rel, id string) {
	db, _, err := state.OpenFor(ctx, nb.Layout.StateDB(), nb.Layout.Vault())
	if err != nil {
		s.log.Warn("identity open failed", "notebook", nb.Manifest.Slug, "err", err)
		return
	}
	defer func() { _ = db.Close() }()
	if err := db.UpsertIdentity(ctx, rel, id); err != nil {
		s.log.Warn("identity upsert failed", "notebook", nb.Manifest.Slug, "path", s.logPath(nb, rel), "err", err)
	}
}

func (s *Server) putNote(w http.ResponseWriter, r *http.Request) {
	slug := r.PathValue("slug")
	nb, ok := s.reg.Get(slug)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such notebook"})
		return
	}
	rel := r.URL.Query().Get("path")
	if rel == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "missing path"})
		return
	}
	if !s.lockGuard(w, r, slug, rel) || !s.commentGuard(w, r, slug, s.vaultForRead(r.Context(), nb), rel) {
		return
	}
	v, err := s.vaultForWrite(r.Context(), nb)
	if err != nil {
		s.vaultError(w, r, err)
		return
	}

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, vault.MaxReadBytes+1))
	if err != nil {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "file too large"})
		return
	}

	// The AI sidecar's writes are checked a second time here (#239): the
	// provenance frontmatter is validated on the normalized path.
	if label, _ := r.Context().Value(keyTokenLabel).(string); label == platform.TokenLabelAI &&
		strings.HasPrefix(canonicalQualifier(rel), "ai/") {
		if err := validateAINote(body); err != nil {
			s.log.Warn("ai note rejected", "notebook", slug, "reason", err.Error(), "request_id", requestIDFrom(r.Context()))
			writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": err.Error(), "code": "ai_frontmatter_invalid"})
			return
		}
	}

	base, currentSha, ok := s.preconditions(w, v, r, rel)
	if !ok {
		return
	}
	force := isForce(r)

	// Mint a durable identity when the note has none (design §3): no
	// frontmatter block, no id line, or a malformed id. Existing valid
	// ids are never rewritten. Textual injection preserves the author's
	// formatting — the id line is the only thing touched.
	fm := frontmatter.Parse(body)
	id := fm.ID
	if !frontmatter.ValidID(id) {
		id = frontmatter.NewID()
		body = frontmatter.WithID(body, id)
	}

	actor, _ := r.Context().Value(keyUser).(string)
	res, err := v.Write(rel, body, vault.WriteOpts{BaseSha: base, Actor: actor})
	external := false
	if errors.Is(err, vault.ErrConflict) && force {
		res, err = v.Write(rel, body, vault.WriteOpts{Actor: actor})
		external = err == nil
	}
	if err != nil {
		if errors.Is(err, vault.ErrConflict) {
			writeJSON(w, http.StatusPreconditionFailed, map[string]string{
				"error":      "precondition failed",
				"currentSha": currentSha,
			})
			return
		}
		s.vaultError(w, r, err)
		return
	}

	s.upsertIdentity(r.Context(), nb, rel, id)
	s.reindex(r.Context(), nb, v)
	s.markGitDirty(nb, git.Op{Action: "write", Path: rel, Actor: actor})
	s.emit(r, nb, "note.write", rel, map[string]any{"id": id, "sha": res.Sha, "created": res.Created})

	resp := map[string]any{"path": rel, "id": id, "sha": res.Sha, "mtime": res.ModTime.Unix()}
	if external {
		resp["externalChange"] = true
	}
	if doc := frontmatter.Parse(body); doc.Err != nil {
		resp["frontmatterError"] = doc.Err.Error()
	}
	if res.Created {
		writeJSON(w, http.StatusCreated, resp)
	} else {
		writeJSON(w, http.StatusOK, resp)
	}
}

// preconditions maps If-Match / If-None-Match to a vault base sha. It reports
// the current sha for 412 responses. ok=false means it already responded.
// Directories count as existing but have no content hash to match.
func (s *Server) preconditions(w http.ResponseWriter, v *vault.Vault, r *http.Request, rel string) (base, currentSha string, ok bool) {
	match := parseETag(r.Header.Get("If-Match"))
	createOnly := r.Header.Get("If-None-Match") == "*"
	if match == "" && !createOnly {
		return "", "", true
	}
	cur, err := v.Read(rel)
	isDir := false
	if err != nil {
		switch {
		case errors.Is(err, vault.ErrNotFound):
			cur = nil
		case errors.Is(err, vault.ErrNotFile):
			cur, isDir = nil, true
		default:
			s.vaultError(w, r, err)
			return "", "", false
		}
	}
	if cur != nil {
		currentSha = etagOf(cur)
	}
	switch {
	case createOnly && (cur != nil || isDir):
		writeJSON(w, http.StatusPreconditionFailed, map[string]string{
			"error": "already exists", "currentSha": currentSha,
		})
		return "", "", false
	case match == "*" && cur == nil && !isDir:
		writeJSON(w, http.StatusPreconditionFailed, map[string]string{"error": "not found"})
		return "", "", false
	case match != "" && match != "*" && isDir:
		writeJSON(w, http.StatusPreconditionFailed, map[string]string{"error": "precondition failed"})
		return "", "", false
	case match != "" && match != "*":
		base = match
	}
	return base, currentSha, true
}

func parseETag(h string) string {
	h = strings.TrimSpace(h)
	h = strings.TrimPrefix(h, "W/")
	return strings.Trim(h, `"`)
}

func isForce(r *http.Request) bool {
	switch strings.ToLower(r.URL.Query().Get("force")) {
	case "1", "true":
		return true
	}
	return false
}
