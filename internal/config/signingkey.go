package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// MinBackupSigningKeyBytes is the shortest backup signing key accepted
// (the same floor backup.NewSigner enforces).
const MinBackupSigningKeyBytes = 32

// loadBackupSigningKey sets c.BackupSigningKey from the environment.
func loadBackupSigningKey(c *Config) error {
	key, err := ReadBackupSigningKey(os.Getenv)
	if err != nil {
		return err
	}
	c.BackupSigningKey = key
	return nil
}

// ReadBackupSigningKey reads the dedicated backup signing key from
// NOTEROOT_BACKUP_SIGNING_KEY, or from the file named by
// NOTEROOT_BACKUP_SIGNING_KEY_FILE (a secret store mount), through getenv so
// the command line tools share the server's rules. The key is optional: ""
// with no error means none is configured and backups run unsigned. Errors
// name the variable, never the key.
func ReadBackupSigningKey(getenv func(string) string) (string, error) {
	key := strings.TrimSpace(getenv("NOTEROOT_BACKUP_SIGNING_KEY"))
	file := getenv("NOTEROOT_BACKUP_SIGNING_KEY_FILE")
	switch {
	case key != "" && file != "":
		return "", errors.New("set only one of NOTEROOT_BACKUP_SIGNING_KEY and NOTEROOT_BACKUP_SIGNING_KEY_FILE")
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return "", fmt.Errorf("NOTEROOT_BACKUP_SIGNING_KEY_FILE: %w", errors.Unwrap(err))
		}
		key = strings.TrimSpace(string(b))
	}
	if key != "" && len(key) < MinBackupSigningKeyBytes {
		return "", fmt.Errorf("NOTEROOT_BACKUP_SIGNING_KEY (or its file) must be at least %d bytes; create one with `openssl rand -hex 32`", MinBackupSigningKeyBytes)
	}
	return key, nil
}
