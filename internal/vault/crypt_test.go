package vault

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

func encVault(t *testing.T) (*Vault, string, crypt.Key) {
	t.Helper()
	root := t.TempDir()
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{7}, 32))
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	return Open(root), root, k
}

func TestEncryptedWriteReadRoundTrip(t *testing.T) {
	v, root, _ := encVault(t)
	body := []byte("# secret\nTOP-SECRET-PLAINTEXT")
	res, err := v.Write("n/a.md", body, WriteOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Sha != shaHex(body) || res.Size != int64(len(body)) {
		t.Fatalf("result must describe plaintext: %+v", res)
	}
	raw, _ := os.ReadFile(filepath.Join(root, "n", "a.md"))
	if bytes.Contains(raw, []byte("TOP-SECRET")) || !crypt.IsEncrypted(raw) {
		t.Fatal("file on disk is not ciphertext")
	}
	got, err := v.Read("n/a.md")
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read: %q %v", got, err)
	}
	// BaseSha is of the plaintext.
	if _, err := v.Write("n/a.md", []byte("v2"), WriteOpts{BaseSha: shaHex(body)}); err != nil {
		t.Fatalf("base sha write: %v", err)
	}
	if _, err := v.Write("n/a.md", []byte("v3"), WriteOpts{BaseSha: shaHex(body)}); !errors.Is(err, ErrConflict) {
		t.Fatalf("want ErrConflict, got %v", err)
	}
}

func TestEncryptedStatAndTreeReportPlaintextSize(t *testing.T) {
	v, _, _ := encVault(t)
	body := bytes.Repeat([]byte("x"), 1234)
	_, _ = v.Write("a.md", body, WriteOpts{})
	size, _, err := v.Stat("a.md")
	if err != nil || size != 1234 {
		t.Fatalf("stat size = %d err %v", size, err)
	}
	tree, err := v.Tree()
	if err != nil || len(tree.Children) != 1 || tree.Children[0].Size != 1234 {
		t.Fatalf("tree: %+v %v", tree, err)
	}
}

func TestLockedVaultRefusesAccess(t *testing.T) {
	v, root, _ := encVault(t)
	_, _ = v.Write("a.md", []byte("hi"), WriteOpts{})
	crypt.Keys.Lock(root)
	if _, err := v.Read("a.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("read: want ErrLocked, got %v", err)
	}
	if _, err := v.Write("b.md", []byte("x"), WriteOpts{}); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("write: want ErrLocked, got %v", err)
	}
	if _, err := v.Write("a.md", []byte("x"), WriteOpts{BaseSha: "abc"}); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("write base: want ErrLocked, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "b.md")); err == nil {
		t.Fatal("locked write created a file")
	}
}

func TestEncryptedVaultToleratesPlainFiles(t *testing.T) {
	v, root, _ := encVault(t)
	write(t, root, "old.md", "legacy plaintext")
	got, err := v.Read("old.md")
	if err != nil || string(got) != "legacy plaintext" {
		t.Fatalf("mixed state read: %q %v", got, err)
	}
	size, _, _ := v.Stat("old.md")
	if size != int64(len("legacy plaintext")) {
		t.Fatalf("plain stat size %d", size)
	}
}

func TestCiphertextInPlainVaultIsLocked(t *testing.T) {
	root := t.TempDir()
	var k crypt.Key
	ct, _ := crypt.Seal(k, []byte("x"))
	write(t, root, "a.md", string(ct))
	if _, err := Open(root).Read("a.md"); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("want ErrLocked, got %v", err)
	}
}

func TestCorruptCiphertextIsError(t *testing.T) {
	v, root, _ := encVault(t)
	_, _ = v.Write("a.md", []byte("hello"), WriteOpts{})
	p := filepath.Join(root, "a.md")
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o644)
	if _, err := v.Read("a.md"); !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
}

func TestReadFileDecodesAbsolutePath(t *testing.T) {
	v, root, _ := encVault(t)
	_, _ = v.Write("a.md", []byte("hello"), WriteOpts{})
	got, err := v.ReadFile(filepath.Join(root, "a.md"))
	if err != nil || string(got) != "hello" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := v.ReadFile(filepath.Join(root, "nope.md")); err == nil {
		t.Fatal("missing file must error")
	}
}

