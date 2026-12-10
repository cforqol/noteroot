package httpapi

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

// Names of notes and folders the sweep must never find on disk.
var sweepNames = []string{"layoffs", "acme", "q4-plan", "secret-folder", "renamed-note"}

// notebookFiles lists every path under the notebook directory, with the
// git index and history as git shows them (objects are compressed, so
// their file names are read through git itself).
func notebookNamesOnDisk(t *testing.T, srv *Server) []string {
	t.Helper()
	nb, _ := srv.reg.Get("work")
	var out []string
	_ = filepath.WalkDir(nb.Layout.Root(), func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return fs.SkipDir
		}
		out = append(out, p)
		return nil
	})
	vaultDir := nb.Layout.Vault()
	if _, err := os.Stat(filepath.Join(vaultDir, ".git")); err == nil {
		for _, args := range [][]string{
			{"ls-tree", "-r", "--name-only", "HEAD"},
			{"log", "--all", "--name-only", "--format=%s"},
		} {
			b, _ := exec.Command("git", append([]string{"-C", vaultDir}, args...)...).CombinedOutput()
			out = append(out, string(b))
		}
	}
	return out
}

func assertNoNames(t *testing.T, srv *Server, stage string) {
	t.Helper()
	for _, entry := range notebookNamesOnDisk(t, srv) {
		for _, name := range sweepNames {
			if strings.Contains(strings.ToLower(entry), name) {
				t.Errorf("%s: %q appears in %q", stage, name, entry)
			}
		}
	}
	nb, _ := srv.reg.Get("work")
	for _, db := range []string{nb.Layout.StateDB(), nb.Layout.PlatformDB()} {
		for _, suffix := range []string{"", "-wal"} {
			b, _ := os.ReadFile(db + suffix)
			for _, name := range sweepNames {
				if bytes.Contains(bytes.ToLower(b), []byte(name)) {
					t.Errorf("%s: %q appears in %s%s", stage, name, filepath.Base(db), suffix)
				}
			}
		}
	}
}

func treePaths(t *testing.T, srv *Server) []string {
	t.Helper()
	rec := get(t, srv, "/n/work/tree", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("tree = %d %s", rec.Code, rec.Body)
	}
	var root vault.Node
	if err := json.Unmarshal(rec.Body.Bytes(), &root); err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(*vault.Node)
	walk = func(n *vault.Node) {
		for _, c := range n.Children {
			out = append(out, c.Path)
			walk(c)
		}
	}
	walk(&root)
	return out
}

func opReq(t *testing.T, srv *Server, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(method, target, nil)
	} else {
		r = httptest.NewRequest(method, target, strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, r)
	return rec
}

func mustOK(t *testing.T, what string, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code < 200 || rec.Code >= 300 {
		t.Fatalf("%s = %d %s", what, rec.Code, rec.Body)
	}
}

