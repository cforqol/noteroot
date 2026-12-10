package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"noteroot/internal/backup"
)

const cliSigningKey = "a-dedicated-backup-signing-key-0123456789"

// signedBackup takes a backup and signs its saved manifest with key.
func signedBackup(t *testing.T, nbDir, key string) string {
	t.Helper()
	mp := takeBackup(t, nbDir, nil)
	m, err := backup.LoadManifest(mp)
	if err != nil {
		t.Fatal(err)
	}
	s, err := backup.NewSigner([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	s.Sign(&m)
	if _, err := backup.SaveManifest(filepath.Dir(mp), m); err != nil {
		t.Fatal(err)
	}
	return mp
}

func TestBackupDrillCLI_showsTheSignatureStateOfEveryManifest(t *testing.T) {
	// An old or unsigned backup is reported, not failed.
	nbDir := plainNotebook(t)
	takeBackup(t, nbDir, nil)
	code, so, se := runDrillCLI([]string{nbDir}, "", nil)
	if code != 0 || !strings.Contains(so, "manifest: unauthenticated") {
		t.Fatalf("unsigned: %d\n%s\n%s", code, so, se)
	}

	// Signed, with the key from the environment.
	nbDir = plainNotebook(t)
	signedBackup(t, nbDir, cliSigningKey)
	env := map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY": cliSigningKey}
	code, so, se = runDrillCLI([]string{nbDir}, "", env)
	if code != 0 || !strings.Contains(so, "manifest: signed") || !strings.Contains(so, "manifest-signature") {
		t.Fatalf("signed: %d\n%s\n%s", code, so, se)
	}

	// Signed, with the key from a file (a secret store mount).
	kf := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(kf, []byte(cliSigningKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, so, se = runDrillCLI([]string{nbDir}, "", map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY_FILE": kf})
	if code != 0 || !strings.Contains(so, "manifest: signed") {
		t.Fatalf("signed by file: %d\n%s\n%s", code, so, se)
	}

	// Signed, but no key to check it: reported, not failed.
	code, so, _ = runDrillCLI([]string{nbDir}, "", nil)
	if code != 0 || !strings.Contains(so, "manifest: unverified") {
		t.Fatalf("no key: %d\n%s", code, so)
	}
}

func TestBackupDrillCLI_aWrongKeyOrATamperedManifestFailsAsAMismatchOnly(t *testing.T) {
	nbDir := plainNotebook(t)
	mp := signedBackup(t, nbDir, cliSigningKey)
	other := "another-dedicated-signing-key-9876543210"
	code, so, se := runDrillCLI([]string{nbDir}, "", map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY": other})
	if code != 1 || !strings.Contains(so, "manifest: mismatch") || !strings.Contains(so, "signature_mismatch") {
		t.Fatalf("wrong key: %d\n%s\n%s", code, so, se)
	}
	for _, leak := range []string{cliSigningKey, other} {
		if strings.Contains(so+se, leak) {
			t.Fatalf("output leaks a key:\n%s%s", so, se)
		}
	}

	m, _ := backup.LoadManifest(mp)
	m.BundleSHA = strings.Repeat("0", 64)
	if _, err := backup.SaveManifest(filepath.Dir(mp), m); err != nil { // hash changed, HMAC kept
		t.Fatal(err)
	}
	code, so, _ = runDrillCLI([]string{nbDir}, "", map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY": cliSigningKey})
	if code != 1 || !strings.Contains(so, "signature_mismatch") {
		t.Fatalf("tampered: %d\n%s", code, so)
	}
}

func TestBackupDrillCLI_aBadSigningKeySettingIsRefusedWithoutEchoingIt(t *testing.T) {
	nbDir := plainNotebook(t)
	takeBackup(t, nbDir, nil)
	code, so, se := runDrillCLI([]string{nbDir}, "", map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY": "short-key-value"})
	if code != 1 || !strings.Contains(se, "NOTEROOT_BACKUP_SIGNING_KEY") || strings.Contains(so+se, "short-key-value") {
		t.Fatalf("short key: %d\n%s\n%s", code, so, se)
	}
	missing := filepath.Join(t.TempDir(), "absent")
	code, _, se = runDrillCLI([]string{nbDir}, "", map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY_FILE": missing})
	if code != 1 || !strings.Contains(se, "NOTEROOT_BACKUP_SIGNING_KEY_FILE") {
		t.Fatalf("missing key file: %d\n%s", code, se)
	}
	code, _, se = runDrillCLI([]string{nbDir}, "", map[string]string{
		"NOTEROOT_BACKUP_SIGNING_KEY": cliSigningKey, "NOTEROOT_BACKUP_SIGNING_KEY_FILE": missing,
	})
	if code != 1 || !strings.Contains(se, "only one") {
		t.Fatalf("both: %d\n%s", code, se)
	}
}
