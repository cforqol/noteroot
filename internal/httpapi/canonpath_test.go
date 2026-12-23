package httpapi

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/config"
	"noteroot/internal/vault"
)

// SEC-11 / SEC-10: a lock is looked up on the path the vault resolves, so no
// spelling of a locked path may answer anything but what the canonical spelling
// answers (423, or 404 for a hidden comment) — never the content.

const canonSecret = "CANONSECRETBODY"

func canonFiles() map[string]string {
	f := lockedNoteFiles()
	f["a/secret.md"] = "---\ntitle: S\n---\n" + canonSecret + " [[" + cmtA + "|" + cmtSecretQuote + "]]\n"
	f["f/secret.md"] = "---\ntitle: F\n---\n" + canonSecret + "\n"
	f["a/open.md"] = "---\ntitle: O\n---\nopen text [[" + cmtB + "|plain]]\n"
	return f
}

// newCanonClient is newLockClient on a server whose notebook breaker cannot
// open: a 500 on an odd spelling would otherwise answer 503 to every later
// request of the matrix and mask what they return. A 500 is not in refused(),
// so it still fails the test that caused it.
func newCanonClient(t *testing.T, files map[string]string) *lockClient {
	t.Helper()
	cfg := config.Config{
		DataDir:          filepath.Join(t.TempDir(), "data"),
		ListenAddr:       ":0",
		LogLevel:         "info",
		AuthMode:         config.AuthNone,
		BreakerThreshold: 1 << 20,
	}
	return &lockClient{t: t, srv: stopBackgroundOnCleanup(t, New(cfg, newTestLogger(), notesFixture(t, files)))}
}

