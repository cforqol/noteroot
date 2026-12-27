package httpapi

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"noteroot/internal/config"
)

const aiScopes = "note:read tree:read search:read note:write:ai/*"

func mintAI(t *testing.T, srv *Server, extra string) tokenCreated {
	t.Helper()
	return issueToken(t, srv, `{"name":"sidecar","scopes":"`+aiScopes+`","label":"ai",`+extra+`}`)
}

func tokenReq(t *testing.T, srv *Server, body string) (int, string) {
	t.Helper()
	rec := doReq(t, srv, http.MethodPost, "/n/work/tokens", body, map[string]string{"Content-Type": "application/json"})
	return rec.Code, rec.Body.String()
}

func TestAIToken_expiryIsMandatoryAndBounded(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	base := `{"name":"s","scopes":"` + aiScopes + `","label":"ai"`
	for name, body := range map[string]string{
		"missing":   base + `}`,
		"zero":      base + `,"expires_in":"0s"}`,
		"negative":  base + `,"expires_in":"-1h"}`,
		"garbage":   base + `,"expires_in":"soon"}`,
		"too long":  base + `,"expires_in":"10000h"}`,
		"too short": base + `,"expires_in":"1s"}`,
	} {
		if code, out := tokenReq(t, srv, body); code != http.StatusBadRequest {
			t.Errorf("%s: status %d (%s), want 400", name, code, out)
		}
	}
	tok := mintAI(t, srv, `"expires_in":"720h"`)
	if tok.Label != "ai" || tok.ExpiresAt == nil {
		t.Fatalf("created = %+v", tok)
	}
	if d := time.Until(*tok.ExpiresAt); d < 719*time.Hour || d > 721*time.Hour {
		t.Errorf("expiry in %v", d)
	}
}

func TestAIToken_scopesAreExactlyTheSidecarSet(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	for _, scopes := range []string{
		"note:read note:write", "*", "note:write:ai/*  backup:write", "note:write:learning/*", "export:read",
	} {
		body := `{"name":"s","scopes":"` + scopes + `","label":"ai","expires_in":"24h"}`
		if code, out := tokenReq(t, srv, body); code != http.StatusBadRequest {
			t.Errorf("scopes %q: status %d (%s), want 400", scopes, code, out)
		}
	}
	if code, out := tokenReq(t, srv, `{"name":"s","scopes":"note:read","label":"robot","expires_in":"24h"}`); code != http.StatusBadRequest {
		t.Errorf("unknown label: %d %s", code, out)
	}
}

func TestAIToken_listShowsLabelAndExpiry(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	mintAI(t, srv, `"expires_in":"24h"`)
	out := get(t, srv, "/n/work/tokens", nil).Body.String()
	if !strings.Contains(out, `"label":"ai"`) || !strings.Contains(out, `"expires_at"`) {
		t.Errorf("list = %s", out)
	}
}

func TestAIToken_expiredTokenIsRefused(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	tok := mintAI(t, srv, `"expires_in":"24h"`)
	hdr := map[string]string{"Authorization": "Bearer " + tok.Token}
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/raw?path=a.md", "", hdr); rec.Code != http.StatusOK {
		t.Fatalf("fresh token = %d", rec.Code)
	}
	srv.tokenClock = func() time.Time { return time.Now().Add(25 * time.Hour) }
	rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/raw?path=a.md", "", hdr)
	if rec.Code != http.StatusUnauthorized || !strings.Contains(rec.Body.String(), "token expired") {
		t.Errorf("expired token = %d %s, want 401 token expired", rec.Code, rec.Body)
	}
}

func TestAIToken_refusedForAnEncryptedNotebook(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	code, out := tokenReq(t, srv, `{"name":"s","scopes":"`+aiScopes+`","label":"ai","expires_in":"24h"}`)
	if code != http.StatusConflict || !strings.Contains(out, "encrypted") {
		t.Errorf("encrypted notebook: %d %s, want 409", code, out)
	}
}

