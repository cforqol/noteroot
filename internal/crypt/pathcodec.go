package crypt

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
)

// PathCodec seals names (note paths, upload file names) for the metadata
// databases of an encrypted notebook (ADR 0006, #212).
//
// The sealing is deterministic (SIV style): the nonce is an HMAC of the
// padded name, so the same name always yields the same string. That keeps
// equality lookups and primary keys working in SQL while the database file
// shows nothing but padded ciphertext. Two equal names are visibly equal,
// which is the price of lookup; lengths are padded to 32 bytes.
type PathCodec struct {
	macKey []byte
	aead   cipherAEAD
}

const (
	sealedPrefix = "nrn1:"
	namePad      = 32
)

// ErrName means a stored name is not a valid sealed name for this key.
var ErrName = errors.New("crypt: invalid sealed name")

// NewPathCodec derives the codec's subkeys from the notebook key.
func NewPathCodec(k Key) *PathCodec {
	sub := func(label string) []byte {
		m := hmac.New(sha256.New, k[:])
		m.Write([]byte(label))
		return m.Sum(nil)
	}
	var ek Key
	copy(ek[:], sub("noteroot-name-enc-v1"))
	aead, _ := newAEAD(ek) // a 32-byte key cannot fail
	ek.Zero()
	return &PathCodec{macKey: sub("noteroot-name-mac-v1"), aead: aead}
}

// IsSealedName reports whether s has the sealed form.
func IsSealedName(s string) bool { return strings.HasPrefix(s, sealedPrefix) }

// Seal returns the sealed form of name.
func (c *PathCodec) Seal(name string) string {
	n := 4 + len(name)
	pt := make([]byte, (n+namePad-1)/namePad*namePad)
	binary.BigEndian.PutUint32(pt, uint32(len(name)))
	copy(pt[4:], name)
	m := hmac.New(sha256.New, c.macKey)
	m.Write(pt)
	nonce := m.Sum(nil)[:chacha20poly1305.NonceSizeX]
	out := c.aead.Seal(append([]byte(nil), nonce...), nonce, pt, nil)
	return sealedPrefix + base64.RawURLEncoding.EncodeToString(out)
}

// Open returns the name behind a sealed string.
func (c *PathCodec) Open(s string) (string, error) {
	if !IsSealedName(s) {
		return "", ErrName
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, sealedPrefix))
	if err != nil || len(raw) < chacha20poly1305.NonceSizeX+4+tagLen {
		return "", ErrName
	}
	nonce, ct := raw[:chacha20poly1305.NonceSizeX], raw[chacha20poly1305.NonceSizeX:]
	pt, err := c.aead.Open(nil, nonce, ct, nil)
	if err != nil || len(pt) < 4 {
		return "", ErrName
	}
	n := int(binary.BigEndian.Uint32(pt))
	if n > len(pt)-4 {
		return "", ErrName
	}
	return string(pt[4 : 4+n]), nil
}
