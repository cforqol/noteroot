package httpapi

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/crypt"
)

type collectionBody struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Query string `json:"query"`
}

func collServer(t *testing.T) *Server {
	t.Helper()
	return newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{
		"a.md":         "---\ntitle: Alpha\n---\nthe quick brown fox\n",
		"deep/b.md":    "another quick note\n",
		"deep/c/d.md":  "slow tortoise\n",
		"unrelated.md": "nothing here\n",
	}))
}

func createColl(t *testing.T, srv *Server, name, query string) collectionBody {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"name": name, "query": query})
	rec := opReq(t, srv, http.MethodPost, "/n/work/collections", string(body))
	if rec.Code != http.StatusCreated {
		t.Fatalf("create = %d %s", rec.Code, rec.Body)
	}
	var c collectionBody
	decodeJSON(t, rec, &c)
	return c
}

func TestCollections_createListUpdateDelete(t *testing.T) {
	srv := collServer(t)
	if rec := get(t, srv, "/n/work/collections", nil); rec.Code != http.StatusOK ||
		!strings.Contains(rec.Body.String(), `"collections":[]`) {
		t.Fatalf("empty list = %d %s", rec.Code, rec.Body)
	}
	c := createColl(t, srv, " Quick ", " quick ")
	if c.ID == "" || c.Name != "Quick" || c.Query != "quick" {
		t.Fatalf("created %+v", c)
	}
	var list struct {
		Collections []collectionBody `json:"collections"`
	}
	decodeJSON(t, get(t, srv, "/n/work/collections", nil), &list)
	if len(list.Collections) != 1 || list.Collections[0] != c {
		t.Fatalf("list = %+v", list)
	}

	rec := opReq(t, srv, http.MethodPatch, "/n/work/collections/"+c.ID, `{"name":"Fast"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rename = %d %s", rec.Code, rec.Body)
	}
	var got collectionBody
	decodeJSON(t, rec, &got)
	if got.Name != "Fast" || got.Query != "quick" || got.ID != c.ID {
		t.Fatalf("renamed %+v", got)
	}
	rec = opReq(t, srv, http.MethodPatch, "/n/work/collections/"+c.ID, `{"query":"tortoise"}`)
	decodeJSON(t, rec, &got)
	if rec.Code != http.StatusOK || got.Query != "tortoise" || got.Name != "Fast" {
		t.Fatalf("edit query = %d %+v", rec.Code, got)
	}

	if rec := opReq(t, srv, http.MethodDelete, "/n/work/collections/"+c.ID, ""); rec.Code != http.StatusNoContent {
		t.Fatalf("delete = %d %s", rec.Code, rec.Body)
	}
	if rec := opReq(t, srv, http.MethodDelete, "/n/work/collections/"+c.ID, ""); rec.Code != http.StatusNotFound {
		t.Fatalf("second delete = %d", rec.Code)
	}
	decodeJSON(t, get(t, srv, "/n/work/collections", nil), &list)
	if len(list.Collections) != 0 {
		t.Fatalf("list after delete = %+v", list)
	}
}

func TestCollections_validationAndErrors(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "One", "quick")
	cases := []struct {
		name, method, target, body string
		want                       int
	}{
		{"empty name", http.MethodPost, "/n/work/collections", `{"name":" ","query":"q"}`, http.StatusBadRequest},
		{"empty query", http.MethodPost, "/n/work/collections", `{"name":"x","query":""}`, http.StatusBadRequest},
		{"bad json", http.MethodPost, "/n/work/collections", `{`, http.StatusBadRequest},
		{"unknown field", http.MethodPost, "/n/work/collections", `{"name":"x","query":"q","evil":1}`, http.StatusBadRequest},
		{"duplicate", http.MethodPost, "/n/work/collections", `{"name":"ONE","query":"q"}`, http.StatusConflict},
		{"patch nothing", http.MethodPatch, "/n/work/collections/" + c.ID, `{}`, http.StatusBadRequest},
		{"patch bad json", http.MethodPatch, "/n/work/collections/" + c.ID, `[`, http.StatusBadRequest},
		{"patch unknown", http.MethodPatch, "/n/work/collections/nope", `{"name":"y"}`, http.StatusNotFound},
		{"unknown notebook list", http.MethodGet, "/n/nope/collections", ``, http.StatusNotFound},
		{"unknown notebook create", http.MethodPost, "/n/nope/collections", `{"name":"x","query":"q"}`, http.StatusNotFound},
		{"unknown notebook patch", http.MethodPatch, "/n/nope/collections/x", `{"name":"x"}`, http.StatusNotFound},
		{"unknown notebook delete", http.MethodDelete, "/n/nope/collections/x", ``, http.StatusNotFound},
		{"unknown notebook notes", http.MethodGet, "/n/nope/collections/x/notes", ``, http.StatusNotFound},
		{"notes unknown id", http.MethodGet, "/n/work/collections/nope/notes", ``, http.StatusNotFound},
	}
	for _, tc := range cases {
		if rec := opReq(t, srv, tc.method, tc.target, tc.body); rec.Code != tc.want {
			t.Errorf("%s: %d %s, want %d", tc.name, rec.Code, rec.Body, tc.want)
		}
	}
}

func TestCollections_tooManyIs409(t *testing.T) {
	srv := collServer(t)
	for i := 0; i < 200; i++ {
		createColl(t, srv, "c"+strings.Repeat("x", i%7)+string(rune('A'+i%26))+strings.Repeat("y", i/26), "q")
	}
	rec := opReq(t, srv, http.MethodPost, "/n/work/collections", `{"name":"extra","query":"q"}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("over the limit = %d %s", rec.Code, rec.Body)
	}
}

type hitsBody struct {
	Query string `json:"query"`
	Hits  []struct {
		Path string `json:"path"`
	} `json:"hits"`
	Collection collectionBody `json:"collection"`
}

// Evaluating a collection equals the search run with the same query and
// limit, and a note in any folder can appear.
func TestCollections_evaluateEqualsSearch(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "Quick", "quick")

	var viaColl, viaSearch hitsBody
	rec := get(t, srv, "/n/work/collections/"+c.ID+"/notes", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("evaluate = %d %s", rec.Code, rec.Body)
	}
	decodeJSON(t, rec, &viaColl)
	decodeJSON(t, get(t, srv, "/n/work/search?q="+url.QueryEscape("quick"), nil), &viaSearch)
	if len(viaColl.Hits) != 2 || len(viaColl.Hits) != len(viaSearch.Hits) {
		t.Fatalf("collection %+v, search %+v", viaColl.Hits, viaSearch.Hits)
	}
	for i := range viaColl.Hits {
		if viaColl.Hits[i] != viaSearch.Hits[i] {
			t.Fatalf("hit %d differs: %+v vs %+v", i, viaColl.Hits[i], viaSearch.Hits[i])
		}
	}
	if viaColl.Collection != c || viaColl.Query != "quick" {
		t.Fatalf("envelope %+v", viaColl)
	}
	var inFolder bool
	for _, h := range viaColl.Hits {
		inFolder = inFolder || strings.HasPrefix(h.Path, "deep/")
	}
	if !inFolder {
		t.Fatalf("a note in a folder did not match: %+v", viaColl.Hits)
	}

	decodeJSON(t, get(t, srv, "/n/work/collections/"+c.ID+"/notes?limit=1", nil), &viaColl)
	decodeJSON(t, get(t, srv, "/n/work/search?limit=1&q=quick", nil), &viaSearch)
	if len(viaColl.Hits) != 1 || viaColl.Hits[0] != viaSearch.Hits[0] {
		t.Fatalf("limit not applied: %+v", viaColl.Hits)
	}
}

func TestCollections_evaluateFollowsTheNotes(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "Quick", "quick")
	putAt(t, srv, "fresh.md", "a quick addition\n")
	var out hitsBody
	decodeJSON(t, get(t, srv, "/n/work/collections/"+c.ID+"/notes", nil), &out)
	if len(out.Hits) != 3 {
		t.Fatalf("new note missing: %+v", out.Hits)
	}
}