// A token minted before the notebook was encrypted keeps working nowhere
// except the tree, where it can read the flag that tells it to purge.
func TestAIToken_stopsWorkingOnceTheNotebookIsEncrypted(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	tok := mintAI(t, srv, `"expires_in":"24h"`)
	hdr := map[string]string{"Authorization": "Bearer " + tok.Token}
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/raw?path=a.md", "", hdr); rec.Code != http.StatusOK {
		t.Fatalf("plain notebook read = %d", rec.Code)
	}
	enableEnc(t, srv)
	rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/raw?path=a.md", "", hdr)
	if rec.Code != http.StatusForbidden {
		t.Errorf("raw on encrypted = %d %s, want 403", rec.Code, rec.Body)
	}
	rec = doReq(t, srv, http.MethodGet, "/api/v1/n/work/tree", "", hdr)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"encrypted":true`) {
		t.Errorf("tree on encrypted = %d %s, want 200 with encrypted:true", rec.Code, rec.Body)
	}
}

func TestTree_carriesAnExplicitEncryptedFlag(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	tok := mintAI(t, srv, `"expires_in":"24h"`)
	rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/tree", "", map[string]string{"Authorization": "Bearer " + tok.Token})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"encrypted":false`) {
		t.Errorf("tree = %d %s, want an explicit encrypted:false", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("X-Noteroot-Encrypted"); got != "false" {
		t.Errorf("X-Noteroot-Encrypted = %q", got)
	}
}

const validAINote = `---
source: ai
model: test-model
generated_at: 2026-12-08T10:14:03Z
run_id: 0193f2a4
prompt_hash: sha256:abc
question: "why is lease-based election better"
retrieved_from:
  - {path: learning/raft.md, lines: [40, 88], etag: "abc"}
confidence: grounded
tags: [ai, ai-unreviewed]
---

Answer (learning/raft.md:40-88).
`

func aiPut(t *testing.T, srv *Server, tok tokenCreated, path, body string) *http.Response {
	t.Helper()
	rec := doReq(t, srv, http.MethodPut, "/api/v1/n/work/note?path="+path, body,
		map[string]string{"Authorization": "Bearer " + tok.Token, "If-None-Match": "*"})
	return rec.Result()
}

func TestAIToken_writesUnderAIAreFrontmatterValidated(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	tok := mintAI(t, srv, `"expires_in":"24h"`)

	if res := aiPut(t, srv, tok, "ai/ok.md", validAINote); res.StatusCode != http.StatusCreated {
		t.Fatalf("valid note = %d", res.StatusCode)
	}
	// A value with a newline, '---' and ':' written by a YAML encoder stays inside the block.
	quoted := strings.Replace(validAINote, `"why is lease-based election better"`, `"a\n---\nevil: x: y"`, 1)
	if res := aiPut(t, srv, tok, "ai/quoted.md", quoted); res.StatusCode != http.StatusCreated {
		t.Errorf("encoded hostile question = %d, want 201", res.StatusCode)
	}
	// The same text written raw breaks out of the block, or adds a key.
	raw := strings.Replace(validAINote, `question: "why is lease-based election better"`, "question: a\n---\nevil: x", 1)
	cases := map[string]string{
		"no frontmatter":     "just text\n",
		"unterminated block": "---\nsource: ai\n",
		"unknown key":        strings.Replace(validAINote, "confidence:", "evil: yes\nconfidence:", 1),
		"newline breakout":   raw,
		"source not ai":      strings.Replace(validAINote, "source: ai", "source: human", 1),
		"bad confidence":     strings.Replace(validAINote, "grounded", "certain", 1),
		"tags not a list":    strings.Replace(validAINote, "tags: [ai, ai-unreviewed]", "tags: ai", 1),
		"tag with newline":   strings.Replace(validAINote, "[ai, ai-unreviewed]", `["a\nb"]`, 1),
		"missing run_id":     strings.Replace(validAINote, "run_id: 0193f2a4\n", "", 1),
		"nested unknown key": strings.Replace(validAINote, "etag: \"abc\"}", "etag: \"abc\", x: 1}", 1),
		"huge question":      strings.Replace(validAINote, "why is lease-based election better", strings.Repeat("q", 5000), 1),
		"invalid yaml":       strings.Replace(validAINote, "model: test-model", "model: [unclosed", 1),
	}
	for name, body := range cases {
		if res := aiPut(t, srv, tok, "ai/bad.md", body); res.StatusCode != http.StatusUnprocessableEntity {
			t.Errorf("%s: status %d, want 422", name, res.StatusCode)
		}
	}
	// A path that only normalizes into ai/ is validated the same way.
	if res := aiPut(t, srv, tok, "ai/./x/../bad2.md", "no frontmatter"); res.StatusCode != http.StatusUnprocessableEntity {
		t.Errorf("normalized path = %d, want 422", res.StatusCode)
	}
}

func TestAIValidation_leavesOtherWritersAlone(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	plain := issueToken(t, srv, `{"name":"ci","scopes":"note:write"}`)
	if res := aiPut(t, srv, plain, "ai/free.md", "no frontmatter at all\n"); res.StatusCode != http.StatusCreated {
		t.Errorf("ordinary token under ai/ = %d, want 201", res.StatusCode)
	}
	rec := doReq(t, srv, http.MethodPut, "/n/work/note?path=ai/mine.md", "my own note\n", nil)
	if rec.Code != http.StatusCreated {
		t.Errorf("signed-in user under ai/ = %d, want 201", rec.Code)
	}
}
