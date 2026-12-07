package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"noteroot/internal/login"
)

// loadLogin reads and validates the login-mode settings (ADR 0005). It
// runs only when NOTEROOT_AUTH_MODE=login, so the other modes never
// look at these variables. Errors name the variable, never its value:
// the hash is credential material.
func loadLogin(c *Config) error {
	c.LoginUser = os.Getenv("NOTEROOT_LOGIN_USER")
	if err := login.ValidateUser(c.LoginUser); err != nil {
		return fmt.Errorf("NOTEROOT_LOGIN_USER (required in login mode): %w", err)
	}

	hash := strings.TrimSpace(os.Getenv("NOTEROOT_LOGIN_PASSWORD_HASH"))
	file := os.Getenv("NOTEROOT_LOGIN_PASSWORD_HASH_FILE")
	switch {
	case hash != "" && file != "":
		return errors.New("set only one of NOTEROOT_LOGIN_PASSWORD_HASH and NOTEROOT_LOGIN_PASSWORD_HASH_FILE")
	case file != "":
		b, err := os.ReadFile(file)
		if err != nil {
			return fmt.Errorf("NOTEROOT_LOGIN_PASSWORD_HASH_FILE: %w", errors.Unwrap(err))
		}
		hash = strings.TrimSpace(string(b))
	case hash == "":
		return errors.New("NOTEROOT_LOGIN_PASSWORD_HASH (or NOTEROOT_LOGIN_PASSWORD_HASH_FILE) is required in login mode; create one with `noteroot hash-password`")
	}
	if err := login.ValidateHash(hash); err != nil {
		return errors.New("the login password hash is not valid; create one with `noteroot hash-password`")
	}
	c.LoginPasswordHash = hash

	var err error
	if c.SessionIdle, err = duration("NOTEROOT_SESSION_IDLE", DefaultSessionIdle); err != nil {
		return err
	}
	if c.SessionMax, err = duration("NOTEROOT_SESSION_MAX", DefaultSessionMax); err != nil {
		return err
	}
	if c.SessionIdle > c.SessionMax {
		return fmt.Errorf("NOTEROOT_SESSION_IDLE (%s) must not exceed NOTEROOT_SESSION_MAX (%s)", c.SessionIdle, c.SessionMax)
	}
	return nil
}

// duration parses a positive duration from the environment.
func duration(key string, def time.Duration) (time.Duration, error) {
	v := os.Getenv(key)
	if v == "" {
		return def, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("bad %s %q: %w", key, v, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s must be positive, got %q", key, v)
	}
	return d, nil
}
