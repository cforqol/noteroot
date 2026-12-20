package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/platform"
)

func issueToken(t *testing.T, srv *Server, body string) tokenCreated {
	t.Helper()
	return issueTokenFor(t, srv, "work", body)
}

func issueTokenFor(t *testing.T, srv *Server, slug, body string) tokenCreated {
	t.Helper()
	rec := doReq(t, srv, http.MethodPost, "/n/"+slug+"/tokens", body,
		map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /tokens status = %d, body=%s", rec.Code, rec.Body)
	}
	var out tokenCreated
	if err := json.NewDecoder(rec.Body).Decode(&out); err != nil {
		t.Fatalf("decode create response: %v", err)
	}
	if out.Token == "" || out.ID == "" {
		t.Fatalf("create response incomplete: %+v", out)
	}
	return out
}

func TestTokens_issueUseRevoke(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "hello"}))

	tok := issueToken(t, srv, `{"name":"ci","scopes":"note:read note:write"}`)
	if len(tok.Scopes) != 2 {
		t.Errorf("scopes = %v", tok.Scopes)
	}

	bearer := map[string]string{"Authorization": "Bearer " + tok.Token}

	// Read works.
	got := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", bearer)
	if got.Code != http.StatusOK {
		t.Fatalf("GET note = %d, body=%s", got.Code, got.Body)
	}

	// Write works and is attributed to the token.
	put := doReq(t, srv, http.MethodPut, "/api/v1/n/work/note?path=a.md",
		"rewritten\n", bearer)
	if put.Code != http.StatusOK && put.Code != http.StatusCreated {
		t.Fatalf("PUT note = %d, body=%s", put.Code, put.Body)
	}

	// No credential / garbage credential → 401 (same shape for both).
	for _, hdr := range []map[string]string{
		nil,
		{"Authorization": "Bearer wrong"},
		{"Authorization": "Basic dXNlcjpwYXNz"},
		// Forward-auth identity is not a credential on /api/v1.
		{"X-Auth-User": "alice"},
	} {
		rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", hdr)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("headers %v → status %d, want 401", hdr, rec.Code)
		}
	}

	// Revocation kills it.
	rev := doReq(t, srv, http.MethodDelete, "/n/work/tokens?id="+tok.ID, "", nil)
	if rev.Code != http.StatusOK {
		t.Fatalf("revoke = %d, body=%s", rev.Code, rev.Body)
	}
	after := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", bearer)
	if after.Code != http.StatusUnauthorized {
		t.Errorf("revoked token status = %d, want 401", after.Code)
	}
}

func TestTokens_scopeEnforcement(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{
		"a.md":          "top",
		"projects/x.md": "in projects",
	}))

	// Read-only token cannot write.
	ro := issueToken(t, srv, `{"name":"ro","scopes":"note:read"}`)
	h := map[string]string{"Authorization": "Bearer " + ro.Token}
	put := doReq(t, srv, http.MethodPut, "/api/v1/n/work/note?path=a.md", "nope\n", h)
	if put.Code != http.StatusForbidden {
		t.Errorf("read-only PUT = %d, want 403", put.Code)
	}
	get := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", h)
	if get.Code != http.StatusOK {
		t.Errorf("read GET = %d, want 200", get.Code)
	}
	// Search is a different resource: not granted.
	srch := doReq(t, srv, http.MethodGet, "/api/v1/n/work/search?q=top", "", h)
	if srch.Code != http.StatusForbidden {
		t.Errorf("search with note:read = %d, want 403", srch.Code)
	}

	// Qualified token: subtree only.
	sub := issueToken(t, srv, `{"name":"proj","scopes":"note:read:projects/*"}`)
	hs := map[string]string{"Authorization": "Bearer " + sub.Token}
	in := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=projects/x.md", "", hs)
	if in.Code != http.StatusOK {
		t.Errorf("projects/ read = %d, want 200", in.Code)
	}
	out := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", hs)
	if out.Code != http.StatusForbidden {
		t.Errorf("outside-qualifier read = %d, want 403", out.Code)
	}
}

