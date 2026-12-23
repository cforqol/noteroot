package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/plugins"
	"noteroot/internal/state"
	"noteroot/internal/vault"
)

// SEC-17: the routes that list notes by path or title hide what is behind a
// closed note, folder or notebook lock, the way they hide comments.

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	sort.Strings(out)
	return out
}

func TestLockBypass_tagsHideNotesBehindClosedLocks(t *testing.T) {
	want := map[string]map[string][]string{
		"note": {
			"sectag":    {"f/secret.md"},
			"foldertag": {"f/secret.md"},
			"opentag":   {"a/open.md", "top.md"},
		},
		"folder": {
			"sectag":  {"a/secret.md"},
			"opentag": {"a/open.md", "top.md"}, // foldertag has no visible note left
		},
		"notebook": {},
	}
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			l.set(t, c)
			var out struct{ Tags map[string][]string }
			if rec := c.getJSON("/n/work/tags", nil, &out); rec.Code != http.StatusOK {
				t.Fatalf("tags = %d %s", rec.Code, rec.Body)
			}
			got := map[string][]string{}
			for k, v := range out.Tags {
				got[k] = sorted(v)
			}
			if len(got) != len(want[l.name]) {
				t.Errorf("tags = %v, want %v", got, want[l.name])
			}
			for k, v := range want[l.name] {
				if !slices.Equal(got[k], v) {
					t.Errorf("tag %s = %v, want %v", k, got[k], v)
				}
			}
			if l.name != "notebook" {
				// once opened, the lock hides nothing
				if rec := c.unlock(l.path, bypassPW); rec.Code != http.StatusOK {
					t.Fatal(rec.Code)
				}
				c.getJSON("/n/work/tags", nil, &out)
				if len(out.Tags["sectag"]) != 2 {
					t.Errorf("sectag after unlock = %v", out.Tags["sectag"])
				}
			}
		})
	}
}

func TestLockBypass_duplicatesHideNotesBehindClosedLocks(t *testing.T) {
	locks := []bypassLock{
		{"note", "dir/b.md", "note", "", ""},
		{"folder", "dir", "folder", "", ""},
		{"notebook", "", "notebook", "", ""},
	}
	c := newCanonClient(t, dupFiles())
	var base dupAnswer
	c.getJSON("/n/work/duplicates", nil, &base)
	if len(base.Groups) != 1 {
		t.Fatalf("setup: groups = %+v", base)
	}
	for _, l := range locks {
		t.Run(l.name, func(t *testing.T) {
			c := newCanonClient(t, dupFiles())
			l.set(t, c)
			rec := c.getJSON("/n/work/duplicates", nil, nil)
			if rec.Code != http.StatusOK {
				t.Fatalf("duplicates = %d %s", rec.Code, rec.Body)
			}
			if strings.Contains(rec.Body.String(), "dir/b.md") || strings.Contains(rec.Body.String(), "Beta") {
				t.Errorf("a locked note is listed: %s", rec.Body)
			}
			if !strings.Contains(rec.Body.String(), `"groups":[]`) {
				t.Errorf("a group of one is listed: %s", rec.Body)
			}
		})
	}
}

const refSHA = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func TestLockBypass_resourceRefsAndBookmarksHideNotesBehindClosedLocks(t *testing.T) {
	files := map[string]string{
		"a/secret.md": "pic /n/work/resources/" + refSHA + "\nhttp://x1.test/p ([archived](http://arch.test/1))\n",
		"f/secret.md": "pic /n/work/resources/" + refSHA + "\nhttp://x2.test/p ([archived](http://arch.test/2))\n",
		"top.md":      "pic /n/work/resources/" + refSHA + "\nhttp://x3.test/p ([archived](http://arch.test/3))\n",
	}
	type want struct{ refs, urls []string }
	cases := map[string]want{
		"note":     {[]string{"f/secret.md", "top.md"}, []string{"http://x2.test/p", "http://x3.test/p"}},
		"folder":   {[]string{"a/secret.md", "top.md"}, []string{"http://x1.test/p", "http://x3.test/p"}},
		"notebook": {[]string{}, []string{}},
	}
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newCanonClient(t, files)
			l.set(t, c)
			var refs struct{ Refs []string }
			if rec := c.getJSON("/n/work/resources/"+refSHA+"/refs", nil, &refs); rec.Code != http.StatusOK {
				t.Fatalf("refs = %d %s", rec.Code, rec.Body)
			}
			if !slices.Equal(sorted(refs.Refs), cases[l.name].refs) {
				t.Errorf("refs = %v, want %v", refs.Refs, cases[l.name].refs)
			}
			var bm struct{ Bookmarks []struct{ URL string } }
			if rec := c.getJSON("/n/work/integrations/karakeep/bookmarks", nil, &bm); rec.Code != http.StatusOK {
				t.Fatalf("bookmarks = %d %s", rec.Code, rec.Body)
			}
			urls := []string{}
			for _, b := range bm.Bookmarks {
				urls = append(urls, b.URL)
			}
			if !slices.Equal(sorted(urls), cases[l.name].urls) {
				t.Errorf("bookmarks = %v, want %v", urls, cases[l.name].urls)
			}
		})
	}
}