// #217: every feature that touches notes keeps working over the opaque
// layout, and no stage leaves a name on disk, in git, or in a database.
func TestOpaqueLayoutWorksWithEveryConsumerAndLeaksNoNames(t *testing.T) {
	srv := encServer(t, map[string]string{
		"acme/q4-plan.md": "---\ntags: [hr]\n---\n# Q4 plan\nlayoffs TOP-SECRET\nsee [[layoffs-note]]\n",
		"open.md":         "# Open\nnothing\n",
	})
	vaultWithHistory(t, srv) // a real notebook has a git history of plain names
	enableEnc(t, srv)
	assertNoNames(t, srv, "after enable")

	// Tree, read, search, tags.
	if got := strings.Join(treePaths(t, srv), ","); !strings.Contains(got, "acme/q4-plan.md") {
		t.Fatalf("tree = %s", got)
	}
	if rec := get(t, srv, notePath("acme/q4-plan.md"), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatalf("read = %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, srv, "/n/work/raw?path=acme/q4-plan.md", nil); rec.Code != http.StatusOK {
		t.Fatalf("raw = %d", rec.Code)
	}
	rec := get(t, srv, "/n/work/search?q=layoffs", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "q4-plan") {
		t.Fatalf("search = %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, srv, "/n/work/tags", nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "hr") {
		t.Fatalf("tags = %d %s", rec.Code, rec.Body)
	}

	// Write, edit, daily note, folder, move.
	putNote(t, srv, "secret-folder/new.md", "# New\nbody\n")
	putNote(t, srv, "daily/2026-01-02.md", "# Daily\n")
	putNote(t, srv, "acme/q4-plan.md", "# Q4 plan\nlayoffs TOP-SECRET edited #hr\n")
	mustOK(t, "create folder", opReq(t, srv, http.MethodPost, "/n/work/folder", `{"path":"secret-folder/inner"}`))
	mustOK(t, "move note", opReq(t, srv, http.MethodPatch, "/n/work/note", `{"from":"secret-folder/new.md","to":"secret-folder/renamed-note.md"}`))
	mustOK(t, "move folder", opReq(t, srv, http.MethodPatch, "/n/work/folder", `{"from":"secret-folder/inner","to":"secret-folder/inner2"}`))
	tp := strings.Join(treePaths(t, srv), ",")
	for _, want := range []string{"secret-folder/renamed-note.md", "secret-folder/inner2", "daily/2026-01-02.md"} {
		if !strings.Contains(tp, want) {
			t.Fatalf("tree lacks %s: %s", want, tp)
		}
	}
	assertNoNames(t, srv, "after writes and moves")

	// History and diff go through git: the commits hold no names.
	srv.flushGit()
	rec = get(t, srv, "/n/work/note/history?path=acme/q4-plan.md", nil)
	if rec.Code >= 500 {
		t.Fatalf("history = %d %s", rec.Code, rec.Body)
	}
	assertNoNames(t, srv, "after git commits")

	// Trash: delete, list, preview, restore.
	etag := get(t, srv, notePath("acme/q4-plan.md"), nil).Header().Get("ETag")
	del := httptest.NewRequest(http.MethodDelete, notePath("acme/q4-plan.md"), nil)
	del.Header.Set("If-Match", etag)
	delRec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(delRec, del)
	mustOK(t, "delete", delRec)
	rec = get(t, srv, "/n/work/trash", nil)
	var trash struct {
		Entries []struct {
			Name     string `json:"name"`
			OrigPath string `json:"origPath"`
		} `json:"entries"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &trash)
	if rec.Code != http.StatusOK || len(trash.Entries) != 1 || trash.Entries[0].OrigPath != "acme/q4-plan.md" {
		t.Fatalf("trash list = %d %s", rec.Code, rec.Body)
	}
	assertNoNames(t, srv, "with a note in the trash")
	if rec := get(t, srv, "/n/work/trash/note?name="+url.QueryEscape(trash.Entries[0].Name), nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "TOP-SECRET") {
		t.Fatalf("trash preview = %d %s", rec.Code, rec.Body)
	}
	mustOK(t, "restore", opReq(t, srv, http.MethodPost, "/n/work/trash/restore?name="+url.QueryEscape(trash.Entries[0].Name), ""))
	if rec := get(t, srv, notePath("acme/q4-plan.md"), nil); rec.Code != http.StatusOK {
		t.Fatalf("restored note = %d", rec.Code)
	}

	// Export (tar.gz) names real paths inside the archive and carries the
	// plaintext, because the owner asked for a copy.
	rec = get(t, srv, "/n/work/export", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("export = %d", rec.Code)
	}
	exported := tarMembers(t, rec.Body.Bytes())
	if !bytes.Contains(exported["acme/q4-plan.md"], []byte("TOP-SECRET")) {
		t.Fatalf("export lacks the note: %v", keys(exported))
	}
	if sel := exportSelectionReq(t, srv, "work", []string{"acme", "open.md"}, false); sel.Code != http.StatusOK {
		t.Fatalf("export selection = %d %s", sel.Code, sel.Body)
	}

	// Backups hold ciphertext only.
	_ = os.MkdirAll(mustNB(t, srv).Layout.Backups(), 0o755)
	mustOK(t, "backup", opReq(t, srv, http.MethodPost, "/n/work/backup", ``))
	assertNoNames(t, srv, "after backup")

	// Locked: nothing is listed or readable.
	postJSON(t, srv, "/n/work/encryption/lock", ``)
	if rec := get(t, srv, "/n/work/tree", nil); rec.Code != http.StatusLocked {
		t.Fatalf("locked tree = %d", rec.Code)
	}
	if rec := get(t, srv, "/n/work/search?q=layoffs", nil); rec.Code != http.StatusLocked {
		t.Fatalf("locked search = %d", rec.Code)
	}
	assertNoNames(t, srv, "while locked")

	// Decrypt: names and plaintext are back.
	postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`)
	postJSON(t, srv, "/n/work/encryption/disable", `{"password":"`+encPW+`","confirm":true}`)
	if st := waitJob(t, srv); st.Job == nil || st.Job.State != "done" {
		t.Fatalf("disable: %+v", st.Job)
	}
	nb := mustNB(t, srv)
	if b, err := os.ReadFile(filepath.Join(nb.Layout.Vault(), "acme", "q4-plan.md")); err != nil || !strings.Contains(string(b), "TOP-SECRET") {
		t.Fatalf("decrypted note = %q %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(nb.Layout.Vault(), "secret-folder", "inner2")); err != nil {
		t.Fatalf("decrypted folder missing: %v", err)
	}
	if vault.IsOpaque(nb.Layout.Vault()) {
		t.Fatal("manifest survived the decrypt")
	}
}

func mustNB(t *testing.T, srv *Server) *notebooks.Notebook {
	t.Helper()
	nb, ok := srv.reg.Get("work")
	if !ok {
		t.Fatal("no notebook")
	}
	return nb
}
