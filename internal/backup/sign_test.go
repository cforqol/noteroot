package backup

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	signKeyA = "a-dedicated-backup-signing-key-0123456789"
	signKeyB = "another-dedicated-signing-key-9876543210"
)

func mustSigner(t *testing.T, key string) *Signer {
	t.Helper()
	s, err := NewSigner([]byte(key))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sampleManifest() Manifest {
	return Manifest{
		CreatedAt:  time.Date(2026, 12, 8, 10, 0, 0, 123456789, time.UTC),
		BundlePath: "20261208T100000Z-vault.bundle",
		BundleSHA:  strings.Repeat("a", 64),
		StatePath:  "20261208T100000Z-state.db",
		StateSHA:   strings.Repeat("b", 64),
	}
}

func TestNewSigner_rejectsAShortKey(t *testing.T) {
	if _, err := NewSigner([]byte("too-short")); err == nil {
		t.Fatal("a short key must be refused")
	}
	if _, err := NewSigner(nil); err == nil {
		t.Fatal("an empty key must be refused")
	}
	if _, err := NewSigner([]byte(strings.Repeat("k", MinSigningKeyBytes))); err != nil {
		t.Fatalf("a key of the minimum size: %v", err)
	}
}

func TestSigner_keyIDIsStableDistinctAndHidesTheKey(t *testing.T) {
	a, a2, b := mustSigner(t, signKeyA), mustSigner(t, signKeyA), mustSigner(t, signKeyB)
	if a.KeyID() == "" || a.KeyID() != a2.KeyID() {
		t.Fatalf("key id not stable: %q %q", a.KeyID(), a2.KeyID())
	}
	if a.KeyID() == b.KeyID() {
		t.Fatal("two keys share a key id")
	}
	if strings.Contains(signKeyA, a.KeyID()) || strings.Contains(a.KeyID(), signKeyA[:8]) {
		t.Fatal("the key id leaks key material")
	}
}

func TestSign_thenVerifyPassesAndSurvivesASaveLoadRoundTrip(t *testing.T) {
	s := mustSigner(t, signKeyA)
	m := sampleManifest()
	s.Sign(&m)
	if m.HMAC == "" || m.KeyID != s.KeyID() {
		t.Fatalf("not signed: %+v", m)
	}
	if got := s.Verify(m); got != AuthSigned {
		t.Fatalf("verify = %q, want signed", got)
	}
	dir := t.TempDir()
	p, err := SaveManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadManifest(p)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Verify(loaded); got != AuthSigned {
		t.Fatalf("a saved and reloaded manifest verifies as %q", got)
	}
}

func TestVerify_everyTamperCaseIsAMismatch(t *testing.T) {
	s := mustSigner(t, signKeyA)
	base := sampleManifest()
	s.Sign(&base)
	cases := map[string]func(m *Manifest){
		"bundle hash": func(m *Manifest) { m.BundleSHA = strings.Repeat("c", 64) },
		"state hash":  func(m *Manifest) { m.StateSHA = strings.Repeat("c", 64) },
		"bundle name": func(m *Manifest) { m.BundlePath = "other-vault.bundle" },
		"created at":  func(m *Manifest) { m.CreatedAt = m.CreatedAt.Add(time.Second) },
		"errors":      func(m *Manifest) { m.Errors = []string{"added"} },
		"hmac":        func(m *Manifest) { m.HMAC = strings.Repeat("0", len(m.HMAC)) },
		"hmac text":   func(m *Manifest) { m.HMAC = "not-hex" },
		"key id":      func(m *Manifest) { m.KeyID = "0000000000000000" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			m := base
			mutate(&m)
			if got := s.Verify(m); got != AuthMismatch {
				t.Fatalf("verify = %q, want mismatch", got)
			}
		})
	}
}

func TestVerify_aWrongKeyIsAMismatch(t *testing.T) {
	m := sampleManifest()
	mustSigner(t, signKeyA).Sign(&m)
	if got := mustSigner(t, signKeyB).Verify(m); got != AuthMismatch {
		t.Fatalf("verify with the wrong key = %q, want mismatch", got)
	}
}

