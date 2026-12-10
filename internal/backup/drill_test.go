package backup

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/vault"
)

func testKey(b byte) crypt.Key {
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{b}, 32))
	return k
}

// drillFixture takes a real backup of a vault with one note and a state db.
func drillFixture(t *testing.T) (Manifest, string) {
	t.Helper()
	vaultDir := t.TempDir()
	initGitRepo(t, vaultDir)
	stateDB := filepath.Join(t.TempDir(), "state.db")
	openSQLite(t, stateDB)
	outDir := t.TempDir()
	m, err := Create(context.Background(), vaultDir, stateDB, outDir)
	if err != nil || len(m.Errors) != 0 {
		t.Fatalf("create: %v %v", err, m.Errors)
	}
	return m, outDir
}

// snapshotDir hashes every file under dir, to prove the drill left the
// backup alone.
func snapshotDir(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		fi, _ := os.Stat(p)
		fmt.Fprintf(&b, "%s %s %d\n", p, hex.EncodeToString(sum[:]), fi.ModTime().UnixNano())
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func failedWith(r Report, check string) string {
	for _, c := range r.Checks {
		if c.Name == check && !c.Pass {
			return c.Reason
		}
	}
	return ""
}

func rehash(t *testing.T, m *Manifest, dir string) {
	t.Helper()
	var err error
	if m.BundleSHA, err = sha256File(filepath.Join(dir, m.BundlePath)); err != nil {
		t.Fatal(err)
	}
	if m.StateSHA, err = sha256File(filepath.Join(dir, m.StatePath)); err != nil {
		t.Fatal(err)
	}
}

func TestDrill_validBackupPassesEveryCheck(t *testing.T) {
	m, dir := drillFixture(t)
	before := snapshotDir(t, dir)
	r, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() {
		t.Fatalf("report: %+v", r.Checks)
	}
	want := []string{"bundle-file", "bundle-hash", "bundle-verify", "clone", "fsck", "state-file", "state-hash", "state-integrity"}
	var got []string
	for _, c := range r.Checks {
		got = append(got, c.Name)
		if !c.Pass || c.Reason != "" {
			t.Errorf("check %s: %+v", c.Name, c)
		}
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("checks = %v, want %v", got, want)
	}
	if r.Files != 1 {
		t.Errorf("files = %d, want 1", r.Files)
	}
	if after := snapshotDir(t, dir); after != before {
		t.Fatal("the drill modified the source backup")
	}
}

func TestDrill_removesItsTemporaryDirectoryAlsoOnFailure(t *testing.T) {
	m, dir := drillFixture(t)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	if _, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m}); err != nil {
		t.Fatal(err)
	}
	m.BundleSHA = strings.Repeat("0", 64)
	if r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m}); r.OK() {
		t.Fatal("want a failure")
	}
	if left, _ := os.ReadDir(tmp); len(left) != 0 {
		t.Fatalf("%d entries left in the temp directory", len(left))
	}
}

func TestDrill_distinctReasonsForEachDamage(t *testing.T) {
	cases := []struct {
		name   string
		damage func(t *testing.T, m *Manifest, dir string)
		check  string
		reason string
	}{
		{"manifest hash mismatch", func(t *testing.T, m *Manifest, dir string) { m.BundleSHA = strings.Repeat("a", 64) }, "bundle-hash", ReasonHashMismatch},
		{"file changed after the manifest", func(t *testing.T, m *Manifest, dir string) {
			appendByte(t, filepath.Join(dir, m.StatePath))
		}, "state-hash", ReasonHashMismatch},
		{"missing bundle", func(t *testing.T, m *Manifest, dir string) { must(t, os.Remove(filepath.Join(dir, m.BundlePath))) }, "bundle-file", ReasonFileMissing},
		{"missing state snapshot", func(t *testing.T, m *Manifest, dir string) { must(t, os.Remove(filepath.Join(dir, m.StatePath))) }, "state-file", ReasonFileMissing},
		{"manifest without a hash", func(t *testing.T, m *Manifest, dir string) { m.StateSHA = "" }, "state-hash", ReasonManifestIncomplete},
		{"corrupted bundle with a matching hash", func(t *testing.T, m *Manifest, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, m.BundlePath), []byte("# v2 git bundle\nnot a bundle\n"), 0o600))
			rehash(t, m, dir)
		}, "bundle-verify", ReasonBundleInvalid},
		{"corrupted state snapshot with a matching hash", func(t *testing.T, m *Manifest, dir string) {
			must(t, os.WriteFile(filepath.Join(dir, m.StatePath), bytes.Repeat([]byte("garbage!"), 600), 0o600))
			rehash(t, m, dir)
		}, "state-integrity", ReasonStateInvalid},
		{"path that leaves the backup directory", func(t *testing.T, m *Manifest, dir string) { m.BundlePath = "../x-vault.bundle" }, "bundle-file", ReasonManifestIncomplete},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m, dir := drillFixture(t)
			tc.damage(t, &m, dir)
			before := snapshotDir(t, dir)
			r, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
			if err != nil {
				t.Fatal(err)
			}
			if r.OK() {
				t.Fatalf("drill passed: %+v", r.Checks)
			}
			if got := failedWith(r, tc.check); got != tc.reason {
				t.Fatalf("check %s reason = %q, want %q (%+v)", tc.check, got, tc.reason, r.Checks)
			}
			if after := snapshotDir(t, dir); after != before {
				t.Fatal("the drill modified the source backup")
			}
		})
	}
}