// variants spells dir/file in every way the vault would (or would not) read as
// the same file.
func variants(dir, file string) []string {
	p := dir + "/" + file
	return []string{
		p,
		dir + "/./" + file,
		"./" + p,
		dir + "//" + file,
		dir + "///" + file,
		p + " ",
		" " + p,
		p + "\t",
		"\t" + p,
		p + "\n",
		"\n" + p,
		p + "\r\n",
		dir + `\` + file,
		strings.ReplaceAll(p, "/", `\`),
		dir + "/x/../" + file,
		dir + "/../" + dir + "/" + file,
		dir + "/" + file + "/.",
		// a trailing slash is not a folder form for a note (SEC-13): the
		// vault resolves each of these to the file itself
		p + "/",
		p + "/./",
		p + "//",
		p + "/ ",
		p + "/x/../",
		p + `\`,
		p + `\\`,
		"./" + p + "/",
		dir + "//" + file + "/",
		dir + "/./" + file + " ",
		dir + "/%2e/" + file,
		dir + "/%252e/" + file,
		"../" + p,
		"/" + p,
		p + "\x00",
		dir + "/ " + file,
		dir + " /" + file,
		strings.ToUpper(dir) + "/" + file, // another file on a case-sensitive disk
	}
}

var (
	gitRoute = map[string]bool{"history": true, "diff": true, "versions": true}
	mutates  = map[string]bool{"put": true, "delete": true, "editlock": true, "move-from": true, "move-to": true}
)

// sameFile reports whether the vault resolves spelling v to want.
func sameFile(v, want string) bool {
	c, err := canonPath(v)
	return err == nil && c == want
}

type canonRoute struct {
	name   string
	method string
	url    func(p string) string
	body   func(p string) string
}

func pathQuery(route string) func(string) string {
	return func(p string) string { return route + "?path=" + url.QueryEscape(p) }
}

func canonRoutes() []canonRoute {
	h := strings.Repeat("a", 40)
	return []canonRoute{
		{"note", http.MethodGet, pathQuery("/n/work/note"), nil},
		{"raw", http.MethodGet, pathQuery("/n/work/raw"), nil},
		{"history", http.MethodGet, pathQuery("/n/work/note/history"), nil},
		{"diff", http.MethodGet, func(p string) string {
			return "/n/work/note/diff?from=" + h + "&to=" + h + "&path=" + url.QueryEscape(p)
		}, nil},
		{"versions", http.MethodGet, func(p string) string {
			return "/n/work/note/history?before=" + h + "&path=" + url.QueryEscape(p)
		}, nil},
		{"export", http.MethodGet, pathQuery("/n/work/note/export"), nil},
		{"archive", http.MethodGet, pathQuery("/n/work/note/export/archive"), nil},
		{"selection", http.MethodGet, pathQuery("/n/work/export/selection"), nil},
		{"put", http.MethodPut, pathQuery("/n/work/note"), func(string) string { return "overwritten\n" }},
		{"delete", http.MethodDelete, pathQuery("/n/work/note"), nil},
		{"editlock", http.MethodPut, pathQuery("/n/work/lock"), nil},
		{"move-from", http.MethodPatch, func(string) string { return "/n/work/note" }, func(p string) string {
			return `{"from":` + jsonStr(p) + `,"to":"moved.md"}`
		}},
		{"move-to", http.MethodPatch, func(string) string { return "/n/work/note" }, func(p string) string {
			return `{"from":"a/open.md","to":` + jsonStr(p) + `}`
		}},
	}
}

func jsonStr(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20:
			b.WriteString(`\u00`)
			b.WriteString(string("0123456789abcdef"[r>>4]))
			b.WriteString(string("0123456789abcdef"[r&15]))
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func refused(code int) bool {
	return code == http.StatusLocked || code == http.StatusNotFound || code == http.StatusBadRequest
}

// assertNoSpellingLeak runs every route with every variant and fails on any answer
// that is not a refusal, or that carries the secret.
func assertNoSpellingLeak(t *testing.T, c *lockClient, dir, file string) {
	t.Helper()
	want := dir + "/" + file
	for _, rt := range canonRoutes() {
		for _, v := range variants(dir, file) {
			// A spelling of another file (a literal "%2e" segment, a space
			// inside a name, another case) is a different, absent file: it
			// must not leak either, but writing it or asking git about it is
			// not the lock's business and could trip the notebook breaker.
			if !sameFile(v, want) && (mutates[rt.name] || gitRoute[rt.name]) {
				continue
			}
			rec := c.do(rt.method, rt.url(v), func() string {
				if rt.body == nil {
					return ""
				}
				return rt.body(v)
			}(), map[string]string{"Origin": "http://example.com"})
			if !refused(rec.Code) || strings.Contains(rec.Body.String(), canonSecret) || strings.Contains(rec.Body.String(), cmtSecretQuote) {
				t.Errorf("%s %q = %d %.120s", rt.name, v, rec.Code, rec.Body)
			}
		}
	}
}

func assertVaultIntact(t *testing.T, c *lockClient, rel, want string) {
	t.Helper()
	nb, _ := c.srv.reg.Get("work")
	b, err := os.ReadFile(filepath.Join(nb.Layout.Vault(), filepath.FromSlash(rel)))
	if err != nil || !strings.Contains(string(b), want) {
		t.Fatalf("%s changed: %v %q", rel, err, b)
	}
}

func TestCanonPath_noteLockHoldsForEverySpelling(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	if rec := c.note("a/secret.md"); rec.Code != http.StatusLocked {
		t.Fatalf("canonical = %d", rec.Code)
	}
	assertNoSpellingLeak(t, c, "a", "secret.md")
	assertVaultIntact(t, c, "a/secret.md", canonSecret)
	// the neighbour is not over-blocked by the normalisation
	for _, p := range []string{"a/./open.md", "a//open.md", " a/open.md ", `a\open.md`, "a/x/../open.md"} {
		if rec := c.note(p); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "open text") && !strings.Contains(rec.Body.String(), "a/open.md") {
			t.Errorf("unlocked note via %q = %d", p, rec.Code)
		}
	}
}

func TestCanonPath_folderLockHoldsForEverySpelling(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("f", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	if rec := c.note("f/secret.md"); rec.Code != http.StatusLocked {
		t.Fatalf("canonical = %d", rec.Code)
	}
	assertNoSpellingLeak(t, c, "f", "secret.md")
	assertVaultIntact(t, c, "f/secret.md", canonSecret)
}

func TestCanonPath_notebookLockHoldsForEverySpelling(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("", "notebook", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	if rec := c.note("a/secret.md"); rec.Code != http.StatusLocked {
		t.Fatalf("canonical = %d", rec.Code)
	}
	assertNoSpellingLeak(t, c, "a", "secret.md")
	assertNoSpellingLeak(t, c, "f", "secret.md")
	assertVaultIntact(t, c, "a/secret.md", canonSecret)
}

// SEC-13: the comment of a locked note is hidden through every route and
// spelling, including the ones with a trailing slash.
func TestCanonPath_commentPathHoldsForEverySpellingOnEveryRoute(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	cp := "a/_comments/" + cmtA + ".md"
	if n, _ := c.readAll(cp); n != http.StatusNotFound {
		t.Fatalf("canonical comment = %d", n)
	}
	assertNoSpellingLeak(t, c, "a/_comments", cmtA+".md")
	assertVaultIntact(t, c, cp, cmtSecretQuote)
	assertVaultIntact(t, c, "a/secret.md", canonSecret)
}

// SEC-13: a note lock answers the same for the trailing-slash spellings as for
// the plain path, on the routes that take the path from the query and from a
// JSON body, and through the built handler (the middleware included).
func TestCanonPath_trailingSlashIsNotAFolderFormOfANote(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatalf("set lock = %d", rec.Code)
	}
	for _, p := range []string{"a/secret.md/", "a/secret.md/./", "a/secret.md//", "a/secret.md/ ", "a/secret.md/x/../", `a\secret.md\`} {
		for _, rt := range canonRoutes() {
			rec := c.do(rt.method, rt.url(p), func() string {
				if rt.body == nil {
					return ""
				}
				return rt.body(p)
			}(), map[string]string{"Origin": "http://example.com"})
			if rec.Code == http.StatusInternalServerError {
				t.Errorf("%s %q = 500: an odd spelling must be answered, not fail in git", rt.name, p)
			}
			// selection skips what is locked (404 nothing to export) and the
			// edit lock route needs a holder (400): both refuse, neither is 423
			ok := rec.Code == http.StatusLocked
			if rt.name == "selection" || rt.name == "editlock" {
				ok = refused(rec.Code)
			}
			if !ok || strings.Contains(rec.Body.String(), canonSecret) {
				t.Errorf("%s %q = %d %.100s, want 423", rt.name, p, rec.Code, rec.Body)
			}
		}
	}
	// an unlocked note answers its slash spellings like the plain path, git
	// history included (no 500 from git on an odd spelling)
	// (the fixture vault is no git repository, so history answers one status
	// for every spelling, the plain one included)
	for _, route := range []string{"/n/work/note?path=", "/n/work/raw?path=", "/n/work/note/history?path=", "/n/work/note/export?path="} {
		want := c.do(http.MethodGet, route+url.QueryEscape("a/open.md"), "", nil).Code
		for _, p := range []string{"a/open.md/", "a/open.md/./", "a/open.md//", "a/open.md/ ", "a/open.md/x/../", `a\open.md\`} {
			if rec := c.do(http.MethodGet, route+url.QueryEscape(p), "", nil); rec.Code != want {
				t.Errorf("GET %s%q = %d %.100s, want %d like the plain path", route, p, rec.Code, rec.Body, want)
			}
		}
	}
	// once opened, the slash spelling follows the session like the plain one
	if rec := c.unlock("a/secret.md", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, p := range []string{"a/secret.md", "a/secret.md/", "a/secret.md/./"} {
		if rec := c.note(p); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), canonSecret) {
			t.Errorf("unlocked %q = %d %.100s", p, rec.Code, rec.Body)
		}
	}
}

// The lock routes take the folder form on purpose: a locked folder cannot be
// re-keyed or unlocked without its password, in any spelling.
func TestCanonPath_aLockedFolderCannotBeReKeyedOrUnlockedWithoutItsSession(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("f", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, p := range []string{"f", "f/", "f/./", " f//", "x/../f/"} {
		if rec := c.setLock(p, "folder", "other1"); rec.Code != http.StatusLocked {
			t.Errorf("re-key %q = %d", p, rec.Code)
		}
		if rec := c.do(http.MethodDelete, "/n/work/contentlock?kind=folder&path="+url.QueryEscape(p), "", map[string]string{"Origin": "http://example.com"}); rec.Code != http.StatusLocked {
			t.Errorf("unlock config %q = %d", p, rec.Code)
		}
	}
	if rec := c.unlock("f", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.do(http.MethodDelete, "/n/work/contentlock?kind=folder&path=f%2F", "", map[string]string{"Origin": "http://example.com"}); rec.Code != http.StatusOK {
		t.Errorf("remove lock with the session = %d %s", rec.Code, rec.Body)
	}
}

// Names with "+", "%", spaces and non-ASCII letters round-trip through the
// canonicalising middleware on the built handler, and stay lockable.
func TestCanonPath_oddButLegalNamesStillWorkThroughTheMiddleware(t *testing.T) {
	names := []string{"a/plus+name.md", "a/100%.md", "a/%41.md", "a/sp ace.md", "a/ünï-日本.md", "a/a&b=c.md", "a/hash#tag.md"}
	files := map[string]string{}
	for _, n := range names {
		files[n] = "---\ntitle: T\n---\nbody of " + n + "\n"
	}
	c := newCanonClient(t, files)
	for _, n := range names {
		for _, route := range []string{"/n/work/note?path=", "/n/work/raw?path=", "/n/work/note/export?path="} {
			rec := c.do(http.MethodGet, route+url.QueryEscape(n), "", nil)
			if rec.Code != http.StatusOK {
				t.Errorf("GET %s%q = %d %.100s", route, n, rec.Code, rec.Body)
			}
		}
		if rec := c.note(n); !strings.Contains(rec.Body.String(), "body of ") {
			t.Errorf("note %q lost its body: %.100s", n, rec.Body)
		}
		rec := c.do(http.MethodPut, "/n/work/note?path="+url.QueryEscape(n), "rewritten "+n+"\n", map[string]string{"Origin": "http://example.com"})
		if rec.Code != http.StatusOK && rec.Code != http.StatusNoContent && rec.Code != http.StatusCreated {
			t.Errorf("PUT %q = %d %.100s", n, rec.Code, rec.Body)
		}
		assertVaultIntact(t, c, n, "rewritten "+n)
	}
	// each stays addressable by its own lock, and the slash spelling meets it
	for _, n := range names {
		if rec := c.setLock(n, "note", "pw12"); rec.Code != http.StatusOK {
			t.Fatalf("lock %q = %d %s", n, rec.Code, rec.Body)
		}
		for _, p := range []string{n, n + "/"} {
			if rec := c.note(p); rec.Code != http.StatusLocked {
				t.Errorf("locked %q = %d", p, rec.Code)
			}
		}
	}
}

func TestCanonPath_aVariantFollowsTheSessionLikeTheCanonicalPath(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if rec := c.unlock("a/secret.md", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, p := range []string{"a/secret.md", "a/./secret.md", "a/secret.md ", `a\secret.md`, "a//secret.md"} {
		if rec := c.note(p); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"path":"a/secret.md"`) {
			t.Errorf("unlocked session via %q = %d %.100s", p, rec.Code, rec.Body)
		}
	}
}