func TestEncryptedTrashRoundTrip(t *testing.T) {
	v, root, _ := encVault(t)
	body := []byte("trash me TOP-SECRET")
	_, _ = v.Write("a.md", body, WriteOpts{})
	tdir := filepath.Join(t.TempDir(), "trash")
	_ = os.MkdirAll(tdir, 0o755)
	tr := OpenTrash(v, tdir)
	if _, err := tr.Put("a.md", WriteOpts{BaseSha: shaHex(body)}); err != nil {
		t.Fatalf("put: %v", err)
	}
	entries, _ := tr.List()
	if len(entries) != 1 {
		t.Fatalf("entries %d", len(entries))
	}
	raw, _ := os.ReadFile(filepath.Join(tdir, entries[0].Name))
	if bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("trashed note is plaintext on disk")
	}
	_, got, err := tr.Read(entries[0].Name)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("trash read %q %v", got, err)
	}
	if _, err := tr.Restore(entries[0].Name); err != nil {
		t.Fatal(err)
	}
	got, err = v.Read("a.md")
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("restored %q %v", got, err)
	}
	_ = root
}

func TestVaultConvertBothWays(t *testing.T) {
	v, root, _ := encVault(t)
	crypt.Keys.Enable(root)                         // keep registered
	write(t, root, "plain.md", "legacy TOP-SECRET") // plaintext in an enabled vault
	write(t, root, ".hidden.md", "ignored")
	_ = os.MkdirAll(filepath.Join(root, ".git"), 0o755)
	write(t, root, ".git/x", "g")
	write(t, root, "sub/two.md", "two")

	files, err := v.ConvertFiles()
	if err != nil || len(files) != 2 {
		t.Fatalf("files %v err %v", files, err)
	}
	for _, f := range files {
		if ch, err := v.Convert(f, true); err != nil || !ch {
			t.Fatalf("encrypt %s: %v %v", f, ch, err)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(root, "plain.md"))
	if bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("still plaintext")
	}
	if got, _ := v.Read("plain.md"); string(got) != "legacy TOP-SECRET" {
		t.Fatalf("read after encrypt %q", got)
	}
	if ch, _ := v.Convert("plain.md", true); ch {
		t.Fatal("second encrypt must be a no-op")
	}
	if ch, err := v.Convert("plain.md", false); err != nil || !ch {
		t.Fatalf("decrypt %v %v", ch, err)
	}
	raw, _ = os.ReadFile(filepath.Join(root, "plain.md"))
	if string(raw) != "legacy TOP-SECRET" {
		t.Fatalf("decrypt on disk %q", raw)
	}
	if _, err := v.Convert("../x", true); err == nil {
		t.Fatal("bad path must error")
	}
	if _, err := v.Convert("missing.md", true); err == nil {
		t.Fatal("missing must error")
	}
	crypt.Keys.Lock(root)
	if _, err := v.Convert("sub/two.md", false); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked convert: %v", err)
	}
}

func TestTrashConvert(t *testing.T) {
	v, _, _ := encVault(t)
	tdir := t.TempDir()
	write(t, tdir, "a.md", "trashed TOP-SECRET")
	write(t, tdir, "a.md.json", "{}")
	tr := OpenTrash(v, tdir)
	names, err := tr.ConvertNames()
	if err != nil || len(names) != 1 || names[0] != "a.md" {
		t.Fatalf("names %v %v", names, err)
	}
	if ch, err := tr.Convert("a.md", true); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	raw, _ := os.ReadFile(filepath.Join(tdir, "a.md"))
	if bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("plaintext remained")
	}
	if _, err := tr.Convert("../a.md", true); err == nil {
		t.Fatal("bad name must error")
	}
	if n, err := OpenTrash(v, filepath.Join(tdir, "nope")).ConvertNames(); err != nil || n != nil {
		t.Fatalf("missing dir: %v %v", n, err)
	}
}