func TestDrill_aFailedBundleDoesNotHideAStateFailure(t *testing.T) {
	m, dir := drillFixture(t)
	m.BundleSHA = strings.Repeat("a", 64)
	m.StateSHA = strings.Repeat("b", 64)
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
	if failedWith(r, "bundle-hash") == "" || failedWith(r, "state-hash") == "" {
		t.Fatalf("both failures must be reported: %+v", r.Checks)
	}
}

func appendByte(t *testing.T, p string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.Write([]byte{0})
	_ = f.Close()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestDrill_sealedBackupNeedsTheKeyAndDecryptsWithIt(t *testing.T) {
	m, dir, k := sealedFixture(t)
	if err := Seal(&m, dir, k); err != nil {
		t.Fatal(err)
	}
	before := snapshotDir(t, dir)

	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
	if r.OK() || failedWith(r, "bundle-decrypt") != ReasonNeedsKey || failedWith(r, "state-decrypt") != ReasonNeedsKey {
		t.Fatalf("without a key: %+v", r.Checks)
	}

	r, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Key: &k})
	if err != nil || !r.OK() {
		t.Fatalf("with the key: %v %+v", err, r.Checks)
	}
	if r.Files != 1 {
		t.Errorf("files = %d", r.Files)
	}

	wrong := testKey(9)
	r, _ = Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Key: &wrong})
	if r.OK() || failedWith(r, "bundle-decrypt") != ReasonDecryptFailed {
		t.Fatalf("wrong key: %+v", r.Checks)
	}
	if after := snapshotDir(t, dir); after != before {
		t.Fatal("the drill modified the sealed backup")
	}
}

func TestDrill_aKeyGivenForAPlainBackupIsHarmless(t *testing.T) {
	m, dir := drillFixture(t)
	k := testKey(4)
	r, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Key: &k})
	if err != nil || !r.OK() {
		t.Fatalf("%v %+v", err, r.Checks)
	}
}

// An opaque (encrypted) vault keeps its note names in a sealed manifest;
// the drill must recover them with the key.
func TestDrill_recoversNamesOfAnOpaqueVault(t *testing.T) {
	root := t.TempDir()
	k := testKey(5)
	crypt.Keys.Unlock(root, k)
	t.Cleanup(func() { crypt.Keys.Disable(root) })
	if err := vault.InitOpaque(root); err != nil {
		t.Fatal(err)
	}
	v := vault.Open(root)
	if _, err := v.Write("Secret/Plan-SECRETNAME.md", []byte("hello"), vault.WriteOpts{}); err != nil {
		t.Fatal(err)
	}
	initGitRepo(t, root)
	stateDB := filepath.Join(t.TempDir(), "state.db")
	openSQLite(t, stateDB)
	outDir := t.TempDir()
	m, err := Create(context.Background(), root, stateDB, outDir)
	if err != nil || len(m.Errors) != 0 {
		t.Fatalf("create: %v %v", err, m.Errors)
	}
	if err := Seal(&m, outDir, k); err != nil {
		t.Fatal(err)
	}
	r, err := Drill(context.Background(), DrillOptions{Dir: outDir, Manifest: m, Key: &k})
	if err != nil || !r.OK() {
		t.Fatalf("%v %+v", err, r.Checks)
	}
	if r.Names != 1 {
		t.Errorf("names = %d, want 1", r.Names)
	}
	if strings.Contains(fmt.Sprintf("%+v", r), "SECRETNAME") {
		t.Fatal("the report leaks a note name")
	}
}

func TestDrill_reportAndLogsCarryNoNamesPathsOrKeys(t *testing.T) {
	m, dir := drillFixture(t)
	var buf bytes.Buffer
	log := newTestLogger(&buf)
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Log: log})
	all := fmt.Sprintf("%+v", r) + buf.String()
	for _, secret := range []string{"note.md", dir, m.BundlePath, m.StatePath} {
		if strings.Contains(all, secret) {
			t.Errorf("output contains %q:\n%s", secret, all)
		}
	}
	if !strings.Contains(buf.String(), "restore drill") {
		t.Errorf("no drill log events:\n%s", buf.String())
	}
}

func TestDrill_cancelledContextIsAnError(t *testing.T) {
	m, dir := drillFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Drill(ctx, DrillOptions{Dir: dir, Manifest: m}); err == nil {
		t.Fatal("want an error")
	}
}

func newTestLogger(buf *bytes.Buffer) *slog.Logger {
	return slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func TestDrill_noTemporaryDirectoryIsAnError(t *testing.T) {
	m, dir := drillFixture(t)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	if _, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m}); err == nil {
		t.Fatal("want an error")
	}
}
