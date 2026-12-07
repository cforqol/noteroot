package notebooks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/vault"
)

type fixture struct {
	reg *Registry
	nb  *Notebook
	sha string
}

func convFixture(t *testing.T) fixture {
	t.Helper()
	reg, l := retentionFixture(t, "")
	for _, d := range l.Dirs() {
		_ = os.MkdirAll(d, 0o755)
	}
	t.Cleanup(func() { forgetKeys(l) })
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(l.Vault(), "a.md"), []byte("alpha TOP-SECRET"), 0o644))
	must(os.MkdirAll(filepath.Join(l.Vault(), "sub"), 0o755))
	must(os.WriteFile(filepath.Join(l.Vault(), "sub", "b.md"), []byte("beta TOP-SECRET"), 0o644))
	must(os.MkdirAll(filepath.Join(l.Vault(), ".git"), 0o755))
	must(os.WriteFile(filepath.Join(l.Vault(), ".git", "HEAD"), []byte("ref"), 0o644))
	must(os.WriteFile(filepath.Join(l.Trash(), "old.md"), []byte("trashed TOP-SECRET"), 0o644))
	must(os.WriteFile(filepath.Join(l.Trash(), "old.md.json"),
		[]byte(`{"name":"old.md","origPath":"old.md","actor":"a","sha":"s1","size":18,"deletedAt":"2026-01-01T00:00:00Z"}`), 0o644))
	blob := []byte("blob TOP-SECRET")
	sum := sha256.Sum256(blob)
	sha := hex.EncodeToString(sum[:])
	must(os.MkdirAll(filepath.Join(l.Resources(), sha[:2]), 0o755))
	must(os.WriteFile(filepath.Join(l.Resources(), sha[:2], sha), blob, 0o644))

	e, _ := fastEnc(t, "correct horse")
	_, err := reg.SetEncryption("work", e)
	must(err)
	must(reg.Unlock("work", []byte("correct horse")))
	nb, _ := reg.Get("work")
	return fixture{reg, nb, sha}
}

// allCiphertext checks the notebook's files on disk: encrypted (want) means
// the vault shows only opaque ids, the trash entry is an id too, and
// nothing holds the marker; plain means names and plaintext are back.
func allCiphertext(t *testing.T, f fixture, want bool) {
	t.Helper()
	l := f.nb.Layout
	v := vault.Open(l.Vault())
	// Whatever the form on disk, the vault reads the same plaintext.
	for rel, body := range map[string]string{"a.md": "alpha TOP-SECRET", "sub/b.md": "beta TOP-SECRET"} {
		got, err := v.Read(rel)
		if err != nil || string(got) != body {
			t.Fatalf("Read(%s) = %q %v", rel, got, err)
		}
	}
	if want {
		for _, name := range []string{"a.md", "sub", "sub/b.md"} {
			if _, err := os.Stat(filepath.Join(l.Vault(), filepath.FromSlash(name))); err == nil {
				t.Fatalf("%s is still on disk by name", name)
			}
		}
		if _, err := os.Stat(filepath.Join(l.Trash(), "old.md")); err == nil {
			t.Fatal("the trash entry is still named")
		}
		if !vault.IsOpaque(l.Vault()) {
			t.Fatal("the opaque layout is off")
		}
	} else {
		for rel, body := range map[string]string{"a.md": "alpha TOP-SECRET", "sub/b.md": "beta TOP-SECRET"} {
			b, err := os.ReadFile(filepath.Join(l.Vault(), filepath.FromSlash(rel)))
			if err != nil || string(b) != body {
				t.Fatalf("plain %s = %q %v", rel, b, err)
			}
		}
		if b, err := os.ReadFile(filepath.Join(l.Trash(), "old.md")); err != nil || string(b) != "trashed TOP-SECRET" {
			t.Fatalf("plain trash = %q %v", b, err)
		}
		if vault.IsOpaque(l.Vault()) {
			t.Fatal("the manifest survived a decrypt")
		}
	}
	// No file anywhere on disk (outside .git) mixes plaintext with a sealed
	// form, and every sealed file is free of the marker.
	_ = filepath.WalkDir(l.Vault(), func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			if d != nil && d.IsDir() && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		b, _ := os.ReadFile(p)
		if want && (!crypt.IsEncrypted(b) || bytes.Contains(b, []byte("TOP-SECRET"))) {
			t.Fatalf("%s is not ciphertext", p)
		}
		return nil
	})
	blob, err := os.ReadFile(filepath.Join(l.Resources(), f.sha[:2], f.sha))
	if err != nil || crypt.IsEncrypted(blob) != want || bytes.Contains(blob, []byte("TOP-SECRET")) == want {
		t.Fatalf("resource blob: encrypted=%v want %v (%v)", crypt.IsEncrypted(blob), want, err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.Vault(), ".git", "HEAD")); string(b) != "ref" {
		t.Fatal(".git must never be touched")
	}
}

func TestConvertNotebookRoundTrip(t *testing.T) {
	f := convFixture(t)
	var last Progress
	res, err := ConvertNotebook(context.Background(), f.nb.Layout, true, func(p Progress) { last = p })
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed != 4 || res.Total != 5 || last.Done != 5 || last.Total != 5 {
		t.Fatalf("result %+v last %+v", res, last)
	}
	allCiphertext(t, f, true)

	// Re-running is a no-op.
	res, err = ConvertNotebook(context.Background(), f.nb.Layout, true, nil)
	if err != nil || res.Changed != 0 || res.Total != 3 {
		t.Fatalf("rerun %+v %v", res, err)
	}
	if _, err := ConvertNotebook(context.Background(), f.nb.Layout, false, nil); err != nil {
		t.Fatal(err)
	}
	allCiphertext(t, f, false)
}

