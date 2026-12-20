package httpapi

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/backup"
	"noteroot/internal/config"
)

const httpSigningKey = "a-dedicated-backup-signing-key-0123456789"

func verifySigner(t *testing.T, key string) *backup.Signer {
	t.Helper()
	s, err := backup.NewSigner([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func latestManifest(t *testing.T, dir string) backup.Manifest {
	t.Helper()
	p, err := backup.LatestManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := backup.LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestSigningKeyFloorsAgree(t *testing.T) {
	if config.MinBackupSigningKeyBytes != backup.MinSigningKeyBytes {
		t.Fatalf("config floor %d != backup floor %d", config.MinBackupSigningKeyBytes, backup.MinSigningKeyBytes)
	}
}

func TestCreateBackup_withAKeySavesASignedManifestTheKeyVerifies(t *testing.T) {
	srv, logs := drillServer(t)
	srv.cfg.BackupSigningKey = httpSigningKey
	nb, _ := srv.reg.Get("work")
	m := backupOnce(t, srv)
	if m.HMAC == "" || m.KeyID == "" {
		t.Fatalf("the response manifest is unsigned: %+v", m)
	}
	saved := latestManifest(t, nb.Layout.Backups())
	if got := verifySigner(t, httpSigningKey).Verify(saved); got != backup.AuthSigned {
		t.Fatalf("saved manifest verifies as %q", got)
	}
	if strings.Contains(logs.String(), httpSigningKey) || strings.Contains(logs.String(), m.HMAC) {
		t.Fatalf("the log carries key material:\n%s", logs)
	}
	if strings.Contains(logs.String(), "not signed") {
		t.Errorf("warned about a missing key although one is set:\n%s", logs)
	}
}

func TestCreateBackup_withoutAKeyStillWorksUnsignedAndWarns(t *testing.T) {
	srv, logs := drillServer(t)
	nb, _ := srv.reg.Get("work")
	m := backupOnce(t, srv)
	if m.HMAC != "" || m.KeyID != "" {
		t.Fatalf("an unsigned backup claims a signature: %+v", m)
	}
	if got := verifySigner(t, httpSigningKey).Verify(latestManifest(t, nb.Layout.Backups())); got != backup.AuthUnauthenticated {
		t.Fatalf("saved manifest = %q, want unauthenticated", got)
	}
	if n := strings.Count(logs.String(), "backup manifest not signed"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, logs)
	}
	if !strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("the warning is not at WARN:\n%s", logs)
	}
}

func TestBackupSweep_warnsOnceForTheRunWithoutAKeyAndSignsWithOne(t *testing.T) {
	srv, logs := drillServer(t)
	srv.runBackupSweep()
	if n := strings.Count(logs.String(), "backup manifest not signed"); n != 1 {
		t.Fatalf("%d warnings, want 1:\n%s", n, logs)
	}
	srv.cfg.BackupSigningKey = httpSigningKey
	nb, _ := srv.reg.Get("work")
	// Start the second run from an empty directory: two backups in one
	// second get a suffixed stamp that sorts before the first.
	if err := os.RemoveAll(nb.Layout.Backups()); err != nil {
		t.Fatal(err)
	}
	srv.runBackupSweep()
	if got := verifySigner(t, httpSigningKey).Verify(latestManifest(t, nb.Layout.Backups())); got != backup.AuthSigned {
		t.Fatalf("the sweep manifest verifies as %q", got)
	}
	if n := strings.Count(logs.String(), "backup manifest not signed"); n != 1 {
		t.Fatalf("a second warning with a key set:\n%s", logs)
	}
}

func TestBackupSweep_ignoresAKeyTooShortToSignWithAndSaysSo(t *testing.T) {
	srv, logs := drillServer(t)
	srv.cfg.BackupSigningKey = "short"
	srv.runBackupSweep()
	nb, _ := srv.reg.Get("work")
	if m := latestManifest(t, nb.Layout.Backups()); m.HMAC != "" {
		t.Fatalf("signed with a short key: %+v", m)
	}
	if !strings.Contains(logs.String(), "backup signing key unusable") || strings.Contains(logs.String(), "short\"") {
		t.Fatalf("log:\n%s", logs)
	}
}

func TestDrillSweep_reportsTheSignatureStateAndFailsOnAMismatch(t *testing.T) {
	srv, logs := drillServer(t)
	srv.cfg.BackupSigningKey = httpSigningKey
	srv.runBackupSweep()
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "pass" || r.Auth != backup.AuthSigned {
		t.Fatalf("signed: %+v", r)
	}

	// The key is removed: the backup stays valid, and is reported unverified.
	srv.cfg.BackupSigningKey = ""
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "pass" || r.Auth != backup.AuthUnverified {
		t.Fatalf("no key: %+v", r)
	}

	// A different key: a mismatch, nothing more revealed.
	srv.cfg.BackupSigningKey = "another-dedicated-signing-key-9876543210"
	srv.runDrillSweep(context.Background())
	r := lastDrill(t, srv)
	if r.Status != "fail" || r.Reason != backup.ReasonSignatureMismatch || r.Auth != backup.AuthMismatch {
		t.Fatalf("wrong key: %+v", r)
	}
	if strings.Contains(logs.String(), httpSigningKey) || strings.Contains(logs.String(), "another-dedicated") {
		t.Fatalf("the log carries a key:\n%s", logs)
	}
}

func TestDrillSweep_aTamperedSavedManifestFails(t *testing.T) {
	srv, _ := drillServer(t)
	srv.cfg.BackupSigningKey = httpSigningKey
	srv.runBackupSweep()
	nb, _ := srv.reg.Get("work")
	p, _ := backup.LatestManifest(nb.Layout.Backups())
	m, _ := backup.LoadManifest(p)
	m.StateSHA = strings.Repeat("f", 64) // HMAC and key id left as they were
	if _, err := backup.SaveManifest(nb.Layout.Backups(), m); err != nil {
		t.Fatal(err)
	}
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "fail" || r.Reason != backup.ReasonSignatureMismatch {
		t.Fatalf("%+v", r)
	}
}

func TestDrillSweep_anUnsignedBackupFailsOnceAKeyIsConfigured(t *testing.T) {
	srv, _ := drillServer(t)
	srv.runBackupSweep()
	srv.cfg.BackupSigningKey = httpSigningKey
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "fail" || r.Reason != backup.ReasonSignatureMissing || r.Auth != backup.AuthUnauthenticated {
		t.Fatalf("%+v", r)
	}
	srv.runBackupSweep() // the next backup is signed and the drill passes again
	srv.runDrillSweep(context.Background())
	if r := lastDrill(t, srv); r.Status != "pass" || r.Auth != backup.AuthSigned {
		t.Fatalf("%+v", r)
	}
}

func TestEncryptedBackup_isSignedOverTheSealedManifest(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha TOP-SECRET"})
	srv.cfg.BackupSigningKey = httpSigningKey
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	backupOnce(t, srv)
	nb, _ := srv.reg.Get("work")
	key, err := encryptionKeyFor(nb)
	if err != nil || key == nil {
		t.Fatalf("key: %v", err)
	}
	defer key.Zero()
	m := latestManifest(t, nb.Layout.Backups())
	r, err := backup.Drill(context.Background(), backup.DrillOptions{
		Dir: nb.Layout.Backups(), Manifest: m, Key: key, Signer: verifySigner(t, httpSigningKey),
	})
	if err != nil || !r.OK() || r.Auth != backup.AuthSigned {
		t.Fatalf("auth=%q err=%v checks=%+v", r.Auth, err, r.Checks)
	}
}

func TestEnableEncryption_signsTheRewrittenBackupManifestsAgain(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	srv.cfg.BackupSigningKey = httpSigningKey
	vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	_ = os.MkdirAll(nb.Layout.Backups(), 0o755)
	before := backupOnce(t, srv) // a signed, plaintext backup
	enableEnc(t, srv)            // conversion encrypts the backup files and rehashes the manifest
	saved := latestManifest(t, nb.Layout.Backups())
	if saved.BundleSHA == before.BundleSHA {
		t.Fatal("precondition: the conversion should have changed the bundle hash")
	}
	if got := verifySigner(t, httpSigningKey).Verify(saved); got != backup.AuthSigned {
		t.Fatalf("after conversion the manifest verifies as %q", got)
	}
	if _, err := os.Stat(filepath.Join(nb.Layout.Backups(), saved.BundlePath)); err != nil {
		t.Fatal(err)
	}
}

func TestEnableEncryption_withoutTheKeyDropsTheStaleSignature(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	srv.cfg.BackupSigningKey = httpSigningKey
	vaultWithHistory(t, srv)
	nb, _ := srv.reg.Get("work")
	_ = os.MkdirAll(nb.Layout.Backups(), 0o755)
	backupOnce(t, srv)
	srv.cfg.BackupSigningKey = "" // the operator removed the key before converting
	enableEnc(t, srv)
	saved := latestManifest(t, nb.Layout.Backups())
	if saved.HMAC != "" || saved.KeyID != "" {
		t.Fatalf("a signature that cannot hold was kept: %+v", saved)
	}
}
