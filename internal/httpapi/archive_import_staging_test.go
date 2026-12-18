package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/frontmatter"
)

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestImportArchive_convertsTheTagsOfTheOtherApplication(t *testing.T) {
	srv, v := archiveServer(t, 0)
	rec := postArchive(t, srv, "?name=obsidian.zip", zipOf(t, []amember{
		{"Vault/Idea.md", "---\ntitle: Idea\ntags: one, two\nkeywords: three\n---\n\nSome #four text\n\n```\n#not-a-tag\n```\n"},
		{"Vault/Plain.md", "# Plain\n\nnothing to convert #5 [x](#anchor)\n"},
		{"Vault/Note.txt", "text with #hash\n"},
	}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	idea := readNote(t, v, "Vault/Idea.md")
	doc := frontmatter.Parse([]byte(idea))
	if got := strings.Join(frontmatter.Strings(doc.Meta, "tags"), ","); got != "one,two,three,four" {
		t.Fatalf("tags = %q\n%s", got, idea)
	}
	if strings.Contains(idea, "keywords") || doc.Title != "Idea" || !frontmatter.ValidID(doc.ID) || !strings.Contains(idea, "#not-a-tag") || !strings.Contains(idea, "Some #four text") {
		t.Fatalf("note:\n%s", idea)
	}
	if plain := readNote(t, v, "Vault/Plain.md"); strings.Contains(plain, "tags:") {
		t.Fatalf("no tags expected:\n%s", plain)
	}
	// only Markdown notes are converted: a text file keeps its body as it was
	if txt := readNote(t, v, "Vault/Note.md"); strings.Contains(txt, "tags:") {
		t.Fatalf("a .txt note must not get tags:\n%s", txt)
	}
	// the tags reach the index
	found := get(t, srv, "/n/work/tags", nil)
	if found.Code != http.StatusOK || !strings.Contains(found.Body.String(), "four") {
		t.Fatalf("tags = %d %s", found.Code, found.Body)
	}
}

func TestImportArchive_stagesOutsideTheVaultAndCleansUp(t *testing.T) {
	srv, v := archiveServer(t, 0)
	nb, _ := srv.reg.Get("work")
	staging := nb.Layout.Import()
	// a killed earlier import left a directory; a fresh one belongs to a running import
	old := filepath.Join(staging, "import-old")
	fresh := filepath.Join(staging, "import-fresh")
	for _, d := range []string{old, fresh} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-48 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{{"a.md", "# a\n"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
	if got := dirEntries(t, staging); len(got) != 1 || got[0] != "import-fresh" {
		t.Fatalf("staging holds %v: want only the fresh directory", got)
	}
	if strings.HasPrefix(staging, nb.Layout.Vault()) {
		t.Fatalf("staging %s is inside the vault", staging)
	}
	if _, err := v.Read(".import"); err == nil {
		t.Fatal("staging reached the vault")
	}
	if fi, err := os.Stat(staging); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("staging mode: %v %v", fi, err)
	}
}

func TestImportArchive_staging_failsWhenTheFolderCannotBeMade(t *testing.T) {
	srv, _ := archiveServer(t, 0)
	nb, _ := srv.reg.Get("work")
	if err := os.MkdirAll(nb.Layout.App(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nb.Layout.Import(), []byte("a file"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{{"a.md", "# a\n"}}))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body)
	}
}

func TestImportArchive_encryptedNotebookStagesOnlyInMemory(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")
	shm := t.TempDir()
	old := secureTmpRoot
	defer func() { secureTmpRoot = old }()

	secureTmpRoot = filepath.Join(shm, "missing")
	rec := postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{{"b.md", "# b #tag\n"}}))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), "memory-backed") {
		t.Fatalf("without a RAM dir: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(nb.Layout.Import()); err == nil {
		t.Fatal("an encrypted notebook's plaintext was staged on disk")
	}

	secureTmpRoot = shm
	rec = postArchive(t, srv, "?name=a.zip", zipOf(t, []amember{{"b.md", "# b #tag\n"}}))
	if rec.Code != http.StatusOK {
		t.Fatalf("with a RAM dir: %d %s", rec.Code, rec.Body)
	}
	if got := dirEntries(t, shm); len(got) != 0 {
		t.Fatalf("RAM staging left %v", got)
	}
	if _, err := os.Stat(nb.Layout.Import()); err == nil {
		t.Fatal("an encrypted notebook's plaintext was staged on disk")
	}
	_ = filepath.WalkDir(nb.Layout.Vault(), func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, rerr := os.ReadFile(p); rerr == nil && strings.Contains(string(b), "# b #tag") {
				t.Errorf("plaintext of the import on disk: %s", p)
			}
		}
		return nil
	})
}
