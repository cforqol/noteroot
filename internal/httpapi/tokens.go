package httpapi

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"noteroot/internal/platform"
	"noteroot/internal/vault"
)

// Machine API: /api/v1 routes authenticate with a bearer token issued
// for this notebook, never with forward-auth. No CSRF middleware is
// applied by design — the Authorization header cannot be attached by
// another origin without a CORS grant this server never issues.

type tokenCreated struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Token  string   `json:"token"`
	Scopes []string `json:"scopes"`
	// Label and ExpiresAt are set for an AI-labelled token (#239).
	Label     string     `json:"label,omitempty"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

type tokenInfo struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scopes     []string   `json:"scopes"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
	RevokedAt  *time.Time `json:"revoked_at,omitempty"`
	Label      string     `json:"label,omitempty"`
	ExpiresAt  *time.Time `json:"expires_at,omitempty"`
}

// Token lifetime bounds. An AI-labelled token must carry an expiry inside
// them (ADR 0016: mandatory expiry, rotation is mint, switch, revoke).
const (
	minTokenTTL = time.Minute
	maxTokenTTL = 366 * 24 * time.Hour
)

// aiTokenScopes is the whole set an AI-labelled token may hold (design 5.1).
var aiTokenScopes = map[string]bool{
	"note:read": true, "tree:read": true, "search:read": true, "note:write:ai/*": true,
}

// keyTokenLabel carries the label of the bearer token that made a request.
const keyTokenLabel ctxKey = "token_label"

// tokenNow is the clock token expiry is judged by (tests replace it).
func (s *Server) tokenNow() time.Time {
	if s.tokenClock != nil {
		return s.tokenClock()
	}
	return time.Now()
}

// tokenLifetime parses the expires_in field: "" is none, otherwise a Go
// duration inside [minTokenTTL, maxTokenTTL].
func tokenLifetime(v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < minTokenTTL || d > maxTokenTTL {
		return 0, errors.New("expires_in must be a duration between 1m and 8784h (366 days), e.g. 720h")
	}
	return d, nil
}

