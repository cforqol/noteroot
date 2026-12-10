package httpapi

import (
	"bytes"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// Every secret in these tests carries one of these tokens: in a note
// title, a folder, a daily note's date, an attachment's file name and body,
// a tag, a folder preference. None may appear anywhere readable.
var sweepTokens = []string{"zebra", "2031-07-04", "okapi"}

// everythingReadable returns what a thief of the notebook directory can
// read: every path, every file's bytes (outside .git, whose objects are
// compressed), and, through git itself, every object, tree entry and commit
// message of the repository.
func everythingReadable(t *testing.T, srv *Server) (paths []string, contents [][]byte) {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	_ = filepath.WalkDir(nb.Layout.Root(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		paths = append(paths, p)
		if d.Type().IsRegular() {
			if b, err := os.ReadFile(p); err == nil {
				contents = append(contents, b)
			}
		}
		return nil
	})
	vaultDir := nb.Layout.Vault()
	if _, err := os.Stat(filepath.Join(vaultDir, ".git")); err == nil {
		for _, args := range [][]string{
			{"cat-file", "--batch-all-objects", "--batch"},
			{"log", "--all", "--name-only", "--format=%an %ae %s"},
			{"ls-tree", "-r", "--name-only", "HEAD"},
		} {
			b, _ := exec.Command("git", append([]string{"-C", vaultDir}, args...)...).CombinedOutput()
			contents = append(contents, b)
		}
	}
	return paths, contents
}

func sweepAll(t *testing.T, srv *Server, stage string) {
	t.Helper()
	paths, contents := everythingReadable(t, srv)
	for _, p := range paths {
		lp := strings.ToLower(p)
		for _, tok := range sweepTokens {
			if strings.Contains(lp, tok) {
				t.Errorf("%s: %q is in the path %s", stage, tok, p)
			}
		}
	}
	for i, c := range contents {
		lc := bytes.ToLower(c)
		for _, tok := range sweepTokens {
			if bytes.Contains(lc, []byte(tok)) {
				t.Errorf("%s: %q is readable in file or object stream #%d", stage, tok, i)
			}
		}
	}
}

var (
	hexID   = regexp.MustCompile(`^[0-9a-f]{32}$`)
	hexDir  = regexp.MustCompile(`^[0-9a-f]{2}$`)
	shaBlob = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// assertOnlyAllowedOnDisk is the list of what an encrypted notebook shows:
// ids, the sealed manifest, trash records, blobs by hash. Anything else is
// a new kind of leak (or a new file that must be added here on purpose).
func assertOnlyAllowedOnDisk(t *testing.T, srv *Server) {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	walk := func(root string, ok func(rel string, d fs.DirEntry) bool) {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || p == root {
				return nil
			}
			rel, _ := filepath.Rel(root, p)
			rel = filepath.ToSlash(rel)
			if d.IsDir() && d.Name() == ".git" {
				return fs.SkipDir
			}
			if !ok(rel, d) {
				t.Errorf("unexpected entry %q under %s", rel, filepath.Base(root))
			}
			return nil
		})
	}
	walk(nb.Layout.Vault(), func(rel string, d fs.DirEntry) bool {
		switch {
		case rel == ".nr-manifest", rel == ".gitignore":
			return true
		case d.IsDir():
			return hexDir.MatchString(rel)
		default:
			dir, name := filepath.Split(rel)
			return hexID.MatchString(name) && strings.TrimSuffix(dir, "/") == name[:2]
		}
	})
	walk(nb.Layout.Trash(), func(rel string, d fs.DirEntry) bool {
		return !d.IsDir() && (hexID.MatchString(rel) || (strings.HasSuffix(rel, ".json") && hexID.MatchString(strings.TrimSuffix(rel, ".json"))))
	})
	walk(nb.Layout.Resources(), func(rel string, d fs.DirEntry) bool {
		if d.IsDir() {
			return hexDir.MatchString(rel)
		}
		dir, name := filepath.Split(rel)
		return shaBlob.MatchString(name) && strings.TrimSuffix(dir, "/") == name[:2]
	})
	// The commit history shows only what the ADR lists as residual: who did
	// what, and when. Never a path.
	b, _ := exec.Command("git", "-C", nb.Layout.Vault(), "log", "--all", "--format=%s").CombinedOutput()
	for _, subj := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if subj == "" {
			continue
		}
		if !strings.HasPrefix(subj, "noteroot: ") || strings.ContainsAny(subj, "/.") && !strings.Contains(subj, "archived") {
			t.Errorf("commit subject %q carries more than an actor and an action", subj)
		}
	}
}

func putAt(t *testing.T, srv *Server, path, body string) {
	t.Helper()
	putNote(t, srv, path, body)
}

