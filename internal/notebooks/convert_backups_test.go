package notebooks

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/backup"
	"noteroot/internal/crypt"
)

func TestConversionCoversBackupsAndDecryptToIncludesThem(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	_ = os.MkdirAll(l.Backups(), 0o755)
	_ = os.WriteFile(filepath.Join(l.Backups(), "20260101T000000Z-vault.bundle"), []byte("# v2 git bundle TOP-SECRET"), 0o600)
	_ = os.WriteFile(filepath.Join(l.Backups(), ".partial"), []byte("skip me"), 0o600)
	_ = os.Mkdir(filepath.Join(l.Backups(), "subdir"), 0o755)

	res, err := ConvertNotebook(context.Background(), l, true, nil)
	if err != nil || res.Total != 6 || res.Changed != 5 {
		t.Fatalf("%+v %v", res, err)
	}
	raw, _ := os.ReadFile(filepath.Join(l.Backups(), "20260101T000000Z-vault.bundle"))
	if !crypt.IsEncrypted(raw) {
		t.Fatal("backup not encrypted")
	}
	if b, _ := os.ReadFile(filepath.Join(l.Backups(), ".partial")); string(b) != "skip me" {
		t.Fatal("hidden file must be left alone")
	}

	// A history archive (already ciphertext) sits next to them.
	_ = os.MkdirAll(l.History(), 0o755)
	p, _ := f.nb.Manifest.Encryption.Params()
	k, _ := p.Unlock([]byte("correct horse"))
	ct, _ := crypt.Seal(k, []byte("# v2 git bundle OLD-HISTORY"))
	_ = os.WriteFile(l.HistoryArchive(), ct, 0o600)

	out := filepath.Join(t.TempDir(), "o")
	if _, err := DecryptTo(context.Background(), l, k, out); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]string{
		"backups/20260101T000000Z-vault.bundle": "# v2 git bundle TOP-SECRET",
		"history/pre-encryption.bundle":         "# v2 git bundle OLD-HISTORY",
	} {
		got, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(rel)))
		if err != nil || string(got) != want {
			t.Errorf("%s = %q, %v", rel, got, err)
		}
	}

	// Decrypting the notebook converts backups back to plain files.
	if _, err := ConvertNotebook(context.Background(), l, false, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(l.Backups(), "20260101T000000Z-vault.bundle")); string(b) != "# v2 git bundle TOP-SECRET" {
		t.Fatalf("backup not restored: %q", b)
	}
}

func TestConversionBackupUnitNeedsAKey(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	_ = os.MkdirAll(l.Backups(), 0o755)
	_ = os.WriteFile(filepath.Join(l.Backups(), "b.bundle"), []byte("x"), 0o600)
	units, err := conversionUnits(context.Background(), l, true, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.reg.Lock("work"); err != nil {
		t.Fatal(err)
	}
	for _, u := range units {
		if u.display == "backups/b.bundle" {
			if _, err := u.run(true); err == nil {
				t.Fatal("converting a backup without a key must fail")
			}
			return
		}
	}
	t.Fatal("backup unit missing")
}

func TestConversionKeepsBackupManifestsReadableAndCurrent(t *testing.T) {
	f := convFixture(t)
	l := f.nb.Layout
	_ = os.MkdirAll(l.Backups(), 0o755)
	bundle := "20260101T000000Z-vault.bundle"
	plain := []byte("# v2 git bundle TOP-SECRET")
	_ = os.WriteFile(filepath.Join(l.Backups(), bundle), plain, 0o600)
	sum := func() string {
		raw, _ := os.ReadFile(filepath.Join(l.Backups(), bundle))
		h := sha256.Sum256(raw)
		return hex.EncodeToString(h[:])
	}
	m := backup.Manifest{BundlePath: bundle, BundleSHA: sum()}
	mp, err := backup.SaveManifest(l.Backups(), m)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := ConvertNotebook(context.Background(), l, true, nil); err != nil {
		t.Fatal(err)
	}
	got, err := backup.LoadManifest(mp)
	if err != nil {
		t.Fatalf("the manifest must stay readable: %v", err)
	}
	if got.BundleSHA != sum() {
		t.Fatal("manifest hash does not follow the encrypted bundle")
	}

	if _, err := ConvertNotebook(context.Background(), l, false, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = backup.LoadManifest(mp)
	if got.BundleSHA != sum() {
		t.Fatal("manifest hash does not follow the decrypted bundle")
	}
}
