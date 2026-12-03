package notebooks

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRollbackRename(t *testing.T) {
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })

	root := t.TempDir()
	from, to := filepath.Join(root, "new-name"), filepath.Join(root, "old-name")
	if err := os.Mkdir(from, 0o755); err != nil {
		t.Fatal(err)
	}
	rollbackRename(from, to, "old-name", "new-name")
	if _, err := os.Stat(to); err != nil || buf.Len() != 0 {
		t.Fatalf("a rollback that works is silent: %v %s", err, buf.String())
	}

	// Nothing left to move back: the rollback itself fails.
	rollbackRename(from, to, "old-name", "new-name")
	out := buf.String()
	for _, want := range []string{`"level":"ERROR"`, "notebook rename rollback failed", `"notebook":"old-name"`, `"renamed_to":"new-name"`, from} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q: %s", want, out)
		}
	}

	// Without a logger the package stays silent, and does not panic.
	SetLogger(nil)
	rollbackRename(from, to, "old-name", "new-name")
}

// A rename whose manifest cannot be rewritten puts the directory back.
func TestRename_manifestFailureRollsBack(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("file modes do not restrict root")
	}
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, nil)))
	t.Cleanup(func() { SetLogger(nil) })

	root := t.TempDir()
	reg, _ := Open(root)
	nb, err := reg.Create("old-name", "Old")
	if err != nil {
		t.Fatal(err)
	}
	dir := nb.Layout.Root()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	if _, err := reg.Rename("old-name", "new-name"); err == nil {
		t.Fatal("Rename should fail when the manifest cannot be rewritten")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the directory should be back under its old name: %v", err)
	}
	if _, ok := reg.Get("old-name"); !ok {
		t.Error("the registry should still know the old slug")
	}
	if buf.Len() != 0 {
		t.Errorf("the rollback worked and must not be reported: %s", buf.String())
	}
}
