package backup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveManifest_writesNextToTheBackupAndRoundTrips(t *testing.T) {
	m, dir := drillFixture(t)
	p, err := SaveManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(p) != dir || !strings.HasSuffix(p, "-manifest.json") {
		t.Fatalf("path = %s", p)
	}
	if strings.TrimSuffix(filepath.Base(p), "-manifest.json") != strings.TrimSuffix(m.BundlePath, "-vault.bundle") {
		t.Errorf("manifest %s does not share the backup's stamp %s", filepath.Base(p), m.BundlePath)
	}
	if fi, _ := os.Stat(p); fi.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600", fi.Mode().Perm())
	}
	got, err := LoadManifest(p)
	if err != nil || got.BundleSHA != m.BundleSHA || got.StatePath != m.StatePath || !got.CreatedAt.Equal(m.CreatedAt) {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestSaveManifest_afterSealDescribesTheSealedFiles(t *testing.T) {
	m, dir, k := sealedFixture(t)
	if err := Seal(&m, dir, k); err != nil {
		t.Fatal(err)
	}
	p, _ := SaveManifest(dir, m)
	got, _ := LoadManifest(p)
	if sum, _ := sha256File(filepath.Join(dir, got.BundlePath)); sum != got.BundleSHA {
		t.Fatal("saved hash does not match the sealed bundle")
	}
}

func TestSaveManifest_withoutFilesIsAnError(t *testing.T) {
	if _, err := SaveManifest(t.TempDir(), Manifest{}); err == nil {
		t.Fatal("want an error: nothing names the backup")
	}
}

func TestLoadManifest_errors(t *testing.T) {
	if _, err := LoadManifest(filepath.Join(t.TempDir(), "nope.json")); err == nil {
		t.Fatal("missing file")
	}
	bad := filepath.Join(t.TempDir(), "m.json")
	_ = os.WriteFile(bad, []byte("{not json"), 0o600)
	if _, err := LoadManifest(bad); err == nil {
		t.Fatal("bad json")
	}
}

func TestLatestManifest_picksTheNewestStamp(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"20260101T000000Z-manifest.json", "20260301T000000Z-manifest.json", "20260201T000000Z-manifest.json", "20260401T000000Z-vault.bundle"} {
		_ = os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600)
	}
	p, err := LatestManifest(dir)
	if err != nil || filepath.Base(p) != "20260301T000000Z-manifest.json" {
		t.Fatalf("%s %v", p, err)
	}
	if _, err := LatestManifest(t.TempDir()); err == nil {
		t.Fatal("no manifests must be an error")
	}
	if _, err := LatestManifest(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("missing dir must be an error")
	}
}

func TestLatestManifest_aSuffixedStampOfTheSameSecondIsNewer(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"20260301T000000Z-manifest.json", "20260301T000000Z-2-manifest.json", "20260301T000000Z-10-manifest.json", "20260228T235959Z-5-manifest.json"} {
		_ = os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600)
	}
	p, err := LatestManifest(dir)
	if err != nil || filepath.Base(p) != "20260301T000000Z-10-manifest.json" {
		t.Fatalf("%s %v", p, err)
	}
}

func TestLatestManifest_namesOutsideTheStampPatternSortAsStrings(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"a-manifest.json", "b-manifest.json", "20260301T000000Z-manifest.json"} {
		_ = os.WriteFile(filepath.Join(dir, n), []byte("{}"), 0o600)
	}
	p, err := LatestManifest(dir)
	if err != nil || filepath.Base(p) != "b-manifest.json" {
		t.Fatalf("%s %v", p, err)
	}
	if !manifestBefore("a-manifest.json", "b-manifest.json") || manifestBefore("b-manifest.json", "a-manifest.json") {
		t.Fatal("string order expected")
	}
}