func TestVerify_unsignedAndUnverifiableStates(t *testing.T) {
	m := sampleManifest()
	if got := mustSigner(t, signKeyA).Verify(m); got != AuthUnauthenticated {
		t.Fatalf("an old manifest = %q, want unauthenticated", got)
	}
	var none *Signer
	if got := none.Verify(m); got != AuthUnauthenticated {
		t.Fatalf("no key, no hmac = %q, want unauthenticated", got)
	}
	mustSigner(t, signKeyA).Sign(&m)
	if got := none.Verify(m); got != AuthUnverified {
		t.Fatalf("a signed manifest without a key = %q, want unverified", got)
	}
}

func TestSign_nilSignerLeavesTheManifestUnsigned(t *testing.T) {
	var none *Signer
	m := sampleManifest()
	none.Sign(&m)
	if m.HMAC != "" || m.KeyID != "" {
		t.Fatalf("a nil signer signed: %+v", m)
	}
}

func TestSign_resigningReplacesAnEarlierSignature(t *testing.T) {
	s := mustSigner(t, signKeyA)
	m := sampleManifest()
	s.Sign(&m)
	first := m.HMAC
	m.BundleSHA = strings.Repeat("d", 64)
	s.Sign(&m)
	if m.HMAC == first || s.Verify(m) != AuthSigned {
		t.Fatalf("resign failed: %+v", m)
	}
}

func TestKeyID_ofNoSignerIsEmpty(t *testing.T) {
	var none *Signer
	if none.KeyID() != "" {
		t.Fatal("a nil signer has a key id")
	}
}

func TestSigner_zeroWipesTheKey(t *testing.T) {
	s := mustSigner(t, signKeyA)
	s.Zero()
	for _, b := range s.key {
		if b != 0 {
			t.Fatal("key material survived Zero")
		}
	}
	m := sampleManifest()
	s.Sign(&m) // must not panic and must not produce a usable signature
	if m.HMAC != "" {
		t.Fatalf("a zeroed signer signed: %+v", m)
	}
	s.Zero() // twice is harmless
	var none *Signer
	none.Zero()
}

// The drill.

func signedFixture(t *testing.T, key string) (Manifest, string, *Signer) {
	t.Helper()
	m, dir := drillFixture(t)
	s := mustSigner(t, key)
	s.Sign(&m)
	return m, dir, s
}

func TestDrill_aSignedBackupVerifiesFirst(t *testing.T) {
	m, dir, s := signedFixture(t, signKeyA)
	r, err := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Signer: s})
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || r.Auth != AuthSigned {
		t.Fatalf("auth=%q checks=%+v", r.Auth, r.Checks)
	}
	if r.Checks[0].Name != "manifest-signature" || !r.Checks[0].Pass {
		t.Fatalf("first check = %+v", r.Checks[0])
	}
}

func TestDrill_aTamperedManifestStopsTheDrillWithOneDistinctReason(t *testing.T) {
	m, dir, s := signedFixture(t, signKeyA)
	m.BundleSHA = strings.Repeat("0", 64) // a forged hash, signature kept
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Signer: s})
	if r.OK() || r.Auth != AuthMismatch {
		t.Fatalf("auth=%q ok=%v", r.Auth, r.OK())
	}
	if got := failedWith(r, "manifest-signature"); got != ReasonSignatureMismatch {
		t.Fatalf("reason = %q", got)
	}
	if len(r.Checks) != 1 {
		t.Fatalf("a forged manifest must not be trusted further: %+v", r.Checks)
	}
}

func TestDrill_aWrongKeyIsAMismatchThatSaysNothingMore(t *testing.T) {
	m, dir, _ := signedFixture(t, signKeyA)
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Signer: mustSigner(t, signKeyB), Log: log})
	if r.Auth != AuthMismatch || failedWith(r, "manifest-signature") != ReasonSignatureMismatch {
		t.Fatalf("auth=%q checks=%+v", r.Auth, r.Checks)
	}
	for _, secret := range []string{signKeyA, signKeyB, m.HMAC} {
		if strings.Contains(buf.String(), secret) {
			t.Fatalf("the log carries secret material:\n%s", buf.String())
		}
	}
}

