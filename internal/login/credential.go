// Package login holds the single-user credential for the "login" auth
// mode (ADR 0005): the stored argon2id hash, its validation, and the
// user-name rules. The server never holds the clear password; the
// environment carries only the hash produced by `noteroot hash-password`.
package login

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"noteroot/internal/lock"
)

// MinPasswordLen is the shortest password `hash-password` accepts.
const MinPasswordLen = 12

const (
	scheme     = "argon2id"
	maxUserLen = 64
	hashBytes  = 32 // argon2 key length used by internal/lock
	saltBytes  = 16
)

var (
	// ErrWeak reports a password shorter than MinPasswordLen.
	ErrWeak = errors.New("password too short")
	// ErrMalformed reports a stored hash that is not `argon2id$<salt>$<hash>`.
	ErrMalformed = errors.New("malformed password hash")
)

// HashPassword returns the storable form `argon2id$<salt>$<hash>` (the
// parameters are those of internal/lock, see lock.FormatParams).
func HashPassword(password string) (string, error) {
	if utf8.RuneCountInString(password) < MinPasswordLen {
		return "", ErrWeak
	}
	hash, salt, err := lock.Hash(password)
	if err != nil {
		return "", err
	}
	return scheme + "$" + salt + "$" + hash, nil
}

func split(encoded string) (salt, hash string, ok bool) {
	parts := strings.Split(strings.TrimSpace(encoded), "$")
	if len(parts) != 3 || parts[0] != scheme {
		return "", "", false
	}
	return parts[1], parts[2], true
}

// ValidateHash reports whether encoded is a well-formed stored hash.
func ValidateHash(encoded string) error {
	salt, hash, ok := split(encoded)
	if !ok {
		return ErrMalformed
	}
	s, err := base64.RawStdEncoding.DecodeString(salt)
	if err != nil || len(s) != saltBytes {
		return ErrMalformed
	}
	h, err := base64.RawStdEncoding.DecodeString(hash)
	if err != nil || len(h) != hashBytes {
		return ErrMalformed
	}
	return nil
}

// Verify reports whether password matches encoded, in constant time. A
// malformed hash never matches.
func Verify(password, encoded string) bool {
	if ValidateHash(encoded) != nil {
		return false
	}
	salt, hash, _ := split(encoded)
	return lock.Verify(password, hash, salt)
}

var (
	burnOnce sync.Once
	burnHash string
)

// Burn spends the time of one verification. Login calls it for an unknown
// user name so the response time does not reveal whether the user exists.
func Burn(password string) {
	burnOnce.Do(func() { burnHash, _ = HashPassword("burn burn burn burn") })
	_ = Verify(password, burnHash)
}

// ValidateUser checks the configured user name: 1-64 characters, no
// control characters, no leading or trailing space.
func ValidateUser(user string) error {
	n := utf8.RuneCountInString(user)
	if n < 1 || n > maxUserLen {
		return errors.New("must be 1-64 characters")
	}
	if strings.TrimSpace(user) != user {
		return errors.New("must not start or end with a space")
	}
	for _, r := range user {
		if unicode.IsControl(r) {
			return errors.New("must not contain control characters")
		}
	}
	return nil
}

// UserEqual compares two user names in constant time.
func UserEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}
