package httpapi

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/config"
	"noteroot/internal/index"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

type dupAnswer struct {
	Distance int `json:"distance"`
	Groups   []struct {
		Size  int `json:"size"`
		Notes []struct {
			Path     string `json:"path"`
			Title    string `json:"title"`
			Distance int    `json:"distance"`
		} `json:"notes"`
	} `json:"groups"`
	Building bool `json:"building"`
}

func dupBody(seed int64, n int, changed ...int) string {
	r := rand.New(rand.NewSource(seed))
	w := make([]string, n)
	for i := range w {
		w[i] = fmt.Sprintf("w%dx%d", r.Intn(5000), r.Intn(7))
	}
	for _, i := range changed {
		w[i] = "changed" + w[i]
	}
	return strings.Join(w, " ")
}

func dupFiles() map[string]string {
	return map[string]string{
		"a.md":     "---\ntitle: Alpha\n---\n" + dupBody(1, 150),
		"dir/b.md": "---\ntitle: Beta\n---\n" + dupBody(1, 150, 10, 70, 120),
		"x.md":     "---\ntitle: Other\n---\n" + dupBody(2, 150),
		"short.md": "tiny",
	}
}

func getDups(t *testing.T, srv *Server, query string) (*dupAnswer, int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec := get(t, srv, "/n/work/duplicates"+query, nil)
		if rec.Code == http.StatusAccepted && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
			continue
		}
		var out dupAnswer
		if rec.Code == http.StatusOK {
			decodeJSON(t, rec, &out)
		}
		return &out, rec.Code
	}
}

func TestDuplicates_reportsNearNotesAndNotUnrelatedOnes(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, dupFiles()))
	out, code := getDups(t, srv, "")
	if code != http.StatusOK || len(out.Groups) != 1 {
		t.Fatalf("%d %+v", code, out)
	}
	g := out.Groups[0]
	if g.Size != 2 || len(g.Notes) != 2 || g.Notes[0].Path != "a.md" || g.Notes[0].Title != "Alpha" || g.Notes[1].Path != "dir/b.md" || g.Notes[1].Distance == 0 {
		t.Fatalf("group = %+v", g)
	}
	if out.Distance != 10 {
		t.Errorf("default distance = %d", out.Distance)
	}
}

func TestDuplicates_distanceParameterIsValidatedAndApplied(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, dupFiles()))
	if out, code := getDups(t, srv, "?distance=0"); code != http.StatusOK || len(out.Groups) != 0 {
		t.Errorf("distance 0: %d %+v", code, out)
	}
	for _, q := range []string{"?distance=-1", "?distance=17", "?distance=x", "?limit=0", "?limit=201", "?limit=x"} {
		if rec := get(t, srv, "/n/work/duplicates"+q, nil); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", q, rec.Code)
		}
	}
}

func TestDuplicates_limitCutsGroups(t *testing.T) {
	files := map[string]string{}
	for g := 0; g < 3; g++ {
		for i := 0; i < 2; i++ {
			files[fmt.Sprintf("g%d-%d.md", g, i)] = dupBody(int64(40+g), 150, i)
		}
	}
	srv := newTestServer(t, config.AuthNone, notesFixture(t, files))
	if out, _ := getDups(t, srv, "?limit=2"); len(out.Groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(out.Groups))
	}
}

func TestDuplicates_neverWritesToTheVault(t *testing.T) {
	reg := notesFixture(t, dupFiles())
	srv := newTestServer(t, config.AuthNone, reg)
	nb, _ := reg.Get("work")
	before := rawVaultSnapshot(t, nb.Layout.Vault())
	getDups(t, srv, "")
	if after := rawVaultSnapshot(t, nb.Layout.Vault()); after != before {
		t.Fatalf("vault changed:\n%s\n%s", before, after)
	}
}

func TestDuplicates_unknownNotebookAndMissingAuth(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, dupFiles()))
	if rec := get(t, srv, "/n/nope/duplicates", nil); rec.Code != http.StatusNotFound {
		t.Errorf("unknown notebook: %d", rec.Code)
	}
	secured := newTestServer(t, config.AuthForward, notesFixture(t, dupFiles()))
	if rec := get(t, secured, "/n/work/duplicates", nil); rec.Code != http.StatusUnauthorized && rec.Code != http.StatusForbidden {
		t.Errorf("without credentials: %d", rec.Code)
	}
}

func TestDuplicates_lockedEncryptedNotebookAnswers423AndLogsNoNames(t *testing.T) {
	srv := encServer(t, dupFiles())
	enableEnc(t, srv)
	l, buf := captureLogger()
	srv.log = l
	if rec := postJSON(t, srv, "/n/work/encryption/lock", ""); rec.Code != http.StatusOK {
		t.Fatalf("lock: %d", rec.Code)
	}
	rec := get(t, srv, "/n/work/duplicates", nil)
	if rec.Code != http.StatusLocked {
		t.Fatalf("locked: %d %s", rec.Code, rec.Body)
	}
	capturedLogMu.Lock()
	out := buf.String()
	capturedLogMu.Unlock()
	if strings.Contains(out, "Alpha") || strings.Contains(out, "a.md") {
		t.Errorf("log leaks names:\n%s", out)
	}
}

func TestDuplicates_unlockedEncryptedNotebookReportsGroups(t *testing.T) {
	srv := encServer(t, dupFiles())
	enableEnc(t, srv)
	out, code := getDups(t, srv, "")
	if code != http.StatusOK || len(out.Groups) != 1 {
		t.Fatalf("%d %+v", code, out)
	}
}

func TestDuplicates_answers202WhileTheFirstBuildRuns(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, dupFiles()))
	srv.idxc.wait = 20 * time.Millisecond
	g := newBuildGate(2)
	srv.idxc.progressHook = g.hook
	rec := get(t, srv, "/n/work/duplicates", nil)
	if rec.Code != http.StatusAccepted || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("first: %d %v", rec.Code, rec.Header())
	}
	close(g.release)
	if _, code := getDups(t, srv, ""); code != http.StatusOK {
		t.Fatalf("after build: %d", code)
	}
}

// rawVaultSnapshot lists every file under root with its size and mtime.
func rawVaultSnapshot(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		fmt.Fprintf(&b, "%s %d %d\n", p, fi.Size(), fi.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestDuplicates_refreshFailureIs500AndLeaksNoDetail(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, dupFiles()))
	srv.idxc.update = func(context.Context, *index.Index, *vault.Vault) error { return errors.New("disk on fire") }
	rec := get(t, srv, "/n/work/duplicates", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "disk on fire") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestDuplicates_unopenableIndexIs500(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, dupFiles()))
	nb, _ := srv.reg.Get("work")
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	nb.Layout = notebooks.NewLayout(file)
	if rec := get(t, srv, "/n/work/duplicates", nil); rec.Code != http.StatusInternalServerError {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}