func TestRefreshManifestFor_updatesTheHashOfAChangedFile(t *testing.T) {
	m, dir := drillFixture(t)
	p, _ := SaveManifest(dir, m)
	other, _ := SaveManifest(t.TempDir(), Manifest{BundlePath: "x-vault.bundle", BundleSHA: "keep"})
	if err := os.WriteFile(filepath.Join(dir, m.BundlePath), []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshManifestFor(dir, m.BundlePath, nil); err != nil {
		t.Fatal(err)
	}
	got, _ := LoadManifest(p)
	want, _ := sha256File(filepath.Join(dir, m.BundlePath))
	if got.BundleSHA != want || got.StateSHA != m.StateSHA {
		t.Fatalf("bundle %s state %s, want %s and %s", got.BundleSHA, got.StateSHA, want, m.StateSHA)
	}
	if o, _ := LoadManifest(other); o.BundleSHA != "keep" {
		t.Fatal("a manifest of another directory changed")
	}
	// A state snapshot is matched by name too.
	_ = os.WriteFile(filepath.Join(dir, m.StatePath), []byte("changed too"), 0o600)
	if err := RefreshManifestFor(dir, m.StatePath, nil); err != nil {
		t.Fatal(err)
	}
	got, _ = LoadManifest(p)
	if want, _ := sha256File(filepath.Join(dir, m.StatePath)); got.StateSHA != want {
		t.Fatal("state hash not refreshed")
	}
}

func TestRefreshManifestFor_noManifestOrUnrelatedFileIsNotAnError(t *testing.T) {
	if err := RefreshManifestFor(t.TempDir(), "20260101T000000Z-vault.bundle", nil); err != nil {
		t.Fatal(err)
	}
	m, dir := drillFixture(t)
	p, _ := SaveManifest(dir, m)
	before, _ := os.ReadFile(p)
	if err := RefreshManifestFor(dir, "unrelated.txt", nil); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(p); string(after) != string(before) {
		t.Fatal("manifest rewritten for an unrelated file")
	}
	if err := RefreshManifestFor(filepath.Join(dir, "missing"), "x", nil); err != nil {
		t.Fatalf("a missing directory has nothing to refresh: %v", err)
	}
}

func TestRefreshManifestFor_skipsAManifestItCannotRead(t *testing.T) {
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "20260101T000000Z-manifest.json"), []byte("{broken"), 0o600)
	if err := RefreshManifestFor(dir, "20260101T000000Z-vault.bundle", nil); err != nil {
		t.Fatal(err)
	}
}

func TestIsManifestFile(t *testing.T) {
	if !IsManifestFile("20260101T000000Z-manifest.json") || IsManifestFile("20260101T000000Z-vault.bundle") {
		t.Fatal("wrong")
	}
}

func TestSaveManifest_unwritableDirectoryIsAnError(t *testing.T) {
	m := Manifest{BundlePath: "20260101T000000Z-vault.bundle"}
	if _, err := SaveManifest(filepath.Join(t.TempDir(), "missing"), m); err == nil {
		t.Fatal("want an error")
	}
}

func TestSaveManifest_namesAStateOnlyBackupByItsStamp(t *testing.T) {
	p, err := SaveManifest(t.TempDir(), Manifest{StatePath: "20260101T000000Z-state.db"})
	if err != nil || filepath.Base(p) != "20260101T000000Z-manifest.json" {
		t.Fatalf("%s %v", p, err)
	}
}

func TestRefreshManifestFor_errors(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain")
	_ = os.WriteFile(file, []byte("x"), 0o600)
	if err := RefreshManifestFor(file, "x", nil); err == nil {
		t.Fatal("a directory that is a file must be an error")
	}
	// A manifest lists a file that is gone: the hash cannot be refreshed.
	m, dir := drillFixture(t)
	_, _ = SaveManifest(dir, m)
	_ = os.Remove(filepath.Join(dir, m.BundlePath))
	if err := RefreshManifestFor(dir, m.BundlePath, nil); err == nil {
		t.Fatal("a missing backup file must be an error")
	}
}