func TestCollections_noMatchIsEmptyNotAnError(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "None", "zzzznomatch")
	rec := get(t, srv, "/n/work/collections/"+c.ID+"/notes", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"hits":[]`) {
		t.Fatalf("no match = %d %s", rec.Code, rec.Body)
	}
}

// An invalid query answers the way search does.
func TestCollections_invalidQueryAnswersLikeSearch(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "Broken", `"unterminated`)
	want := get(t, srv, "/n/work/search?q="+url.QueryEscape(`"unterminated`), nil)
	got := get(t, srv, "/n/work/collections/"+c.ID+"/notes", nil)
	if got.Code != want.Code || got.Code != http.StatusBadRequest {
		t.Fatalf("collection %d %s, search %d %s", got.Code, got.Body, want.Code, want.Body)
	}
}

func TestCollections_survivesStateDBRebuild(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "Keep", "quick")
	nb, _ := srv.reg.Get("work")
	for _, p := range []string{nb.Layout.StateDB(), nb.Layout.IndexDB()} {
		_ = os.Remove(p)
	}
	var list struct {
		Collections []collectionBody `json:"collections"`
	}
	decodeJSON(t, get(t, srv, "/n/work/collections", nil), &list)
	if len(list.Collections) != 1 || list.Collections[0] != c {
		t.Fatalf("list after rebuild = %+v", list)
	}
}

