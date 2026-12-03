package vault

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// captureLog routes the package's reports into the returned buffer for
// the length of the test.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })
	return &buf
}

func wantLog(t *testing.T, buf *bytes.Buffer, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(buf.String(), w) {
			t.Errorf("log missing %q: %s", w, buf)
		}
	}
}

func TestSyncDir(t *testing.T) {
	buf := captureLog(t)
	dir := t.TempDir()
	syncDir(dir)
	if buf.Len() != 0 {
		t.Errorf("a successful sync is silent: %s", buf)
	}
	gone := filepath.Join(dir, "gone")
	syncDir(gone)
	wantLog(t, buf, `"level":"WARN"`, "vault: directory sync failed", gone)
}

// Without a logger installed the package stays silent, and does not panic.
func TestReports_withoutLogger(t *testing.T) {
	SetLogger(nil)
	syncDir(filepath.Join(t.TempDir(), "gone"))
	rollbackRename(filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b"), "x")
}

func TestRollbackRename(t *testing.T) {
	buf := captureLog(t)
	dir := t.TempDir()
	from, to := filepath.Join(dir, "in-trash.md"), filepath.Join(dir, "note.md")
	if err := os.WriteFile(from, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	rollbackRename(from, to, "trash: sidecar write failed")
	if _, err := os.Stat(to); err != nil || buf.Len() != 0 {
		t.Fatalf("rollback should move the file back silently: %v %s", err, buf)
	}
	// Nothing left to move: the rollback itself fails.
	rollbackRename(from, to, "trash: sidecar write failed")
	wantLog(t, buf, `"level":"ERROR"`, "vault: rollback failed", "trash: sidecar write failed", from, to)
}

// A note whose sidecar cannot be written goes back where it was.
func TestTrash_putRollsBackWhenSidecarFails(t *testing.T) {
	buf := captureLog(t)
	root := t.TempDir()
	write(t, root, "a.md", "x")
	v := Open(root)
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(v, dir)
	// The sidecar's path is taken by a directory: it cannot be written.
	if err := os.MkdirAll(filepath.Join(dir, "a.md.json", "blocker"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.Put("a.md", WriteOpts{}); err == nil {
		t.Fatal("Put should fail when the sidecar cannot be written")
	}
	if _, err := v.Read("a.md"); err != nil {
		t.Errorf("the note should be back in the vault: %v", err)
	}
	if strings.Contains(buf.String(), "rollback failed") {
		t.Errorf("the rollback worked and must not be reported: %s", buf)
	}
}

func TestTrash_unreadableSidecarIsReported(t *testing.T) {
	buf := captureLog(t)
	root := t.TempDir()
	write(t, root, "a.md", "x")
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(Open(root), dir)
	entries, err := tr.Put("a.md", WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, entries[0].Name+".json"), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.List(); err != nil {
		t.Fatal(err)
	}
	wantLog(t, buf, `"level":"WARN"`, "trash: unreadable sidecar", entries[0].Name)
}

// Deleting a trashed note also deletes its sidecar. A sidecar that will
// not go is left behind, and said so; one that is simply absent is not
// worth a line.
func TestTrash_sidecarLeftBehindIsReported(t *testing.T) {
	buf := captureLog(t)
	root := t.TempDir()
	write(t, root, "a.md", "x")
	write(t, root, "b.md", "y")
	write(t, root, "c.md", "z")
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(Open(root), dir)

	block := func(rel string) string {
		t.Helper()
		entries, err := tr.Put(rel, WriteOpts{})
		if err != nil {
			t.Fatal(err)
		}
		side := filepath.Join(dir, entries[0].Name+".json")
		if err := os.Remove(side); err != nil {
			t.Fatal(err)
		}
		return entries[0].Name
	}

	// Absent sidecar: silent.
	gone := block("a.md")
	if err := tr.Delete(gone); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Fatalf("a missing sidecar is not a failure: %s", buf)
	}

	// A sidecar path that cannot be removed (a non-empty directory).
	stuck := block("b.md")
	if err := os.MkdirAll(filepath.Join(dir, stuck+".json", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := tr.Delete(stuck); err != nil {
		t.Fatal(err)
	}
	wantLog(t, buf, `"level":"WARN"`, "trash: sidecar not removed", stuck+".json")

	// The same through the bulk path.
	buf.Reset()
	bulk := block("c.md")
	if err := os.MkdirAll(filepath.Join(dir, bulk+".json", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	if n, err := tr.Empty(); err != nil || n != 1 {
		t.Fatalf("Empty = %d, %v", n, err)
	}
	wantLog(t, buf, "trash: sidecar not removed", bulk+".json")
}

func TestRemoveSidecar(t *testing.T) {
	buf := captureLog(t)
	dir := t.TempDir()
	removeSidecar(filepath.Join(dir, "absent.md.json"))
	if buf.Len() != 0 {
		t.Fatalf("a missing sidecar is not a failure: %s", buf)
	}
	side := filepath.Join(dir, "ghost.md.json")
	if err := os.MkdirAll(filepath.Join(side, "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	removeSidecar(side)
	wantLog(t, buf, `"level":"WARN"`, "trash: sidecar not removed", side)
}
