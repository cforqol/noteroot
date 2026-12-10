package backup

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

func sealedFixture(t *testing.T) (Manifest, string, crypt.Key) {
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
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{3}, 32))
	return m, outDir, k
}

func TestSealEncryptsBackupFilesAndRefreshesHashes(t *testing.T) {
	m, dir, k := sealedFixture(t)
	oldBundleSHA := m.BundleSHA
	plain, _ := os.ReadFile(filepath.Join(dir, m.BundlePath))
	if !bytes.Contains(plain, []byte("git bundle")) {
		t.Fatal("precondition: bundle is plaintext")
	}

	if err := Seal(&m, dir, k); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{m.BundlePath, m.StatePath} {
		raw, _ := os.ReadFile(filepath.Join(dir, name))
		if !crypt.IsEncrypted(raw) || bytes.Contains(raw, []byte("git bundle")) || bytes.Contains(raw, []byte("SQLite format")) {
			t.Fatalf("%s is not ciphertext", name)
		}
	}
	// The manifest hashes now describe the files that will be uploaded.
	if got, _ := sha256File(filepath.Join(dir, m.BundlePath)); got != m.BundleSHA || got == oldBundleSHA {
		t.Fatalf("bundle sha not refreshed: %s vs %s", got, m.BundleSHA)
	}
	if got, _ := sha256File(filepath.Join(dir, m.StatePath)); got != m.StateSHA {
		t.Fatal("state sha not refreshed")
	}

	// Sealing again changes nothing.
	again := m
	if err := Seal(&again, dir, k); err != nil || again.BundleSHA != m.BundleSHA || again.StateSHA != m.StateSHA {
		t.Fatalf("second seal: %v %+v", err, again)
	}
}

func TestSealToleratesPartialBackups(t *testing.T) {
	m, dir, k := sealedFixture(t)
	m.StatePath, m.StateSHA = "", ""
	if err := Seal(&m, dir, k); err != nil {
		t.Fatalf("missing state snapshot must be fine: %v", err)
	}
	empty := Manifest{}
	if err := Seal(&empty, dir, k); err != nil {
		t.Fatalf("empty manifest: %v", err)
	}
	missing := Manifest{BundlePath: "nope-vault.bundle"}
	if err := Seal(&missing, dir, k); err == nil {
		t.Fatal("a listed but missing file must be an error")
	}
}
