package backup

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// MinSigningKeyBytes is the shortest backup signing key accepted. A key
// shorter than the HMAC-SHA256 block of entropy this asks for is a typo,
// not a secret.
const MinSigningKeyBytes = 32

// Authentication states of a manifest, as a drill reports them.
const (
	// AuthSigned: the manifest carries an HMAC and it verifies with the key.
	AuthSigned = "signed"
	// AuthUnauthenticated: the manifest carries no HMAC (a backup taken
	// without a signing key, or before signing existed). Only its sha256
	// hashes vouch for the files; nothing vouches for the manifest.
	AuthUnauthenticated = "unauthenticated"
	// AuthUnverified: the manifest is signed but no key is configured to
	// check it.
	AuthUnverified = "unverified"
	// AuthMismatch: the manifest is signed and the signature does not match:
	// the manifest or the HMAC changed, or another key signed it. Nothing
	// more is revealed than that.
	AuthMismatch = "mismatch"
)

// Domain separation: a signature or key id made for one purpose never
// validates as another.
const (
	macDomain   = "noteroot backup manifest v1\n"
	keyIDDomain = "noteroot backup key id v1\n"
)

// Signer signs and verifies backup manifests with a dedicated backup
// signing key: separate from every note encryption key and authentication
// secret. It holds a private copy of the key; call Zero when done.
//
// A nil *Signer is valid and means no key is configured: it signs nothing
// and verifies nothing.
type Signer struct {
	key   []byte
	keyID string
}

// NewSigner copies key (which must be at least MinSigningKeyBytes long).
// The caller may wipe its own copy.
func NewSigner(key []byte) (*Signer, error) {
	if len(key) < MinSigningKeyBytes {
		return nil, fmt.Errorf("backup signing key must be at least %d bytes", MinSigningKeyBytes)
	}
	s := &Signer{key: append([]byte(nil), key...)}
	sum := sha256.Sum256(append([]byte(keyIDDomain), key...))
	s.keyID = hex.EncodeToString(sum[:8])
	return s, nil
}

// KeyID names the key without revealing it: a truncated hash, enough to
// tell two keys apart (a rotated key) and nothing more.
func (s *Signer) KeyID() string {
	if s == nil {
		return ""
	}
	return s.keyID
}

// Configured reports whether s holds a key, so a manifest is expected to be
// signed. A nil or zeroed signer is not configured.
func (s *Signer) Configured() bool { return s != nil && len(s.key) > 0 }

// Zero wipes the key. A zeroed signer signs and verifies nothing.
func (s *Signer) Zero() {
	if s == nil {
		return
	}
	for i := range s.key {
		s.key[i] = 0
	}
	s.key = nil
}

// Sign stamps m with this signer's key id and an HMAC-SHA256 over the rest
// of the manifest, replacing any earlier signature. A nil or zeroed signer
// leaves m unsigned.
func (s *Signer) Sign(m *Manifest) {
	if s == nil || len(s.key) == 0 {
		return
	}
	m.KeyID = s.keyID
	m.HMAC = hex.EncodeToString(s.mac(*m))
}

// Verify reports the authentication state of m (see the Auth constants).
func (s *Signer) Verify(m Manifest) string {
	if m.HMAC == "" {
		return AuthUnauthenticated
	}
	if s == nil || len(s.key) == 0 {
		return AuthUnverified
	}
	got, err := hex.DecodeString(m.HMAC)
	if err != nil {
		return AuthMismatch
	}
	if !hmac.Equal(got, s.mac(m)) {
		return AuthMismatch
	}
	return AuthSigned
}

// mac is the HMAC over the canonical manifest: its JSON without the HMAC
// field, so the signature covers every other field, the key id included.
// The caller has checked that the key is present.
func (s *Signer) mac(m Manifest) []byte {
	m.HMAC = ""
	raw, _ := json.Marshal(m) // plain strings and a time: cannot fail
	h := hmac.New(sha256.New, s.key)
	h.Write([]byte(macDomain))
	h.Write(raw)
	return h.Sum(nil)
}