// A qualifier is matched against the path the vault will actually
// touch, not the raw query string: "projects/../a.md" must not satisfy
// "projects/*" and then resolve to a.md.
func TestTokens_qualifierCannotBeEscapedWithDotDot(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{
		"a.md":          "top",
		"projects/x.md": "in projects",
	}))
	tok := issueToken(t, srv, `{"name":"proj","scopes":"note:read:projects/* note:write:projects/*"}`)
	h := map[string]string{"Authorization": "Bearer " + tok.Token}

	for _, p := range []string{
		"projects/../a.md",
		"projects/..%5Ca.md", // backslash is a separator to the vault
		"projects/./../a.md",
		"projects//../a.md",
		"projects/../../a.md", // escapes the vault: not normalizable at all
	} {
		get := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path="+p, "", h)
		if get.Code != http.StatusForbidden {
			t.Errorf("GET ?path=%s = %d, want 403", p, get.Code)
		}
		put := doReq(t, srv, http.MethodPut, "/api/v1/n/work/note?path="+p, "pwned\n", h)
		if put.Code != http.StatusForbidden {
			t.Errorf("PUT ?path=%s = %d, want 403", p, put.Code)
		}
	}

	// An unqualified grant still reaches the handler, which owns the 400
	// for a path that escapes the vault.
	unq := map[string]string{"Authorization": "Bearer " + issueToken(t, srv,
		`{"name":"unq","scopes":"note:read"}`).Token}
	if got := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=../a.md", "", unq); got.Code != http.StatusBadRequest {
		t.Errorf("unqualified escape = %d, want 400", got.Code)
	}

	// The outside note is untouched, and a clean in-scope path still works.
	own := map[string]string{"Authorization": "Bearer " + issueToken(t, srv,
		`{"name":"all","scopes":"note:read"}`).Token}
	if got := doReq(t, srv, http.MethodGet, "/api/v1/n/work/raw?path=a.md", "", own); got.Body.String() != "top" {
		t.Errorf("a.md = %q, want unchanged", got.Body.String())
	}
	if ok := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=projects/x.md", "", h); ok.Code != http.StatusOK {
		t.Errorf("in-scope read = %d, want 200", ok.Code)
	}
}

func TestTokens_apiWriteLandsInAuditAsToken(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	nb, _ := srv.reg.Get("work")

	var actor string
	srv.plat.Bus("work").Subscribe(platform.Subscription{
		ID: "audit-check",
		Handler: func(_ context.Context, ev platform.Event) {
			if ev.Type == "note.write" {
				actor = ev.Actor
			}
		},
	})

	tok := issueToken(t, srv, `{"name":"writer","scopes":"*:*"}`)
	put := doReq(t, srv, http.MethodPut, "/api/v1/n/work/note?path=a.md", "via token\n",
		map[string]string{"Authorization": "Bearer " + tok.Token})
	if put.Code != http.StatusOK && put.Code != http.StatusCreated {
		t.Fatalf("PUT = %d, body=%s", put.Code, put.Body)
	}
	srv.plat.Bus("work").Flush()
	if actor != "token:writer" {
		t.Errorf("bus actor = %q, want token:writer", actor)
	}

	db, _, err := platform.Open(context.Background(), nb.Layout.PlatformDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	entries, err := db.AuditQuery(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.Action == "note.write" && e.Actor == "token:writer" {
			found = true
		}
		if strings.HasPrefix(e.Action, "token.") && e.Actor != "" {
			t.Errorf("token lifecycle actor = %q, action %q", e.Actor, e.Action)
		}
	}
	if !found {
		t.Errorf("no note.write by token:writer in audit: %+v", entries)
	}
}

func TestTokens_listAndValidation(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	issueToken(t, srv, `{"name":"listed","scopes":"note:read"}`)

	// List: metadata only — no hash, no secret, ever.
	list := doReq(t, srv, http.MethodGet, "/n/work/tokens", "", nil)
	if list.Code != http.StatusOK {
		t.Fatalf("list = %d, body=%s", list.Code, list.Body)
	}
	body := list.Body.String()
	if strings.Contains(body, "hash") || strings.Contains(body, "nrk_") {
		t.Errorf("list leaks secret material: %s", body)
	}
	if !strings.Contains(body, "listed") || !strings.Contains(body, "note:read") {
		t.Errorf("list missing expected fields: %s", body)
	}

	// Validation.
	bad := []string{
		`{"name":"x","scopes":"note"}`,
		`{"name":"x","scopes":"note:exec"}`,
		`{"name":"","scopes":"note:read"}`,
		`{"name":"x","scopes":""}`,
		`{not json}`,
	}
	for _, b := range bad {
		rec := doReq(t, srv, http.MethodPost, "/n/work/tokens", b,
			map[string]string{"Content-Type": "application/json"})
		if rec.Code != http.StatusBadRequest {
			t.Errorf("create %s → %d, want 400", b, rec.Code)
		}
	}

	// Unknown-id revoke is 404; id-less revoke is 400.
	if rec := doReq(t, srv, http.MethodDelete, "/n/work/tokens?id=nope", "", nil); rec.Code != http.StatusNotFound {
		t.Errorf("revoke unknown = %d, want 404", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodDelete, "/n/work/tokens", "", nil); rec.Code != http.StatusBadRequest {
		t.Errorf("revoke without id = %d, want 400", rec.Code)
	}
}

// The note archive export is authorized as export:read with the raw
// ?path= as qualifier; it must be canonicalized like note paths or
// "projects/../secret.md" satisfies "projects/*" and exports secret.md.
func TestTokens_exportArchiveQualifierCannotBeEscaped(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{
		"secret.md":     "top secret",
		"projects/x.md": "in projects",
	}))
	tok := issueToken(t, srv, `{"name":"exp","scopes":"export:read:projects/*"}`)
	h := map[string]string{"Authorization": "Bearer " + tok.Token}
	const base = "/api/v1/n/work/note/export/archive?path="

	for _, p := range []string{
		"projects/../secret.md",
		"projects/..%5Csecret.md",
		"projects/./../secret.md",
		"projects//../secret.md",
		"projects/../../secret.md",
	} {
		got := doReq(t, srv, http.MethodGet, base+p, "", h)
		if got.Code != http.StatusForbidden {
			t.Errorf("export ?path=%s = %d, want 403", p, got.Code)
		}
	}
	if ok := doReq(t, srv, http.MethodGet, base+"projects/x.md", "", h); ok.Code != http.StatusOK {
		t.Errorf("in-scope export = %d, want 200", ok.Code)
	}
}

