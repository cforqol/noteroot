package notebooks

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/index"
	"noteroot/internal/vault"
)

func indexOnDisk(l Layout) bool {
	_, err := os.Stat(l.IndexDB())
	return err == nil
}

func buildIndex(t *testing.T, l Layout, word string) {
	t.Helper()
	_ = os.WriteFile(filepath.Join(l.Vault(), "n.md"), []byte(word+"\n"), 0o644)
	idx, _, err := index.Open(context.Background(), l.IndexDB(), l.StateDB())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = idx.Close() }()
	if _, err := idx.Update(context.Background(), vault.Open(l.Vault())); err != nil {
		t.Fatal(err)
	}
}

func TestEncryptionKeepsTheSearchIndexOffDisk(t *testing.T) {
	reg, l := retentionFixture(t, "")
	for _, d := range l.Dirs() {
		_ = os.MkdirAll(d, 0o755)
	}
	t.Cleanup(func() { forgetKeys(l); index.SetVolatile(l.IndexDB(), false) })

	buildIndex(t, l, "plainword")
	if !indexOnDisk(l) {
		t.Fatal("precondition: plaintext index on disk")
	}

	e, _ := fastEnc(t, "correct horse")
	if _, err := reg.SetEncryption("work", e); err != nil {
		t.Fatal(err)
	}
	if indexOnDisk(l) {
		t.Fatal("enabling encryption must delete the on-disk index")
	}
	buildIndex(t, l, "secretword")
	if indexOnDisk(l) {
		t.Fatal("index written to disk for an encrypted notebook")
	}

	// Lock drops the in-memory copy; it is not on disk either.
	if err := reg.Lock("work"); err != nil {
		t.Fatal(err)
	}
	idx, _, _ := index.Open(context.Background(), l.IndexDB(), l.StateDB())
	hits, _ := idx.Search(context.Background(), "secretword", 5)
	_ = idx.Close()
	if len(hits) != 0 || indexOnDisk(l) {
		t.Fatalf("lock must forget the index (hits=%d, onDisk=%v)", len(hits), indexOnDisk(l))
	}

	// Disabling returns the index to disk.
	if _, err := reg.SetEncryption("work", nil); err != nil {
		t.Fatal(err)
	}
	buildIndex(t, l, "plainagain")
	if !indexOnDisk(l) {
		t.Fatal("index should be back on disk after decrypt")
	}
}

func TestReopenWithEncryptedNotebookRemovesStaleIndex(t *testing.T) {
	reg, l := retentionFixture(t, "")
	for _, d := range l.Dirs() {
		_ = os.MkdirAll(d, 0o755)
	}
	t.Cleanup(func() { forgetKeys(l); index.SetVolatile(l.IndexDB(), false) })
	e, _ := fastEnc(t, "correct horse")
	_, _ = reg.SetEncryption("work", e)

	// A crash left a plaintext index behind; the next start must remove it.
	_ = os.WriteFile(l.IndexDB(), []byte("PLAINTEXT"), 0o644)
	index.SetVolatile(l.IndexDB(), false)
	if _, problems := Open(filepath.Dir(filepath.Dir(l.Root()))); len(problems) != 0 {
		t.Fatal(problems)
	}
	if indexOnDisk(l) {
		t.Fatal("stale index survived startup")
	}
}

func TestRenameAndDeleteMoveVolatileIndex(t *testing.T) {
	reg, l := retentionFixture(t, "")
	for _, d := range l.Dirs() {
		_ = os.MkdirAll(d, 0o755)
	}
	e, _ := fastEnc(t, "correct horse")
	_, _ = reg.SetEncryption("work", e)
	nb, err := reg.Rename("work", "play")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetKeys(nb.Layout); index.SetVolatile(nb.Layout.IndexDB(), false) })
	buildIndex(t, nb.Layout, "afterrename")
	if indexOnDisk(nb.Layout) {
		t.Fatal("renamed encrypted notebook writes its index to disk")
	}
	if _, err := reg.Delete("play"); err != nil {
		t.Fatal(err)
	}
}

func TestRenamingAPlainNotebookKeepsItsIndexOnDisk(t *testing.T) {
	reg, l := retentionFixture(t, "")
	for _, d := range l.Dirs() {
		_ = os.MkdirAll(d, 0o755)
	}
	nb, err := reg.Rename("work", "plain2")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { index.SetVolatile(nb.Layout.IndexDB(), false) })
	buildIndex(t, nb.Layout, "plainword")
	if !indexOnDisk(nb.Layout) {
		t.Fatal("a plain notebook's index must stay on disk")
	}
}