func TestDrill_hashTamperWithTheFileAloneStaysAHashMismatch(t *testing.T) {
	m, dir, s := signedFixture(t, signKeyA)
	if err := os.WriteFile(filepath.Join(dir, m.BundlePath), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Signer: s})
	if r.Auth != AuthSigned || failedWith(r, "bundle-hash") != ReasonHashMismatch {
		t.Fatalf("auth=%q checks=%+v", r.Auth, r.Checks)
	}
}

func TestDrill_anUnsignedBackupWithoutAKeyIsReportedUnauthenticatedNotFailed(t *testing.T) {
	m, dir := drillFixture(t)
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
	if !r.OK() || r.Auth != AuthUnauthenticated {
		t.Fatalf("auth=%q ok=%v", r.Auth, r.OK())
	}
	for _, c := range r.Checks {
		if c.Name == "manifest-signature" {
			t.Fatal("an unsigned manifest must not add a signature check without a key")
		}
	}
}

// Downgrade: with a key configured, a manifest whose HMAC was stripped must
// not pass as "unauthenticated".
func TestDrill_aStrippedSignatureFailsWhenAKeyIsConfigured(t *testing.T) {
	m, dir, s := signedFixture(t, signKeyA)
	m.HMAC, m.KeyID = "", ""
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m, Signer: s})
	if r.OK() || failedWith(r, "manifest-signature") != ReasonSignatureMissing {
		t.Fatalf("auth=%q checks=%+v", r.Auth, r.Checks)
	}
	m2, dir2 := drillFixture(t) // never signed, key now configured
	r, _ = Drill(context.Background(), DrillOptions{Dir: dir2, Manifest: m2, Signer: s})
	if r.OK() || failedWith(r, "manifest-signature") != ReasonSignatureMissing {
		t.Fatalf("auth=%q checks=%+v", r.Auth, r.Checks)
	}
}

func TestDrill_aSignedBackupWithoutAKeyIsUnverifiedNotFailed(t *testing.T) {
	m, dir, _ := signedFixture(t, signKeyA)
	r, _ := Drill(context.Background(), DrillOptions{Dir: dir, Manifest: m})
	if !r.OK() || r.Auth != AuthUnverified {
		t.Fatalf("auth=%q ok=%v", r.Auth, r.OK())
	}
}

// Conversion rewrites backup files, so the manifest hashes move with them.

func TestRefreshManifestFor_resignsASignedManifestWithTheSameKey(t *testing.T) {
	dir := t.TempDir()
	m := sampleManifest()
	s := mustSigner(t, signKeyA)
	s.Sign(&m)
	p, err := SaveManifest(dir, m)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, m.BundlePath), []byte("converted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshManifestFor(dir, m.BundlePath, s); err != nil {
		t.Fatal(err)
	}
	got, _ := LoadManifest(p)
	if got.BundleSHA == m.BundleSHA || s.Verify(got) != AuthSigned {
		t.Fatalf("not re-signed: %+v", got)
	}
}

func TestRefreshManifestFor_dropsTheSignatureItCannotRenew(t *testing.T) {
	for name, s := range map[string]*Signer{"no key": nil, "other key": mustSigner(t, signKeyB)} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			m := sampleManifest()
			mustSigner(t, signKeyA).Sign(&m)
			p, _ := SaveManifest(dir, m)
			if err := os.WriteFile(filepath.Join(dir, m.StatePath), []byte("converted"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := RefreshManifestFor(dir, m.StatePath, s); err != nil {
				t.Fatal(err)
			}
			got, _ := LoadManifest(p)
			if got.HMAC != "" || got.KeyID != "" {
				t.Fatalf("a stale signature was kept: %+v", got)
			}
			if mustSigner(t, signKeyA).Verify(got) != AuthUnauthenticated {
				t.Fatal("a rewritten manifest must read as unauthenticated, not as a forgery")
			}
		})
	}
}

func TestRefreshManifestFor_leavesAnUnsignedManifestUnsigned(t *testing.T) {
	dir := t.TempDir()
	m := sampleManifest()
	p, _ := SaveManifest(dir, m)
	if err := os.WriteFile(filepath.Join(dir, m.BundlePath), []byte("converted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RefreshManifestFor(dir, m.BundlePath, mustSigner(t, signKeyA)); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadManifest(p); got.HMAC != "" {
		t.Fatalf("an old manifest was signed retroactively: %+v", got)
	}
}