// The plugin runs without a session (it cannot enter a password), so it sees
// only what no lock covers, whatever the person who triggered it has open.
func TestLockBypass_pluginNoteStoreHonoursContentLocks(t *testing.T) {
	ctx := context.Background()
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			l.set(t, c)
			if rec := c.unlock(l.path, bypassPW); rec.Code != http.StatusOK {
				t.Fatal(rec.Code) // the user's session does not reach the plugin
			}
			st := &pluginNoteStore{s: c.srv, slug: "work"}
			dir, file := l.covered[:strings.LastIndex(l.covered, "/")], l.covered[strings.LastIndex(l.covered, "/")+1:]
			paths := spellingsOf(dir, file)
			if l.fresh != "" {
				paths = append(paths, l.fresh)
			}
			for _, p := range paths {
				if got, err := st.Read(ctx, p); !errors.Is(err, plugins.ErrNotFound) || strings.Contains(got, bypassSecret) {
					t.Errorf("Read(%q) = %q, %v; want not found", p, got, err)
				}
				err := st.Write(ctx, plugins.WriteRequest{Actor: "plugin:p", Origin: "plugin:p", Path: p, Content: "PLUGIN\n"})
				if err == nil {
					t.Errorf("Write(%q) succeeded", p)
				}
			}
			c.assertUntouched(l.fresh)
			if l.name == "notebook" {
				return
			}
			if got, err := st.Read(ctx, "g/plain.md"); err != nil || got != "plain text\n" {
				t.Errorf("an uncovered note = %q, %v", got, err)
			}
			if err := st.Write(ctx, plugins.WriteRequest{Actor: "plugin:p", Origin: "plugin:p", Path: "g/plugin.md", Content: "ok\n"}); err != nil {
				t.Errorf("writing an uncovered path: %v", err)
			}
		})
	}
}

func TestLockBypass_pluginNoteStoreRefusesAPathTheVaultRefuses(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	st := &pluginNoteStore{s: c.srv, slug: "work"}
	if _, err := st.Read(context.Background(), "../outside.md"); err == nil || errors.Is(err, plugins.ErrNotFound) {
		t.Errorf("Read of an escaping path = %v, want a refusal", err)
	}
}

func TestLockGate_decidesOnCanonicalPaths(t *testing.T) {
	g := &lockGate{closed: []string{"a/", "b/x.md"}, locks: 3}
	for _, p := range []string{"a/y.md", "./a/y.md", "a//y.md", "q/../a/y.md", `a\y.md`, "b/x.md", " b/x.md", "../x.md"} {
		if !g.blocks(p) {
			t.Errorf("blocks(%q) = false", p)
		}
	}
	for _, p := range []string{"b/y.md", "a", "ab/y.md", "top.md", ""} {
		if g.blocks(p) {
			t.Errorf("blocks(%q) = true", p)
		}
	}
	if !g.blocksCanon("a/") || g.blocksCanon("") {
		t.Error("blocksCanon on a folder form")
	}
	if !g.anyClosed() || (&lockGate{locks: 2}).anyClosed() {
		t.Error("anyClosed")
	}
	if !(&lockGate{closed: []string{""}}).blocks("any/where.md") {
		t.Error("a closed notebook lock blocks everything")
	}
}

func TestImportGate_blocksEverythingWithoutALockList(t *testing.T) {
	if !(importGate{}).blocked("g/plain.md") || (importGate{}).historyAllowed() {
		t.Error("a gate without a lock list blocks every path and the history")
	}
	open := importGate{g: &lockGate{locks: 1}}
	if open.blocked("g/plain.md") || !open.historyAllowed() {
		t.Error("an open lock blocks nothing")
	}
	shut := importGate{g: &lockGate{closed: []string{"a/"}, locks: 1}}
	if !shut.blocked("a/x.md") || shut.blocked("g/x.md") || shut.historyAllowed() {
		t.Error("a closed lock blocks its notes and the history")
	}
}

func TestParentDir(t *testing.T) {
	for in, want := range map[string]string{"f": "", "f/inner": "f/", "f/inner/x": "f/inner/", "f/": ""} {
		if got := parentDir(in); got != want {
			t.Errorf("parentDir(%q) = %q, want %q", in, got, want)
		}
	}
}

