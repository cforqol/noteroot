package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/login"
)

// loginEnv sets a valid login-mode environment and returns its hash.
func loginEnv(t *testing.T) string {
	t.Helper()
	h, err := login.HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	setenv(t, "NOTEROOT_DATA_DIR", "/data/notes")
	setenv(t, "NOTEROOT_AUTH_MODE", "login")
	setenv(t, "NOTEROOT_LOGIN_USER", "admin")
	setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH", h)
	for _, k := range []string{"NOTEROOT_LOGIN_PASSWORD_HASH_FILE", "NOTEROOT_SESSION_IDLE", "NOTEROOT_SESSION_MAX"} {
		unsetenv(t, k)
	}
	return h
}

func TestLoad_loginMode(t *testing.T) {
	h := loginEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() = %v", err)
	}
	if cfg.AuthMode != AuthLogin || cfg.LoginUser != "admin" || cfg.LoginPasswordHash != h {
		t.Errorf("cfg = %+v", cfg)
	}
	if cfg.SessionIdle != 8*time.Hour || cfg.SessionMax != 7*24*time.Hour {
		t.Errorf("session defaults = %v / %v", cfg.SessionIdle, cfg.SessionMax)
	}
}

func TestLoad_loginHashFromFile(t *testing.T) {
	h := loginEnv(t)
	unsetenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH")
	f := filepath.Join(t.TempDir(), "hash")
	if err := os.WriteFile(f, []byte(h+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH_FILE", f)
	cfg, err := Load()
	if err != nil || cfg.LoginPasswordHash != h {
		t.Fatalf("Load() = %v, hash ok = %v", err, cfg.LoginPasswordHash == h)
	}
}

func TestLoad_loginSessionOverrides(t *testing.T) {
	loginEnv(t)
	setenv(t, "NOTEROOT_SESSION_IDLE", "30m")
	setenv(t, "NOTEROOT_SESSION_MAX", "24h")
	cfg, err := Load()
	if err != nil || cfg.SessionIdle != 30*time.Minute || cfg.SessionMax != 24*time.Hour {
		t.Fatalf("Load() = %v, %v / %v", err, cfg.SessionIdle, cfg.SessionMax)
	}
}

func TestLoad_loginRefusesBadConfig(t *testing.T) {
	cases := map[string]struct {
		mutate func(t *testing.T)
		want   string
	}{
		"missing user":   {func(t *testing.T) { unsetenv(t, "NOTEROOT_LOGIN_USER") }, "NOTEROOT_LOGIN_USER"},
		"bad user":       {func(t *testing.T) { setenv(t, "NOTEROOT_LOGIN_USER", " admin") }, "NOTEROOT_LOGIN_USER"},
		"missing hash":   {func(t *testing.T) { unsetenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH") }, "NOTEROOT_LOGIN_PASSWORD_HASH"},
		"malformed hash": {func(t *testing.T) { setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH", "hunter2hunter2") }, "hash-password"},
		"both sources": {func(t *testing.T) {
			setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH_FILE", filepath.Join(t.TempDir(), "x"))
		}, "only one"},
		"unreadable file": {func(t *testing.T) {
			unsetenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH")
			setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH_FILE", filepath.Join(t.TempDir(), "absent"))
		}, "NOTEROOT_LOGIN_PASSWORD_HASH_FILE"},
		"bad idle": {func(t *testing.T) { setenv(t, "NOTEROOT_SESSION_IDLE", "soon") }, "NOTEROOT_SESSION_IDLE"},
		"zero max": {func(t *testing.T) { setenv(t, "NOTEROOT_SESSION_MAX", "0s") }, "NOTEROOT_SESSION_MAX"},
		"idle above max": {func(t *testing.T) {
			setenv(t, "NOTEROOT_SESSION_IDLE", "48h")
			setenv(t, "NOTEROOT_SESSION_MAX", "24h")
		}, "NOTEROOT_SESSION_IDLE"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			loginEnv(t)
			c.mutate(t)
			_, err := Load()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("Load() = %v, want an error naming %q", err, c.want)
			}
		})
	}
}

// The hash is a secret-adjacent value: a bad one must not be echoed back.
func TestLoad_loginErrorsDoNotEchoTheHash(t *testing.T) {
	loginEnv(t)
	setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH", "argon2id$AAAA$secret-looking-value")
	_, err := Load()
	if err == nil || strings.Contains(err.Error(), "secret-looking-value") {
		t.Fatalf("err = %v", err)
	}
}

// Other modes ignore the login variables entirely.
func TestLoad_loginVarsIgnoredOutsideLoginMode(t *testing.T) {
	loginEnv(t)
	setenv(t, "NOTEROOT_AUTH_MODE", "forward")
	setenv(t, "NOTEROOT_LOGIN_PASSWORD_HASH", "garbage")
	if _, err := Load(); err != nil {
		t.Fatalf("Load() = %v", err)
	}
}