func TestTokens_duplicateName409(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "hello"}))
	issueToken(t, srv, `{"name":"ci","scopes":"note:read"}`)
	rec := doReq(t, srv, http.MethodPost, "/n/work/tokens",
		`{"name":"ci","scopes":"note:read"}`,
		map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusConflict {
		t.Errorf("duplicate name status = %d, want 409 (body=%s)", rec.Code, rec.Body)
	}
}

// A companion clipper (#174) uploads the images of a page with a token that
// may only write resources and notes, never read the notebook.
func TestTokens_resourceUpload(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	clip := issueToken(t, srv, `{"name":"clipper","scopes":"resources:write note:write:clips/*"}`)
	h := map[string]string{"Authorization": "Bearer " + clip.Token, "Content-Type": "image/png"}

	rec := doReq(t, srv, http.MethodPost, "/api/v1/n/work/resources?filename=pic.png", "PNGDATA", h)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("upload with resources:write = %d: %s", rec.Code, rec.Body)
	}
	var up struct {
		SHA string `json:"sha"`
	}
	if err := json.NewDecoder(rec.Body).Decode(&up); err != nil || up.SHA == "" {
		t.Fatalf("upload answer: %v %+v", err, up)
	}
	// the same bytes again are the same resource
	again := doReq(t, srv, http.MethodPost, "/api/v1/n/work/resources?filename=other.png", "PNGDATA", h)
	var up2 struct {
		SHA string `json:"sha"`
	}
	_ = json.NewDecoder(again.Body).Decode(&up2)
	if up2.SHA != up.SHA {
		t.Errorf("same bytes gave %q then %q", up.SHA, up2.SHA)
	}
	// the token cannot read resources or notes it was not given
	if got := doReq(t, srv, http.MethodGet, "/api/v1/n/work/resources/"+up.SHA, "", h).Code; got != http.StatusForbidden {
		t.Errorf("read with a write-only token = %d, want 403", got)
	}
	if got := doReq(t, srv, http.MethodGet, "/api/v1/n/work/note?path=a.md", "", h).Code; got != http.StatusForbidden {
		t.Errorf("note read = %d, want 403", got)
	}
	// and the clip note lands inside its qualified subtree only
	put := func(path string) int {
		return doReq(t, srv, http.MethodPut, "/api/v1/n/work/note?path="+path, "# clip\n![pic](/n/work/resources/"+up.SHA+")\n", map[string]string{"Authorization": "Bearer " + clip.Token}).Code
	}
	if got := put("clips/page.md"); got != http.StatusOK && got != http.StatusCreated {
		t.Errorf("clip note = %d", got)
	}
	if got := put("a.md"); got != http.StatusForbidden {
		t.Errorf("note outside clips/ = %d, want 403", got)
	}
}

func TestTokens_resourceUploadNeedsTheScope(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{"a.md": "x"}))
	for name, scopes := range map[string]string{"read only": "resources:read", "notes only": "note:write", "other resource": "tree:read"} {
		tok := issueToken(t, srv, `{"name":"`+strings.ReplaceAll(name, " ", "-")+`","scopes":"`+scopes+`"}`)
		rec := doReq(t, srv, http.MethodPost, "/api/v1/n/work/resources?filename=p.png", "PNGDATA",
			map[string]string{"Authorization": "Bearer " + tok.Token, "Content-Type": "image/png"})
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s: upload = %d, want 403", name, rec.Code)
		}
	}
	if got := doReq(t, srv, http.MethodPost, "/api/v1/n/work/resources?filename=p.png", "PNGDATA", map[string]string{"Content-Type": "image/png"}).Code; got != http.StatusUnauthorized {
		t.Errorf("no token = %d, want 401", got)
	}
	bad := doReq(t, srv, http.MethodPost, "/api/v1/n/work/resources?filename=p.png", "PNGDATA",
		map[string]string{"Authorization": "Bearer nope", "Content-Type": "image/png"})
	if bad.Code != http.StatusUnauthorized {
		t.Errorf("bad token = %d, want 401", bad.Code)
	}
}