// Without a closed lock the read hider decides nothing per note: it never opens
// the index, whether the notebook has no lock or the request holds every one.
func TestLockBypass_readHiderIsIdleWithoutAClosedLock(t *testing.T) {
	for _, withOpenLock := range []bool{false, true} {
		c := newBypassClient(t)
		if withOpenLock {
			bypassLocks[1].set(t, c)
			if rec := c.unlock("f", bypassPW); rec.Code != http.StatusOK {
				t.Fatal(rec.Code)
			}
		}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if c.cookie != "" {
			r.Header.Set("Cookie", c.cookie)
		}
		nb, _ := c.srv.reg.Get("work")
		v := vault.Open(nb.Layout.Vault())
		hidden, idle, release := c.srv.readHider(r, nb, v)
		for i := 0; i < 500; i++ {
			if hidden("f/secret.md") {
				t.Fatal("hidden although no lock is closed")
			}
		}
		release()
		if !idle {
			t.Error("not idle")
		}
		if set, closed := c.srv.unreadableNoteSet(r, nb, v); len(set) != 0 || closed {
			t.Errorf("unreadable = %v %v", set, closed)
		}
		if _, err := os.Stat(nb.Layout.IndexDB()); err == nil {
			t.Error("the search index was opened")
		}
	}
}