// createToken issues a scoped API token. The plaintext secret appears
// once, in this response; only its SHA-256 hash is stored.
func (s *Server) createToken(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown notebook"})
		return
	}
	var req struct {
		Name      string `json:"name"`
		Scopes    string `json:"scopes"`
		Label     string `json:"label"`
		ExpiresIn string `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json"})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" || len(name) > 64 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required (max 64 chars)"})
		return
	}
	grants, err := platform.ParseGrants(req.Scopes)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	if len(grants) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "scopes required"})
		return
	}
	scopes := strings.Fields(platform.GrantsSpec(grants))
	ttl, err := tokenLifetime(strings.TrimSpace(req.ExpiresIn))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	label := strings.TrimSpace(req.Label)
	switch label {
	case "":
	case platform.TokenLabelAI:
		if ttl == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "a token labelled ai needs expires_in (for example 720h)"})
			return
		}
		for _, sc := range scopes {
			if !aiTokenScopes[sc] {
				writeJSON(w, http.StatusBadRequest, map[string]string{
					"error": "a token labelled ai may hold only note:read tree:read search:read note:write:ai/*"})
				return
			}
		}
		if nb.Manifest.Encrypted() {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "an encrypted notebook cannot have an ai token"})
			return
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unknown label"})
		return
	}
	opts := platform.TokenOpts{Label: label}
	if ttl > 0 {
		opts.ExpiresAt = s.tokenNow().Add(ttl)
	}

	var rnd [32]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	secret := "nrk_" + base64.RawURLEncoding.EncodeToString(rnd[:])
	sum := sha256.Sum256([]byte(secret))

	db, _, err := platform.Open(r.Context(), nb.Layout.PlatformDB())
	if err != nil {
		s.log.Error("platform open failed", "notebook", nb.Manifest.Slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer func() { _ = db.Close() }()

	// Live names are unique — the bearer actor is "token:"+name. Check
	// first for a clean 409; the partial unique index is the backstop
	// for a concurrent create.
	taken, err := db.TokenNameTaken(r.Context(), name)
	if err != nil {
		s.log.Error("token name check failed", "notebook", nb.Manifest.Slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if taken {
		writeJSON(w, http.StatusConflict, map[string]string{"error": "token name already in use"})
		return
	}

	t, err := db.TokenCreateWith(r.Context(), name, hex.EncodeToString(sum[:]), scopes, opts)
	if err != nil {
		if platform.IsNameConflict(err) {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "token name already in use"})
			return
		}
		s.log.Error("token create failed", "notebook", nb.Manifest.Slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	if err := db.AuditAppend(r.Context(), actorFrom(r), "token.create",
		nb.Manifest.Slug+"/tokens/"+t.ID, strings.TrimSpace(platform.GrantsSpec(grants)+" label="+label)); err != nil {
		s.log.Warn("audit append failed", "notebook", nb.Manifest.Slug, "err", err)
	}
	out := tokenCreated{ID: t.ID, Name: t.Name, Token: secret, Scopes: t.Scopes, Label: t.Label}
	if !t.ExpiresAt.IsZero() {
		out.ExpiresAt = &t.ExpiresAt
	}
	writeJSON(w, http.StatusCreated, out)
}

// listTokens shows token metadata. Hashes never leave the server and
// the plaintext never existed server-side beyond create.
func (s *Server) listTokens(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown notebook"})
		return
	}
	db, _, err := platform.Open(r.Context(), nb.Layout.PlatformDB())
	if err != nil {
		s.log.Error("platform open failed", "notebook", nb.Manifest.Slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer func() { _ = db.Close() }()

	tokens, err := db.TokenList(r.Context())
	if err != nil {
		s.log.Error("token list failed", "notebook", nb.Manifest.Slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	out := make([]tokenInfo, 0, len(tokens))
	for i := range tokens {
		info := tokenInfo{
			ID: tokens[i].ID, Name: tokens[i].Name, Scopes: tokens[i].Scopes,
			CreatedAt: tokens[i].CreatedAt, Label: tokens[i].Label,
		}
		if !tokens[i].ExpiresAt.IsZero() {
			e := tokens[i].ExpiresAt
			info.ExpiresAt = &e
		}
		if !tokens[i].LastUsedAt.IsZero() {
			t := tokens[i].LastUsedAt
			info.LastUsedAt = &t
		}
		if tokens[i].Revoked() {
			t := tokens[i].RevokedAt
			info.RevokedAt = &t
		}
		out = append(out, info)
	}
	writeJSON(w, http.StatusOK, out)
}

// revokeToken kills a token by id. Revoking an already-revoked token
// is a no-op 200; an unknown id is 404.
func (s *Server) revokeToken(w http.ResponseWriter, r *http.Request) {
	nb, ok := s.reg.Get(r.PathValue("slug"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown notebook"})
		return
	}
	id := strings.TrimSpace(r.URL.Query().Get("id"))
	if id == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "id required"})
		return
	}
	db, _, err := platform.Open(r.Context(), nb.Layout.PlatformDB())
	if err != nil {
		s.log.Error("platform open failed", "notebook", nb.Manifest.Slug, "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
		return
	}
	defer func() { _ = db.Close() }()

	fresh, err := db.TokenRevoke(r.Context(), id)
	if err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown token"})
		return
	}
	if fresh {
		if err := db.AuditAppend(r.Context(), actorFrom(r), "token.revoke",
			nb.Manifest.Slug+"/tokens/"+id, ""); err != nil {
			s.log.Warn("audit append failed", "notebook", nb.Manifest.Slug, "err", err)
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"revoked": true, "fresh": fresh})
}

// unmatchableQualifier is handed to grant matching when a path cannot
// be normalized. It contains a NUL, which no grant qualifier can, so
// qualified grants fail closed while unqualified ones still reach the
// handler (which rejects the path with its own 400).
const unmatchableQualifier = "\x00invalid-path"

// canonicalQualifier reduces a request path to the form the vault will
// act on. Grants must be checked against this, not the raw query value,
// or "projects/../a.md" satisfies "projects/*" and then resolves to a.md.
func canonicalQualifier(p string) string {
	rel, err := vault.Rel(p)
	if err != nil {
		return unmatchableQualifier
	}
	return rel
}

// pathQualifiedResource reports whether a resource's qualifier is a
// vault path (note, and the single-note archive export) rather than an
// opaque id; those are canonicalized before grant matching. Resources
// qualified by trash name or sha are flat ids the handlers validate.
func pathQualifiedResource(resource string) bool {
	return resource == "note" || resource == "export"
}

// bearer authenticates /api/v1 routes: Authorization: Bearer nrk_...
// is looked up by secret hash in the notebook's platform.db, checked
// against the token's grants for this resource:action[:qualifier],
// and the request continues as actor "token:<name>" so audit and bus
// events attribute writes to the credential that made them. The
// per-notebook circuit breaker guards only the call to h below, after
// token verification succeeds: an invalid token (401/403/404) must
// never count as, reset, or be blocked by a notebook's own failures.
func (s *Server) bearer(resource, action string, qf func(*http.Request) string, h http.HandlerFunc) http.Handler {
	if qf == nil {
		return s.bearerAll(resource, action, nil, h)
	}
	return s.bearerAll(resource, action, func(r *http.Request) []string { return []string{qf(r)} }, h)
}

// bearerAll is bearer for routes whose handler acts on several paths
// (a move reads "from" and "to" from its body): every qualifier must be
// covered by a grant, so a scoped token cannot move a note out of, or
// into, a subtree it does not hold.
func (s *Server) bearerAll(resource, action string, qf func(*http.Request) []string, h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw := bearerToken(r)
		if raw == "" {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		nb, ok := s.reg.Get(r.PathValue("slug"))
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "unknown notebook"})
			return
		}
		db, _, err := platform.Open(r.Context(), nb.Layout.PlatformDB())
		if err != nil {
			s.log.Error("platform open failed", "notebook", nb.Manifest.Slug, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
			return
		}
		defer func() { _ = db.Close() }()

		sum := sha256.Sum256([]byte(raw))
		t, err := db.TokenByHash(r.Context(), hex.EncodeToString(sum[:]))
		if err != nil {
			s.log.Error("token lookup failed", "notebook", nb.Manifest.Slug, "err", err)
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal"})
			return
		}
		if t == nil || t.Revoked() {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid token"})
			return
		}
		if t.Expired(s.tokenNow()) {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "token expired"})
			return
		}
		// An AI token never reads an encrypted notebook (ADR 0016). The tree
		// stays open to it: that listing carries the flag that tells the
		// sidecar to purge what it holds.
		if t.Label == platform.TokenLabelAI && nb.Manifest.Encrypted() && resource != "tree" {
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden", "code": "ai_encrypted_refused"})
			return
		}
		grants, err := platform.ParseGrants(t.Spec())
		if err != nil {
			// Stored scopes failed validation — fail closed and
			// shout: a token must never degrade into no access
			// silently, and never into unrestricted access.
			s.log.Error("stored token scopes invalid",
				"notebook", nb.Manifest.Slug, "token", t.ID, "err", err)
			writeJSON(w, http.StatusForbidden, map[string]string{"error": "forbidden"})
			return
		}
		qualifiers := []string{""}
		if qf != nil {
			if qs := qf(r); len(qs) > 0 {
				qualifiers = qs
			}
		}
		for _, qualifier := range qualifiers {
			if pathQualifiedResource(resource) && qualifier != "" {
				qualifier = canonicalQualifier(qualifier)
			}
			if !platform.GrantsAllow(grants, resource, action, qualifier) {
				writeJSON(w, http.StatusForbidden, map[string]string{
					"error": "forbidden", "missing": resource + ":" + action,
				})
				return
			}
		}
		if err := db.TokenTouch(r.Context(), t.ID); err != nil {
			s.log.Warn("token touch failed", "notebook", nb.Manifest.Slug, "err", err)
		}
		if !breakerGuard(s.breakers, nb.Manifest.Slug, w) {
			return
		}
		setPrincipal(r.Context(), "token:"+t.Name)
		ctx := context.WithValue(r.Context(), keyUser, "token:"+t.Name)
		ctx = context.WithValue(ctx, keyTokenLabel, t.Label)
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		h(sw, r.WithContext(ctx))
		recordBreakerResult(s.breakers, nb.Manifest.Slug, r, sw.code)
	})
}

// moveQualifiers returns the "from" and "to" paths of a move request
// body, restoring the body for the handler. An unreadable or oversized
// body yields the unmatchable qualifier so qualified grants fail closed
// while unqualified ones reach the handler's own 400.
func moveQualifiers(r *http.Request) []string {
	if r.Body == nil {
		return []string{""}
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10+1))
	_ = r.Body.Close()
	r.Body = io.NopCloser(bytes.NewReader(raw))
	var req struct {
		From string `json:"from"`
		To   string `json:"to"`
	}
	if err != nil || len(raw) > 64<<10 || json.Unmarshal(raw, &req) != nil {
		return []string{unmatchableQualifier}
	}
	return []string{req.From, req.To}
}

func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}