func TestCollections_corruptFileIsAServerErrorNotEmpty(t *testing.T) {
	srv := collServer(t)
	nb, _ := srv.reg.Get("work")
	if err := os.MkdirAll(nb.Layout.App(), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nb.Layout.Collections(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rec := get(t, srv, "/n/work/collections", nil); rec.Code < 500 {
		t.Fatalf("corrupt file = %d %s", rec.Code, rec.Body)
	}
	if rec := opReq(t, srv, http.MethodPost, "/n/work/collections", `{"name":"x","query":"q"}`); rec.Code < 500 {
		t.Fatalf("create over corrupt file = %d", rec.Code)
	}
	if raw, _ := os.ReadFile(nb.Layout.Collections()); string(raw) != "{broken" {
		t.Fatal("the corrupt file was overwritten")
	}
}

// Logs and request lines carry ids and counts, never a name or a query.
func TestCollections_logsCarryNoNamesOrQueries(t *testing.T) {
	srv := collServer(t)
	var buf bytes.Buffer
	srv.log = slog.New(slog.NewTextHandler(lockedWriter{&buf}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c := createColl(t, srv, "zebra-name", "zebraquery")
	opReq(t, srv, http.MethodPatch, "/n/work/collections/"+c.ID, `{"name":"zebra-two","query":"zebraqtwo"}`)
	get(t, srv, "/n/work/collections/"+c.ID+"/notes", nil)
	opReq(t, srv, http.MethodDelete, "/n/work/collections/"+c.ID, "")
	out := string(lockedBytes(&buf))
	if strings.Contains(out, "zebra") {
		t.Fatalf("log leaks a name or query:\n%s", out)
	}
	for _, ev := range []string{"collection created", "collection updated", "collection deleted", "collection evaluated"} {
		if !strings.Contains(out, ev) || !strings.Contains(out, c.ID) {
			t.Errorf("missing log event %q in:\n%s", ev, out)
		}
	}
}

func TestCollections_encryptedNotebook(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "quick fox TOP-SECRET\n"})
	enableEnc(t, srv)
	c := createColl(t, srv, "zebra-name", "quick")
	nb, _ := srv.reg.Get("work")
	raw, _ := os.ReadFile(nb.Layout.Collections())
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("zebra")) {
		t.Fatal("collections file is readable on disk")
	}
	var out hitsBody
	decodeJSON(t, get(t, srv, "/n/work/collections/"+c.ID+"/notes", nil), &out)
	if len(out.Hits) != 1 {
		t.Fatalf("unlocked evaluate = %+v", out)
	}

	if rec := postJSON(t, srv, "/n/work/encryption/lock", ``); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d", rec.Code)
	}
	for _, tc := range []struct{ method, target, body string }{
		{http.MethodGet, "/n/work/collections", ""},
		{http.MethodPost, "/n/work/collections", `{"name":"x","query":"q"}`},
		{http.MethodPatch, "/n/work/collections/" + c.ID, `{"name":"y"}`},
		{http.MethodDelete, "/n/work/collections/" + c.ID, ""},
		{http.MethodGet, "/n/work/collections/" + c.ID + "/notes", ""},
	} {
		rec := opReq(t, srv, tc.method, tc.target, tc.body)
		if rec.Code != http.StatusLocked || strings.Contains(rec.Body.String(), "zebra") {
			t.Errorf("%s %s while locked = %d %s", tc.method, tc.target, rec.Code, rec.Body)
		}
	}
}