// #211: one encrypted notebook goes through creating, renaming, daily
// notes, attachments, tags, folder preferences, the trash, a backup, a
// lock and unlock (which drops every cache, like a restart) and a rename
// after it; at every stage nothing readable on disk, in git or in the
// databases contains a name, a title, a tag, an attachment or a date.
func TestEncryptedNotebookLeaksNothingAtAnyStage(t *testing.T) {
	srv := encServer(t, map[string]string{
		"zebra-folder/old-zebra.md": "---\ntags: [zebra-tag]\n---\n# Zebra Title Marker\nokapi body\n",
		"open.md":                   "# Open\n",
	})
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	sweepAll(t, srv, "after enable")
	assertOnlyAllowedOnDisk(t, srv)

	// Create: a note with a title and a tag, a folder, a daily note, an
	// attachment, a folder preference.
	putAt(t, srv, "zebra-folder/inner/new.md", "---\ntags: [zebra-tag]\n---\n# Zebra Title Marker\n")
	putAt(t, srv, "daily/2031-07-04.md", "# 2031-07-04\nokapi\n")
	mustOK(t, "folder", opReq(t, srv, http.MethodPost, "/n/work/folder", `{"path":"zebra-folder/empty"}`))
	sha := uploadSHA(t, srv, "zebra-contract.pdf", "application/pdf", []byte("%PDF okapi attachment"))
	putAt(t, srv, "zebra-folder/inner/new.md", "# Zebra Title Marker\n![a](/n/work/resources/"+sha+")\n")
	mustOK(t, "folder pref", opReq(t, srv, http.MethodPut, "/n/work/folder-prefs",
		`{"path":"zebra-folder","emoji":"📁","color":"#ff0000"}`))
	if rec := get(t, srv, "/n/work/folder-prefs", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "zebra-folder") {
		t.Fatalf("folder pref not stored: %d %s", rec.Code, rec.Body)
	}
	sweepAll(t, srv, "after creating")

	// Rename a note and a folder.
	mustOK(t, "rename note", opReq(t, srv, http.MethodPatch, "/n/work/note",
		`{"from":"zebra-folder/inner/new.md","to":"zebra-folder/inner/renamed-zebra.md"}`))
	mustOK(t, "rename folder", opReq(t, srv, http.MethodPatch, "/n/work/folder",
		`{"from":"zebra-folder/inner","to":"zebra-folder/inner2"}`))
	srv.flushGit()
	sweepAll(t, srv, "after renaming")

	// Trash and restore.
	etag := get(t, srv, notePath("zebra-folder/old-zebra.md"), nil).Header().Get("ETag")
	del := newReq(http.MethodDelete, notePath("zebra-folder/old-zebra.md"), etag)
	mustOK(t, "delete", serve(srv, del))
	sweepAll(t, srv, "with a note in the trash")
	assertOnlyAllowedOnDisk(t, srv)

	// A backup.
	_ = os.MkdirAll(mustNB(t, srv).Layout.Backups(), 0o755)
	mustOK(t, "backup", opReq(t, srv, http.MethodPost, "/n/work/backup", ``))
	sweepAll(t, srv, "after a backup")

	// Lock and unlock drops the cached index, the keys and the codec, as a
	// restart does; a rename afterwards works from what is on disk.
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	sweepAll(t, srv, "while locked")
	postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`)
	mustOK(t, "rename after unlock", opReq(t, srv, http.MethodPatch, "/n/work/note",
		`{"from":"daily/2031-07-04.md","to":"daily/2031-07-05.md"}`))
	if rec := get(t, srv, notePath("daily/2031-07-05.md"), nil); rec.Code != http.StatusOK {
		t.Fatalf("renamed daily note = %d", rec.Code)
	}
	srv.flushGit()
	sweepAll(t, srv, "after unlock and a rename")
	assertOnlyAllowedOnDisk(t, srv)

	// And everything still reads.
	tp := strings.Join(treePaths(t, srv), ",")
	for _, want := range []string{"zebra-folder/inner2/renamed-zebra.md", "daily/2031-07-05.md", "zebra-folder/empty"} {
		if !strings.Contains(tp, want) {
			t.Errorf("tree lacks %s: %s", want, tp)
		}
	}
	if rec := get(t, srv, "/n/work/search?q="+url.QueryEscape("okapi"), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "daily/2031-07-05.md") {
		t.Fatalf("search = %d %s", rec.Code, rec.Body)
	}
}

func newReq(method, target, ifMatch string) *http.Request {
	r := httptest.NewRequest(method, target, nil)
	if ifMatch != "" {
		r.Header.Set("If-Match", ifMatch)
	}
	return r
}

func serve(srv *Server, r *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, r)
	return rec
}