func TestCanonPath_commentOfALockedNoteIsHiddenForEverySpelling(t *testing.T) {
	for _, kind := range []string{"note", "folder"} {
		t.Run(kind, func(t *testing.T) {
			c := newCanonClient(t, canonFiles())
			lockPath := "a/secret.md"
			if kind == "folder" {
				// a folder lock on the linking note's folder
				c = newCanonClient(t, map[string]string{
					"vault/n.md":                     "x [[" + cmtA + "|" + cmtSecretQuote + "]] " + canonSecret + "\n",
					"free/_comments/" + cmtA + ".md": cmtNote(cmtA, cmtSecretQuote),
				})
				lockPath = "vault"
			}
			if rec := c.setLock(lockPath, kind, "pw12"); rec.Code != http.StatusOK {
				t.Fatalf("set lock = %d", rec.Code)
			}
			dir := "a/_comments"
			if kind == "folder" {
				dir = "free/_comments"
			}
			if n, _ := c.readAll(dir + "/" + cmtA + ".md"); n != http.StatusNotFound {
				t.Fatalf("canonical comment = %d", n)
			}
			h := strings.Repeat("a", 40)
			for _, v := range variants(dir, cmtA+".md") {
				q := url.QueryEscape(v)
				routes := []string{
					"/n/work/note?path=" + q,
					"/n/work/raw?path=" + q,
					"/n/work/note/export?path=" + q,
					"/n/work/note/export/archive?path=" + q,
					"/n/work/export/selection?path=" + q,
				}
				if sameFile(v, dir+"/"+cmtA+".md") {
					routes = append(routes,
						"/n/work/note/history?path="+q,
						"/n/work/note/diff?from="+h+"&to="+h+"&path="+q)
				}
				for _, route := range routes {
					rec := c.do(http.MethodGet, route, "", nil)
					if !refused(rec.Code) || strings.Contains(rec.Body.String(), cmtSecretQuote) {
						t.Errorf("%s = %d %.100s", route, rec.Code, rec.Body)
					}
				}
			}
		})
	}
}