func TestCollections_bearerScopes(t *testing.T) {
	srv := collServer(t)
	c := createColl(t, srv, "Quick", "quick")
	ro := issueToken(t, srv, `{"name":"ro","scopes":"collections:read"}`)
	rw := issueToken(t, srv, `{"name":"rw","scopes":"collections:read collections:write search:read"}`)
	hro := map[string]string{"Authorization": "Bearer " + ro.Token}
	hrw := map[string]string{"Authorization": "Bearer " + rw.Token}

	if rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/collections", "", hro); rec.Code != http.StatusOK {
		t.Errorf("read list = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, srv, http.MethodPost, "/api/v1/n/work/collections", `{"name":"n","query":"q"}`, hro); rec.Code != http.StatusForbidden {
		t.Errorf("read-only create = %d, want 403", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodPatch, "/api/v1/n/work/collections/"+c.ID, `{"name":"n"}`, hro); rec.Code != http.StatusForbidden {
		t.Errorf("read-only patch = %d, want 403", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodDelete, "/api/v1/n/work/collections/"+c.ID, "", hro); rec.Code != http.StatusForbidden {
		t.Errorf("read-only delete = %d, want 403", rec.Code)
	}
	// Evaluating reads note text, so it needs the search scope as well.
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/collections/"+c.ID+"/notes", "", hro); rec.Code != http.StatusForbidden {
		t.Errorf("evaluate without search:read = %d, want 403", rec.Code)
	}
	if rec := doReq(t, srv, http.MethodGet, "/api/v1/n/work/collections/"+c.ID+"/notes", "", hrw); rec.Code != http.StatusOK {
		t.Errorf("evaluate with search:read = %d %s", rec.Code, rec.Body)
	}
	if rec := doReq(t, srv, http.MethodPost, "/api/v1/n/work/collections", `{"name":"n2","query":"q"}`, hrw); rec.Code != http.StatusCreated {
		t.Errorf("write create = %d %s", rec.Code, rec.Body)
	}
}

func TestCollections_sessionRoutesNeedLoginInLoginMode(t *testing.T) {
	srv := newTestServer(t, config.AuthLogin, notesFixture(t, map[string]string{"a.md": "x"}))
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		rr := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rr, httptest.NewRequest(m, "/n/work/collections", nil))
		if rr.Code != http.StatusUnauthorized && rr.Code != http.StatusFound && rr.Code != http.StatusForbidden {
			t.Errorf("%s without a session = %d", m, rr.Code)
		}
	}
}
