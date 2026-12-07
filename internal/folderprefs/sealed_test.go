package folderprefs

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

// sealedRoot registers an encrypted, unlocked notebook root with the keyring.
func sealedRoot(t *testing.T) (string, crypt.Key) {
	t.Helper()
	root := t.TempDir()
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{3}, 32))
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	return root, k
}

// #211: an encrypted notebook's folder preferences name folders, so the
// file is sealed and the names are not readable on disk.
func TestSealedFileHidesFolderNames(t *testing.T) {
	root, _ := sealedRoot(t)
	path := filepath.Join(t.TempDir(), "folder-prefs.json")
	if _, err := Set(path, root, "zebra-folder", Pref{Emoji: "📁", Color: "#ff0000"}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("zebra")) {
		t.Fatal("the preferences file is readable")
	}
	got, err := Load(path, root)
	if err != nil || got["zebra-folder"].Emoji != "📁" {
		t.Fatalf("Load = %v %v", got, err)
	}
	if err := RenamePrefix(path, root, "zebra-folder", "zebra-moved"); err != nil {
		t.Fatal(err)
	}
	if err := DeletePrefix(path, root, "nothing"); err != nil {
		t.Fatal(err)
	}
	got, _ = Load(path, root)
	if got["zebra-moved"].Color != "#ff0000" || len(got) != 1 {
		t.Fatalf("after rename = %v", got)
	}
	if err := DeletePrefix(path, root, "zebra-moved"); err != nil {
		t.Fatal(err)
	}
	if got, _ := Load(path, root); len(got) != 0 {
		t.Fatalf("after delete = %v", got)
	}
}

// A locked notebook must never read its sealed file as empty: the next save
// would replace the user's data with nothing.
func TestLockedNotebookNeverReadsTheSealedFileAsEmpty(t *testing.T) {
	root, k := sealedRoot(t)
	path := filepath.Join(t.TempDir(), "folder-prefs.json")
	if _, err := Set(path, root, "keep", Pref{Emoji: "K"}); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(path)
	crypt.Keys.Lock(root)
	if _, err := Load(path, root); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("Load while locked: %v", err)
	}
	if _, err := Set(path, root, "other", Pref{Emoji: "O"}); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("Set while locked: %v", err)
	}
	if err := RenamePrefix(path, root, "keep", "x"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("RenamePrefix while locked: %v", err)
	}
	if err := DeletePrefix(path, root, "keep"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("DeletePrefix while locked: %v", err)
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(after, before) {
		t.Fatal("a refused write changed the sealed file")
	}
	crypt.Keys.Unlock(root, k)
	if got, err := Load(path, root); err != nil || got["keep"].Emoji != "K" {
		t.Fatalf("after unlock = %v %v", got, err)
	}
}

// A file sealed under another key is an error, not an empty map either.
func TestSealedFileWithTheWrongKeyIsAnError(t *testing.T) {
	root, _ := sealedRoot(t)
	path := filepath.Join(t.TempDir(), "folder-prefs.json")
	var other crypt.Key
	other[0] = 9
	ct, _ := crypt.Seal(other, []byte(`{"a":{"emoji":"x","color":""}}`))
	_ = os.WriteFile(path, ct, 0o600)
	if _, err := Load(path, root); !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("Load = %v, want ErrDecrypt", err)
	}
}

// A plain file inside an encrypted notebook (not converted yet) still reads,
// and the next write seals it.
func TestPlainFileInAnEncryptedNotebookReadsThenGetsSealed(t *testing.T) {
	root, _ := sealedRoot(t)
	path := filepath.Join(t.TempDir(), "folder-prefs.json")
	_ = os.WriteFile(path, []byte(`{"zebra":{"emoji":"Z","color":""}}`), 0o644)
	if got, err := Load(path, root); err != nil || got["zebra"].Emoji != "Z" {
		t.Fatalf("Load = %v %v", got, err)
	}
	if _, err := Set(path, root, "other", Pref{Emoji: "O"}); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("zebra")) {
		t.Fatal("the write did not seal the file")
	}
}