func TestCanonPath_aCommentSpellingThatIsNotCanonicalStaysReadableWhenNothingLocksIt(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	cp := "a/_comments/" + cmtB + ".md"
	for _, v := range []string{cp, "a/./_comments/" + cmtB + ".md", cp + " ", `a\_comments\` + cmtB + ".md"} {
		if n, r := c.readAll(v); n != http.StatusOK || r != http.StatusOK {
			t.Errorf("%q: note %d raw %d", v, n, r)
		}
	}
}

func TestCanonPath_helper(t *testing.T) {
	for in, want := range map[string]string{
		"":              "",
		"a/b.md":        "a/b.md",
		" a/./b.md\n":   "a/b.md",
		`a\b.md`:        "a/b.md",
		"dir/":          "dir",
		"dir/./":        "dir",
		"x/../dir//":    "dir",
		"  dir\\ ":      "dir",
		"a/b.md/":       "a/b.md",
		"a/b.md/ ":      "a/b.md",
		"a/b.md/x/../":  "a/b.md",
		"a//b/../c.md ": "a/c.md",
	} {
		if got, err := canonPath(in); err != nil || got != want {
			t.Errorf("canonPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"":             "",
		"dir":          "dir/",
		"dir/":         "dir/",
		"x/../dir//":   "dir/",
		"  dir\\ ":     "dir/",
		"a/b/./c/":     "a/b/c/",
		"a/b.md/x/../": "a/b.md/",
	} {
		if got, err := canonDir(in); err != nil || got != want {
			t.Errorf("canonDir(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if got, err := canonDir("../x"); err == nil {
		t.Errorf("canonDir(../x) = %q, want an error", got)
	}
	for _, in := range []string{".", "/", "/a", "..", "../a", "a/../..", "a/b\x00", "a/\x07b", "a/.git/b", "a/CON", "a/b./c", "a/ b /c", "   ", "a/b/c/d/e/f.md"} {
		if got, err := canonPath(in); err == nil {
			t.Errorf("canonPath(%q) = %q, want an error", in, got)
		}
	}
}

func TestCanonPath_middlewareRewritesOnlyNotebookPathParams(t *testing.T) {
	var got []string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.URL.RawQuery)
	})
	h := canonicalQueryPaths(next)
	for _, tc := range []struct{ target, want string }{
		{"/n/work/note?path=a%2F.%2Fb.md", "path=a%2Fb.md"},
		{"/api/v1/n/work/note?%70ath=a%2F%2Fb.md", "path=a%2Fb.md"},
		{"/n/work/export/selection?path=a%2F.%2Fb&path=c%5Cd.md", "path=a%2Fb&path=c%2Fd.md"},
		{"/n/work/note?path=..%2Fx", "path=..%2Fx"},            // refused paths reach the guards as sent
		{"/n/work/note?path=", "path="},                        // empty stays empty
		{"/n/work/note?other=1", "other=1"},                    // no path
		{"/n/work/note", ""},                                   // no query
		{"/api/v1/notebooks?path=a%2F.%2Fb", "path=a%2F.%2Fb"}, // not a notebook route
	} {
		got = nil
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.target, nil))
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s -> %v, want %q", tc.target, got, tc.want)
		}
	}
}

func TestCanonPath_lockGuardRejectsAPathTheVaultRefuses(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	for _, p := range []string{"../x.md", "a/b\x00.md", "/etc/passwd", ".git/config"} {
		if rec := c.note(p); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "invalid path") {
			t.Errorf("note %q = %d %s", p, rec.Code, rec.Body)
		}
	}
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	if c.srv.commentGuard(rec, r, "work", nil, "a/../../x") || rec.Code != http.StatusBadRequest {
		t.Fatalf("commentGuard on a refused path = %d", rec.Code)
	}
}

func TestCanonPath_filtersFailClosedOnARefusedPath(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("a/secret.md", "note", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	ls, ok := c.srv.openLockState(r, "work")
	if !ok {
		t.Fatal("lock state")
	}
	defer ls.close()
	if b, err := lockBlocked(ls, r, "../x.md"); err == nil || b {
		t.Fatalf("lockBlocked on a refused path = %v, %v; want an error", b, err)
	}
	if !commentHidden(r.Context(), ls, r, nil, "../x.md") {
		t.Fatal("commentHidden must hide a refused path")
	}
	nb, _ := c.srv.reg.Get("work")
	h := c.srv.lazyCommentHider(r, nb, vault.Open(nb.Layout.Vault()))
	defer h.close()
	if !h.hide("a/../../_comments/x.md") {
		t.Fatal("lazyHider.hide must hide a refused path")
	}
	if h.hide("a/open.md") {
		t.Fatal("a plain note is not hidden")
	}
	if !hideAllComments("../x") || !hideAllComments("a/_comments/x.md") || hideAllComments("a/x.md") {
		t.Fatal("hideAllComments")
	}
}

func TestCanonPath_searchHidesCommentsWhenTheLockStateIsUnreadable(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	nb, _ := c.srv.reg.Get("work")
	if !c.searchHas("secret text", cmtA) {
		t.Fatal("setup: the comment is searchable")
	}
	// the state database path is a directory that cannot be quarantined
	// either (its ".corrupt" target is a non-empty directory): never opens
	db := nb.Layout.StateDB()
	if err := os.Remove(db); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, d := range []string{db, db + ".corrupt"} {
		if err := os.MkdirAll(filepath.Join(d, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok := c.srv.openLockState(httptest.NewRequest(http.MethodGet, "/", nil), "work"); ok {
		t.Fatal("the lock state must be unreadable in this setup")
	}
	rec := c.do(http.MethodGet, "/n/work/search?q="+url.QueryEscape("secret text"), "", nil)
	if strings.Contains(rec.Body.String(), "_comments") {
		t.Fatalf("a comment is listed with no readable lock state: %d %s", rec.Code, rec.Body)
	}
}

func TestCanonPath_folderLockGuardsFolderRoutesForEverySpelling(t *testing.T) {
	c := newCanonClient(t, canonFiles())
	if rec := c.setLock("f", "folder", "pw12"); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, dir := range []string{"f", "f/", "f/.", "./f", " f ", "f//sub", "f/./sub", "x/../f/sub", `f\sub`, "f/sub/"} {
		for _, call := range []struct{ method, target, body string }{
			{http.MethodPost, "/n/work/folder", `{"path":` + jsonStr(dir+"/new") + `}`},
			{http.MethodDelete, "/n/work/folder?path=" + url.QueryEscape(dir), ""},
			{http.MethodPatch, "/n/work/folder", `{"from":` + jsonStr(dir) + `,"to":"elsewhere"}`},
			{http.MethodPatch, "/n/work/folder", `{"from":"a","to":` + jsonStr(dir) + `}`},
			{http.MethodDelete, "/n/work/trash/folder?path=" + url.QueryEscape(dir), ""},
		} {
			rec := c.do(call.method, call.target, call.body, map[string]string{"Origin": "http://example.com"})
			if rec.Code != http.StatusLocked && rec.Code != http.StatusBadRequest {
				t.Errorf("%s %s %s dir=%q = %d %.100s", call.method, call.target, call.body, dir, rec.Code, rec.Body)
			}
		}
	}
	assertVaultIntact(t, c, "f/secret.md", canonSecret)
}
