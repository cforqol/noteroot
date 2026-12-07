package vault

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

// A note sealed under another key cannot be converted, and nothing of the
// plain original is removed.
func TestEncryptFailsOnAForeignKeyFile(t *testing.T) {
	_, root, _, c := opaqueConverter(t)
	ct, _ := crypt.Seal(nameKey(t), []byte("someone else's"))
	if err := os.WriteFile(filepath.Join(root, "foreign.md"), ct, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Encrypt("foreign.md"); err == nil {
		t.Fatal("a file sealed under another key was converted")
	}
	if _, err := os.Stat(filepath.Join(root, "foreign.md")); err != nil {
		t.Fatal("the original was removed")
	}
	if idFiles(t, root) != 0 {
		t.Fatalf("a partial copy was left: %v", diskNames(t, root))
	}
}

func TestDecryptFailsOnACorruptOpaqueFile(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	writePlain(t, root, "a.md", "body", time.Now())
	_, _ = c.Encrypt("a.md")
	_ = c.Finish(true)
	id, _ := mustIndex(t, v).Lookup("a.md")
	p := filepath.Join(root, FileFor(id))
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o644)
	d, _ := v.NewOpaqueConverter()
	if _, err := d.Decrypt("a.md"); err == nil {
		t.Fatal("a corrupt file was decrypted")
	}
	if _, err := os.Stat(filepath.Join(root, "a.md")); !os.IsNotExist(err) {
		t.Fatal("a partial plain file was left")
	}
	if _, ok := mustIndex(t, v).Lookup("a.md"); !ok {
		t.Fatal("the index forgot a note it could not decrypt")
	}
}

func TestEncryptRecoversAnIndexEntryWhoseFileIsGone(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	writePlain(t, root, "a.md", "body", time.Now())
	_, _ = c.Encrypt("a.md")
	_ = c.Flush()
	id, _ := mustIndex(t, v).Lookup("a.md")
	_ = os.Remove(filepath.Join(root, FileFor(id)))
	// The plain original comes back (a restore from backup, say).
	writePlain(t, root, "a.md", "body", time.Now())
	c2, _ := v.NewOpaqueConverter()
	if changed, err := c2.Encrypt("a.md"); err != nil || !changed {
		t.Fatalf("Encrypt = %v %v", changed, err)
	}
	_ = c2.Finish(true)
	if got, err := v.Read("a.md"); err != nil || string(got) != "body" {
		t.Fatalf("Read = %q %v", got, err)
	}
}

func TestFlushWithNothingPendingIsANoOp(t *testing.T) {
	_, _, _, c := opaqueConverter(t)
	if err := c.Flush(); err != nil {
		t.Fatal(err)
	}
}

func TestFlushReportsAManifestThatCannotBeSaved(t *testing.T) {
	_, root, _, c := opaqueConverter(t)
	writePlain(t, root, "a.md", "x", time.Now())
	_, _ = c.Encrypt("a.md")
	breakManifestSave(t, root)
	if err := c.Flush(); err == nil {
		t.Fatal("Flush succeeded without a saved manifest")
	}
	if _, err := os.Stat(filepath.Join(root, "a.md")); err != nil {
		t.Fatal("the plain original was removed before the manifest was safe")
	}
}

func TestTrashConvertRefusesBrokenEntries(t *testing.T) {
	tr, _, _, dir := legacyTrash(t)
	names, _ := tr.ConvertNames()
	// A record that does not parse.
	_ = os.WriteFile(filepath.Join(dir, names[0]+".json"), []byte("{broken"), 0o644)
	if _, err := tr.EncryptEntry(names[0]); err == nil {
		t.Fatal("a corrupt record was converted")
	}
	// An opaque entry whose file is gone.
	id := NewID()
	k, _ := tr.vault.state().Require()
	_ = writeSidecarSealed(filepath.Join(dir, id+".json"), TrashEntry{Name: id, OrigPath: "x.md"}, k)
	if _, err := tr.DecryptEntry(id); err == nil {
		t.Fatal("an entry without its file was decrypted")
	}
	// An opaque entry whose record is corrupt.
	id2 := NewID()
	ct, _ := crypt.Seal(k, []byte("x"))
	_ = os.WriteFile(filepath.Join(dir, id2), ct, 0o644)
	_ = os.WriteFile(filepath.Join(dir, id2+".json"), []byte("garbage"), 0o600)
	if _, err := tr.DecryptEntry(id2); err == nil {
		t.Fatal("a corrupt sealed record was decrypted")
	}
}

func TestAllFilesCoversBothLayouts(t *testing.T) {
	v, root, _, c := opaqueConverter(t)
	writePlain(t, root, "plain.md", "p", time.Now())
	_, _ = v.Write("opaque.md", []byte("o"), WriteOpts{})
	files, err := v.AllFiles()
	if err != nil || len(files) != 2 {
		t.Fatalf("AllFiles = %v %v", files, err)
	}
	_ = c
	plain := Open(t.TempDir())
	if files, err := plain.AllFiles(); err != nil || len(files) != 0 {
		t.Fatalf("plain vault AllFiles = %v %v", files, err)
	}
}