func TestConvertNotebookResumesAfterCancel(t *testing.T) {
	f := convFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	n := 0
	res, err := ConvertNotebook(ctx, f.nb.Layout, true, func(Progress) {
		n++
		if n == 2 {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("want canceled, got %v", err)
	}
	if res.Changed < 2 || res.Changed >= 4 {
		t.Fatalf("partial result %+v", res)
	}
	// Mixed state is fully readable; resume finishes it.
	res, err = ConvertNotebook(context.Background(), f.nb.Layout, true, nil)
	if err != nil || res.Total < 4 {
		t.Fatalf("resume %+v %v", res, err)
	}
	allCiphertext(t, f, true)
}

func TestConvertNotebookCorruptFileReportsPath(t *testing.T) {
	f := convFixture(t)
	_, _ = ConvertNotebook(context.Background(), f.nb.Layout, true, nil)
	st := crypt.Keys.Lookup(f.nb.Layout.Vault())
	idx, err := vault.OpenNames(f.nb.Layout.Vault(), *st.Key)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := idx.Lookup("a.md")
	p := filepath.Join(f.nb.Layout.Vault(), vault.FileFor(id))
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o644)
	_, err = ConvertNotebook(context.Background(), f.nb.Layout, false, nil)
	if !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
	var ce *ConvertError
	if !errors.As(err, &ce) || ce.Path != "vault/a.md" {
		t.Fatalf("error must name the file: %v", err)
	}
	if after, _ := os.ReadFile(p); !bytes.Equal(after, b) {
		t.Fatal("corrupt file was modified")
	}
}

func TestConvertNotebookLocked(t *testing.T) {
	f := convFixture(t)
	_ = f.reg.Lock("work")
	if _, err := ConvertNotebook(context.Background(), f.nb.Layout, true, nil); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("got %v", err)
	}
}

func TestEstimateConversion(t *testing.T) {
	f := convFixture(t)
	est, err := EstimateConversion(f.nb.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if est.NoteFiles != 3 || est.ResourceFiles != 1 {
		t.Fatalf("%+v", est)
	}
	if est.NotesBytes != int64(len("alpha TOP-SECRET")+len("beta TOP-SECRET")+len("trashed TOP-SECRET")) ||
		est.ResourcesBytes != int64(len("blob TOP-SECRET")) {
		t.Fatalf("%+v", est)
	}
	if est.EstimatedSeconds < 1 {
		t.Fatalf("eta %v", est.EstimatedSeconds)
	}
	// Encrypted sizes are reported as plaintext sizes.
	_, _ = ConvertNotebook(context.Background(), f.nb.Layout, true, nil)
	est2, _ := EstimateConversion(f.nb.Layout)
	if est2.NotesBytes != est.NotesBytes || est2.ResourcesBytes != est.ResourcesBytes {
		t.Fatalf("encrypted estimate %+v vs %+v", est2, est)
	}
}

func TestDecryptTo(t *testing.T) {
	f := convFixture(t)
	_, _ = ConvertNotebook(context.Background(), f.nb.Layout, true, nil)
	p, _ := f.nb.Manifest.Encryption.Params()
	k, err := p.Unlock([]byte("correct horse"))
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "out")
	n, err := DecryptTo(context.Background(), f.nb.Layout, k, out)
	if err != nil || n != 4 {
		t.Fatalf("n=%d err=%v", n, err)
	}
	for rel, want := range map[string]string{
		"vault/a.md":                           "alpha TOP-SECRET",
		"vault/sub/b.md":                       "beta TOP-SECRET",
		"resources/" + f.sha[:2] + "/" + f.sha: "blob TOP-SECRET",
	} {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", rel, got, err)
		}
	}
	// The trash note had no record of its name, so it comes back by id.
	if ents, _ := os.ReadDir(filepath.Join(out, "trash")); len(ents) != 1 {
		t.Fatalf("trash output = %v", ents)
	} else if b, _ := os.ReadFile(filepath.Join(out, "trash", ents[0].Name())); string(b) != "trashed TOP-SECRET" {
		t.Fatalf("trash content = %q", b)
	}
	// Source untouched: still ciphertext.
	idx, _ := vault.OpenNames(f.nb.Layout.Vault(), k)
	id, _ := idx.Lookup("a.md")
	if b, _ := os.ReadFile(filepath.Join(f.nb.Layout.Vault(), vault.FileFor(id))); !crypt.IsEncrypted(b) {
		t.Fatal("source was modified")
	}
	// Wrong key aborts and reports the file.
	var bad crypt.Key
	if _, err := DecryptTo(context.Background(), f.nb.Layout, bad, filepath.Join(t.TempDir(), "o2")); !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
	// Refuses a non-empty output directory.
	if _, err := DecryptTo(context.Background(), f.nb.Layout, k, f.nb.Layout.Vault()); err == nil {
		t.Fatal("non-empty out dir must be refused")
	}
	// Output inside the notebook is refused.
	if _, err := DecryptTo(context.Background(), f.nb.Layout, k, filepath.Join(f.nb.Layout.Root(), "out")); err == nil {
		t.Fatal("out dir inside notebook must be refused")
	}
}
