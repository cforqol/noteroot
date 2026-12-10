package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testSigningKey = "a-dedicated-backup-signing-key-0123456789"

func clearSigningEnv(t *testing.T) {
	t.Helper()
	setenv(t, "NOTEROOT_DATA_DIR", "/tmp/x")
	unsetenv(t, "NOTEROOT_BACKUP_SIGNING_KEY")
	unsetenv(t, "NOTEROOT_BACKUP_SIGNING_KEY_FILE")
}

func TestLoad_backupSigningKeyIsOptional(t *testing.T) {
	clearSigningEnv(t)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.BackupSigningKey != "" {
		t.Fatalf("key = %q, want none", c.BackupSigningKey)
	}
}

func TestLoad_backupSigningKeyFromTheEnvironment(t *testing.T) {
	clearSigningEnv(t)
	setenv(t, "NOTEROOT_BACKUP_SIGNING_KEY", testSigningKey)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.BackupSigningKey != testSigningKey {
		t.Fatal("the key from the environment was not loaded")
	}
}

func TestLoad_backupSigningKeyFromAFileTrimsTheTrailingNewline(t *testing.T) {
	clearSigningEnv(t)
	f := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(f, []byte(testSigningKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setenv(t, "NOTEROOT_BACKUP_SIGNING_KEY_FILE", f)
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if c.BackupSigningKey != testSigningKey {
		t.Fatal("the key from the file was not loaded as written")
	}
}

func TestLoad_backupSigningKeyErrorsNameTheVariableNeverTheKey(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "absent")
	cases := map[string]struct {
		set  map[string]string
		want string
	}{
		"too short": {map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY": "short-secret-value"}, "NOTEROOT_BACKUP_SIGNING_KEY"},
		"both set": {map[string]string{
			"NOTEROOT_BACKUP_SIGNING_KEY":      testSigningKey,
			"NOTEROOT_BACKUP_SIGNING_KEY_FILE": missing,
		}, "only one"},
		"unreadable file": {map[string]string{"NOTEROOT_BACKUP_SIGNING_KEY_FILE": missing}, "NOTEROOT_BACKUP_SIGNING_KEY_FILE"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			clearSigningEnv(t)
			for k, v := range tc.set {
				setenv(t, k, v)
			}
			_, err := Load()
			if err == nil {
				t.Fatal("want an error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
			for _, secret := range []string{testSigningKey, "short-secret-value"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("the error leaks the key: %v", err)
				}
			}
		})
	}
}

func TestLoad_aShortKeyInAFileIsRefusedToo(t *testing.T) {
	clearSigningEnv(t)
	f := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(f, []byte("tiny\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setenv(t, "NOTEROOT_BACKUP_SIGNING_KEY_FILE", f)
	if _, err := Load(); err == nil {
		t.Fatal("want an error for a short key")
	}
}
