package notebooks

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

func TestDecryptToEdges(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	_ = os.WriteFile(filepath.Join(l.Trash(), "old.md.json"), []byte("{}"), 0o644)    // sidecar: skipped
	_ = os.WriteFile(filepath.Join(l.Vault(), ".hidden.md"), []byte("secret"), 0o644) // dotfile: skipped
	p, _ := f.nb.Manifest.Encryption.Params()
	k, _ := p.Unlock([]byte("correct horse"))

	out := filepath.Join(t.TempDir(), "o")
	n, err := DecryptTo(context.Background(), l, k, out)
	if err != nil || n != 4 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	if _, err := os.Stat(filepath.Join(out, "trash", "old.md.json")); err == nil {
		t.Fatal("sidecar must not be copied")
	}
	if _, err := os.Stat(filepath.Join(out, "vault", ".hidden.md")); err == nil {
		t.Fatal("dotfile must not be copied")
	}

	// Missing source directories are fine.
	_ = os.RemoveAll(l.Trash())
	_ = os.RemoveAll(l.Resources())
	if n, err := DecryptTo(context.Background(), l, k, filepath.Join(t.TempDir(), "o2")); err != nil || n != 2 {
		t.Fatalf("n=%d err=%v", n, err)
	}

	// Cancelled context.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := DecryptTo(ctx, l, k, filepath.Join(t.TempDir(), "o3")); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	// Output path that is a file.
	file := filepath.Join(t.TempDir(), "f")
	_ = os.WriteFile(file, []byte("x"), 0o644)
	if _, err := DecryptTo(context.Background(), l, k, file); err == nil {
		t.Fatal("file as out dir must fail")
	}
}

func TestDecryptCopyFailureLeavesNoPartialFile(t *testing.T) {
	dir := t.TempDir()
	var k crypt.Key
	k[0] = 1
	ct, _ := crypt.Seal(k, bytes.Repeat([]byte("x"), 3*crypt.ChunkSize))
	ct[len(ct)-1] ^= 1 // corrupt the final chunk, after earlier chunks decrypted fine
	src := filepath.Join(dir, "src")
	_ = os.WriteFile(src, ct, 0o644)
	dst := filepath.Join(dir, "out", "dst")
	if err := decryptCopy(src, dst, k); !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("got %v", err)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Fatal("partial plaintext file left behind")
	}
	if err := decryptCopy(filepath.Join(dir, "missing"), dst, k); err == nil {
		t.Fatal("missing source must fail")
	}
	// Existing destination is never overwritten.
	_ = os.WriteFile(dst, []byte("keep"), 0o644)
	plain := filepath.Join(dir, "plain")
	_ = os.WriteFile(plain, []byte("p"), 0o644)
	if err := decryptCopy(plain, dst, k); err == nil {
		t.Fatal("must not overwrite")
	}
	if b, _ := os.ReadFile(dst); string(b) != "keep" {
		t.Fatalf("destination clobbered: %q", b)
	}
}

func TestSetEncryptionManifestErrors(t *testing.T) {
	reg, l := retentionFixture(t, "")
	t.Cleanup(func() { forgetKeys(l) })
	e, _ := fastEnc(t, "correct horse")
	_, _ = reg.SetEncryption("work", e)
	if err := os.Remove(l.Manifest()); err != nil {
		t.Fatal(err)
	}
	if _, err := reg.SetEncryption("work", nil); err == nil {
		t.Fatal("removing from a missing manifest must fail")
	}
	if _, err := reg.SetEncryption("work", e); err == nil {
		t.Fatal("writing to a missing manifest must fail")
	}
	if nb, _ := reg.Get("work"); !nb.Manifest.Encrypted() {
		t.Fatal("failed write must not change the in-memory notebook")
	}
	if reg.Unlocked("nope") {
		t.Fatal("unknown notebook is not unlocked")
	}
	if err := replaceManifest(NewLayout(filepath.Join(t.TempDir(), "nodir")), []byte("x")); err == nil {
		t.Fatal("replaceManifest into a missing dir must fail")
	}
}

func TestUnlockWithCorruptManifestParams(t *testing.T) {
	reg, l := retentionFixture(t, "")
	t.Cleanup(func() { forgetKeys(l) })
	e, _ := fastEnc(t, "correct horse")
	e.Salt = "!!"
	_, _ = reg.SetEncryption("work", e)
	if err := reg.Unlock("work", []byte("correct horse")); !errors.Is(err, crypt.ErrBadParams) {
		t.Fatalf("got %v", err)
	}
}

func TestConvertErrorMessage(t *testing.T) {
	e := &ConvertError{Path: "vault/a.md", Err: errors.New("boom")}
	if e.Error() != "convert vault/a.md: boom" {
		t.Fatal(e.Error())
	}
}

func TestEstimateWithoutResourcesDir(t *testing.T) {
	f := convFixture(t)
	_ = os.RemoveAll(f.nb.Layout.Resources())
	_ = os.RemoveAll(f.nb.Layout.Trash())
	est, err := EstimateConversion(f.nb.Layout)
	if err != nil || est.ResourceFiles != 0 || est.NoteFiles != 2 {
		t.Fatalf("%+v %v", est, err)
	}
	// Encrypted trash notes are measured as plaintext.
	_ = os.MkdirAll(f.nb.Layout.Trash(), 0o755)
	k, kerr := crypt.Keys.Lookup(f.nb.Layout.Vault()).Require()
	if kerr != nil {
		t.Fatal(kerr)
	}
	ct, _ := crypt.Seal(k, []byte("12345"))
	_ = os.WriteFile(filepath.Join(f.nb.Layout.Trash(), "t.md"), ct, 0o644)
	est, _ = EstimateConversion(f.nb.Layout)
	if est.NoteFiles != 3 || est.NotesBytes != int64(len("alpha TOP-SECRET")+len("beta TOP-SECRET")+5) {
		t.Fatalf("%+v", est)
	}
}