// An unreadable lock state hides every note from the lists and every comment
// from the comment lists: fail closed.
func TestLockBypass_readHiderFailsClosedWithoutLockState(t *testing.T) {
	c := newBypassClient(t)
	nb, _ := c.srv.reg.Get("work")
	db := nb.Layout.StateDB()
	if err := os.Remove(db); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, d := range []string{db, db + ".corrupt"} { // never opens, nor gets quarantined
		if err := os.MkdirAll(filepath.Join(d, "x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	v := vault.Open(nb.Layout.Vault())
	hidden, idle, release := c.srv.readHider(r, nb, v)
	defer release()
	if idle || !hidden("top.md") {
		t.Error("an unreadable lock state must hide every note")
	}
	if set, closed := c.srv.unreadableNoteSet(r, nb, v); !closed || len(set) != 6 {
		t.Errorf("unreadable = %d notes, closed %v; want all 6", len(set), closed)
	}
	comments, release2 := c.srv.commentHider(r, nb, v)
	defer release2()
	if !comments("a/_comments/x.md") || comments("top.md") {
		t.Error("comment hider fails closed on comments only")
	}
	if g, ok := c.srv.lockGateFor(r, "work"); ok || g != nil {
		t.Error("lockGateFor must report an unreadable state")
	}
}

// The hider hides every path rather than show a locked one when it cannot look
// at the index.
func TestLockBypass_readHiderFailsClosedWhenTheIndexIsUnavailable(t *testing.T) {
	for _, how := range []string{"open", "refresh"} {
		t.Run(how, func(t *testing.T) {
			c := newBypassClient(t)
			bypassLocks[0].set(t, c)
			nb, _ := c.srv.reg.Get("work")
			if how == "open" {
				c.srv.idxc.mu.Lock()
				c.srv.idxc.dropLocked("work") // a handle opened earlier would be reused
				c.srv.idxc.mu.Unlock()
				if err := os.Remove(nb.Layout.IndexDB()); err != nil && !os.IsNotExist(err) {
					t.Fatal(err)
				}
				// neither openable nor quarantinable
				for _, d := range []string{nb.Layout.IndexDB(), nb.Layout.IndexDB() + ".corrupt"} {
					if err := os.MkdirAll(filepath.Join(d, "x"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				c.srv.idxc.update = func(context.Context, *index.Index, *vault.Vault) error { return errors.New("boom") }
			}
			r := httptest.NewRequest(http.MethodGet, "/", nil)
			hidden, idle, release := c.srv.readHider(r, nb, vault.Open(nb.Layout.Vault()))
			defer release()
			if idle || !hidden("top.md") {
				t.Error("an unreadable index must hide every note")
			}
		})
	}
}

// A foreign import numbers a note that exists already ("a (2).md"); a name that
// a lock of its own covers is as closed as the one asked for.
func TestLockBypass_foreignArchiveImportRefusesALockedNumberedName(t *testing.T) {
	c := newBypassClient(t)
	if err := os.WriteFile(filepath.Join(bypassNb(c).Layout.Vault(), "a", "open (2).md"), []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rec := c.setLock("a/open (2).md", "note", bypassPW); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	if err := os.Remove(filepath.Join(bypassNb(c).Layout.Vault(), "a", "open (2).md")); err != nil {
		t.Fatal(err)
	}
	rec := c.do(http.MethodPost, "/n/work/import/archive?dest=a",
		string(zipOf(t, []amember{{"open.md", "# imported\n"}})), hdrWith(map[string]string{"Content-Type": "application/octet-stream"}))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "locked") {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	c.assertUntouched("a/open (2).md")
}

func bypassNb(c *lockClient) *notebooks.Notebook {
	nb, _ := c.srv.reg.Get("work")
	return nb
}

// A folder operand the vault refuses is a bad request, not a guess.
func TestLockBypass_folderOperandTheVaultRefusesIsABadRequest(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[0].set(t, c)
	for _, body := range []string{`{"from":"../x","to":"y"}`, `{"from":"g","to":"../y"}`} {
		if rec := c.do(http.MethodPatch, "/n/work/folder", body, csrfHdr); rec.Code != http.StatusBadRequest {
			t.Errorf("move %s = %d, want 400", body, rec.Code)
		}
	}
	if rec := c.do(http.MethodDelete, "/n/work/folder?path=..%2Fx", "", csrfHdr); rec.Code != http.StatusBadRequest {
		t.Errorf("delete = %d, want 400", rec.Code)
	}
}

// With the state database unreadable no lock can be told: the folder routes
// refuse (503) and the lists name nothing.
func TestLockBypass_unreadableLockStateRefusesFolderRoutesAndEmptiesTheLists(t *testing.T) {
	c := newBypassClient(t)
	if rec := c.do(http.MethodPut, "/n/work/folder-prefs", `{"path":"g","emoji":"G"}`, csrfHdr); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	for _, f := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(bypassNb(c).Layout.StateDB() + f); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	blockStateDB(t, bypassNb(c))
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"g","to":"h"}`, csrfHdr); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("move = %d %s, want 503", rec.Code, rec.Body)
	}
	var out struct{ Prefs map[string]folderPref }
	if rec := c.getJSON("/n/work/folder-prefs", nil, &out); rec.Code != http.StatusOK || len(out.Prefs) != 0 {
		t.Errorf("prefs = %d %v, want an empty list", rec.Code, out.Prefs)
	}
}

func TestLockBypass_exportReportWriteFailureIsLoggedNotFatal(t *testing.T) {
	c := newBypassClient(t)
	c.srv.writeExportReport(filepath.Join(t.TempDir(), "missing"), exportPlan{})
}

func TestLockBypass_pluginNoteStoreRefusesWhenTheLockStateIsUnreadable(t *testing.T) {
	c := newBypassClient(t)
	blockStateDB(t, bypassNb(c))
	st := &pluginNoteStore{s: c.srv, slug: "work"}
	if _, err := st.Read(context.Background(), "top.md"); err == nil || errors.Is(err, plugins.ErrNotFound) {
		t.Errorf("Read = %v, want a refusal", err)
	}
	if err := st.Write(context.Background(), plugins.WriteRequest{Path: "new.md", Content: "x\n"}); err == nil {
		t.Error("Write succeeded without knowing the locks")
	}
	if _, err := (&pluginNoteStore{s: c.srv, slug: "missing"}).Read(context.Background(), "a.md"); !errors.Is(err, plugins.ErrNotFound) {
		t.Errorf("unknown notebook = %v", err)
	}
}

// A lock list that cannot be read (the state opens, its table does not answer)
// fails closed like an unreadable state: the lists are empty, the folder routes
// refuse, and the bulk reads hide everything.
func TestLockBypass_unreadableLockListFailsClosed(t *testing.T) {
	c := newBypassClient(t)
	if rec := c.do(http.MethodPut, "/n/work/folder-prefs", `{"path":"g","emoji":"G"}`, csrfHdr); rec.Code != http.StatusOK {
		t.Fatal(rec.Code)
	}
	db, _, err := state.Open(context.Background(), bypassNb(c).Layout.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP TABLE locks_config`, `CREATE VIEW locks_config AS SELECT * FROM no_such_table`} {
		if _, err := db.ExecContext(context.Background(), q); err != nil {
			t.Fatal(err)
		}
	}
	_ = db.Close()

	var out struct{ Prefs map[string]folderPref }
	if rec := c.getJSON("/n/work/folder-prefs", nil, &out); rec.Code != http.StatusOK || len(out.Prefs) != 0 {
		t.Errorf("prefs = %d %v, want an empty list", rec.Code, out.Prefs)
	}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	nb := bypassNb(c)
	if set, closed := c.srv.unreadableNoteSet(r, nb, vault.Open(nb.Layout.Vault())); !closed || len(set) != 6 {
		t.Errorf("unreadable = %d notes, closed %v; want all 6", len(set), closed)
	}
	if rec := c.do(http.MethodPatch, "/n/work/folder", `{"from":"g","to":"h"}`, csrfHdr); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("move = %d %s, want 503", rec.Code, rec.Body)
	}
}
