package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

// legacyTrash trashes two notes the way an encrypted vault without the
// opaque layout does, then switches the layout on.
func legacyTrash(t *testing.T) (*Trash, *Vault, string, string) {
	t.Helper()
	v, root, _ := encVault(t)
	dir := filepath.Join(t.TempDir(), "trash")
	tr := OpenTrash(v, dir)
	_, _ = v.Write("clients/acme/q4-layoffs.md", []byte("TOP-SECRET one"), WriteOpts{})
	_, _ = v.Write("b.md", []byte("two"), WriteOpts{})
	for _, p := range []string{"clients/acme/q4-layoffs.md", "b.md"} {
		if _, err := tr.Put(p, WriteOpts{Actor: "alice"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	return tr, v, root, dir
}

func TestTrashEntriesConvertToOpaqueAndBack(t *testing.T) {
	tr, v, _, dir := legacyTrash(t)
	names, err := tr.ConvertNames()
	if err != nil || len(names) != 2 {
		t.Fatalf("ConvertNames = %v %v", names, err)
	}
	for _, n := range names {
		if changed, err := tr.EncryptEntry(n); err != nil || !changed {
			t.Fatalf("EncryptEntry(%s) = %v %v", n, changed, err)
		}
	}
	for _, n := range trashFiles(t, dir) {
		if strings.Contains(n, "acme") || strings.Contains(n, "layoffs") || strings.HasSuffix(n, ".md") {
			t.Fatalf("trash still shows a name: %q (%v)", n, trashFiles(t, dir))
		}
	}
	list, err := tr.List()
	if err != nil || len(list) != 2 {
		t.Fatalf("List = %+v %v", list, err)
	}
	for _, e := range list {
		if !validID(e.Name) || e.Actor != "alice" || e.OrigPath == "" || e.Sha == "" {
			t.Fatalf("entry = %+v", e)
		}
	}
	// Encrypting again changes nothing.
	for _, e := range list {
		if changed, err := tr.EncryptEntry(e.Name); err != nil || changed {
			t.Fatalf("second EncryptEntry = %v %v", changed, err)
		}
	}
	// An opaque entry restores like any other.
	var q4 TrashEntry
	for _, e := range list {
		if e.OrigPath == "clients/acme/q4-layoffs.md" {
			q4 = e
		}
	}
	if rel, err := tr.Restore(q4.Name); err != nil || rel != q4.OrigPath {
		t.Fatalf("Restore = %q %v", rel, err)
	}
	if got, _ := v.Read(q4.OrigPath); string(got) != "TOP-SECRET one" {
		t.Fatalf("restored = %q", got)
	}
	_, _ = tr.Put(q4.OrigPath, WriteOpts{})

	// And back to plain trash names.
	for _, e := range mustList(t, tr) {
		if changed, err := tr.DecryptEntry(e.Name); err != nil || !changed {
			t.Fatalf("DecryptEntry(%s) = %v %v", e.Name, changed, err)
		}
	}
	files := trashFiles(t, dir)
	var sawName bool
	for _, n := range files {
		if validID(n) || strings.HasPrefix(n, ".") {
			t.Fatalf("an opaque trash file survived: %v", files)
		}
		if n == "clients_acme_q4-layoffs.md" {
			sawName = true
		}
	}
	if !sawName {
		t.Fatalf("legacy names not restored: %v", files)
	}
	for _, e := range mustList(t, tr) {
		if changed, err := tr.DecryptEntry(e.Name); err != nil || changed {
			t.Fatalf("second DecryptEntry = %v %v", changed, err)
		}
	}
}

func mustList(t *testing.T, tr *Trash) []TrashEntry {
	t.Helper()
	l, err := tr.List()
	if err != nil {
		t.Fatal(err)
	}
	return l
}

// A crash after the new entry was written and before the old one was
// removed must not leave two entries behind on the retry.
func TestEncryptEntryRecognisesItsOwnTwin(t *testing.T) {
	tr, _, _, dir := legacyTrash(t)
	names, _ := tr.ConvertNames()
	var legacy string
	for _, n := range names {
		if strings.Contains(n, "b.md") {
			legacy = n
		}
	}
	// Keep a copy of the legacy entry, convert, then put the copy back.
	body, _ := os.ReadFile(filepath.Join(dir, legacy))
	side, _ := os.ReadFile(filepath.Join(dir, legacy+".json"))
	if _, err := tr.EncryptEntry(legacy); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, legacy), body, 0o644)
	_ = os.WriteFile(filepath.Join(dir, legacy+".json"), side, 0o644)

	before := len(mustList(t, tr))
	if changed, err := tr.EncryptEntry(legacy); err != nil || !changed {
		t.Fatalf("retry = %v %v", changed, err)
	}
	if got := len(mustList(t, tr)); got != before-1 {
		t.Fatalf("entries %d -> %d, want the legacy twin gone and no new id", before, got)
	}
}

func TestDecryptEntryRecognisesItsOwnTwin(t *testing.T) {
	tr, _, _, dir := legacyTrash(t)
	names, _ := tr.ConvertNames()
	for _, n := range names {
		_, _ = tr.EncryptEntry(n)
	}
	list := mustList(t, tr)
	target := list[0]
	// Decrypt once, then put the opaque copy back as a crash would leave it.
	body, _ := os.ReadFile(filepath.Join(dir, target.Name))
	side, _ := os.ReadFile(filepath.Join(dir, target.Name+".json"))
	if _, err := tr.DecryptEntry(target.Name); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(dir, target.Name), body, 0o644)
	_ = os.WriteFile(filepath.Join(dir, target.Name+".json"), side, 0o600)
	before := len(trashFiles(t, dir))
	if changed, err := tr.DecryptEntry(target.Name); err != nil || !changed {
		t.Fatalf("retry = %v %v", changed, err)
	}
	if got := len(trashFiles(t, dir)); got != before-2 {
		t.Fatalf("files %d -> %d: a duplicate plain entry was written", before, got)
	}
}

func TestTrashConvertErrors(t *testing.T) {
	tr, _, root, dir := legacyTrash(t)
	if _, err := tr.EncryptEntry("../x"); err == nil {
		t.Fatal("invalid name accepted")
	}
	if _, err := tr.DecryptEntry("not-an-id"); err == nil {
		t.Fatal("an invalid name was accepted")
	}
	if changed, err := tr.DecryptEntry("some.md"); err != nil || changed {
		t.Fatalf("a legacy name is a no-op for DecryptEntry: %v %v", changed, err)
	}
	if _, err := tr.EncryptEntry("missing.md"); err == nil {
		t.Fatal("a missing entry was converted")
	}
	// An entry without a record converts, with no origin.
	_ = os.WriteFile(filepath.Join(dir, "orphan.md"), []byte("no sidecar"), 0o644)
	if changed, err := tr.EncryptEntry("orphan.md"); err != nil || !changed {
		t.Fatalf("no sidecar: %v %v", changed, err)
	}
	crypt.Keys.Lock(root)
	if _, err := tr.EncryptEntry("b.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
	if _, err := tr.DecryptEntry(NewID()); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked decrypt: %v", err)
	}
	_ = bytes.MinRead
	_ = time.Now
}
