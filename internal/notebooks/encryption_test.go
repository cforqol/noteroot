package notebooks

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/BurntSushi/toml"

	"noteroot/internal/crypt"
)

func fastEnc(t *testing.T, pw string) (*Encryption, crypt.Key) {
	t.Helper()
	p, err := crypt.NewParams()
	if err != nil {
		t.Fatal(err)
	}
	p.Time, p.MemoryKiB, p.Threads = 1, 8, 1
	k, p, err := crypt.Setup([]byte(pw), p)
	if err != nil {
		t.Fatal(err)
	}
	return NewEncryption(p), k
}

func TestEncryptionParamsRoundTrip(t *testing.T) {
	e, k := fastEnc(t, "correct horse")
	p, err := e.Params()
	if err != nil {
		t.Fatal(err)
	}
	got, err := p.Unlock([]byte("correct horse"))
	if err != nil || got != k {
		t.Fatalf("unlock via manifest params: %v", err)
	}
	bad := *e
	bad.Salt = "!!!not-base64"
	if _, err := bad.Params(); !errors.Is(err, crypt.ErrBadParams) {
		t.Fatalf("want ErrBadParams, got %v", err)
	}
	bad = *e
	bad.Check = "!!!"
	if _, err := bad.Params(); !errors.Is(err, crypt.ErrBadParams) {
		t.Fatalf("want ErrBadParams for check, got %v", err)
	}
}

func TestSetEncryptionPersistsAndRegisters(t *testing.T) {
	reg, l := retentionFixture(t, "")
	t.Cleanup(func() { forgetKeys(l) })
	e, _ := fastEnc(t, "correct horse")

	nb, err := reg.SetEncryption("work", e)
	if err != nil {
		t.Fatal(err)
	}
	if !nb.Manifest.Encrypted() {
		t.Fatal("manifest must report encrypted")
	}
	if !crypt.Keys.Lookup(l.Vault()).Enabled || !crypt.Keys.Lookup(l.Resources()).Enabled {
		t.Fatal("keyring not enabled for vault and resources")
	}
	// Unknown manifest keys survive, encryption table is on disk, no password anywhere.
	raw, _ := os.ReadFile(l.Manifest())
	if !contains(raw, "[encryption]") || contains(raw, "correct horse") {
		t.Fatalf("manifest: %s", raw)
	}

	// Reload: locked but enabled.
	crypt.Keys.Disable(l.Vault())
	crypt.Keys.Disable(l.Resources())
	reg2, problems := Open(filepath.Dir(filepath.Dir(l.Root())))
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	nb2, _ := reg2.Get("work")
	if !nb2.Manifest.Encrypted() || crypt.Keys.Lookup(l.Vault()).Key != nil || !crypt.Keys.Lookup(l.Vault()).Enabled {
		t.Fatal("reopened notebook must be encrypted and locked")
	}

	// Remove.
	if _, err := reg2.SetEncryption("work", nil); err != nil {
		t.Fatal(err)
	}
	if crypt.Keys.Lookup(l.Vault()).Enabled {
		t.Fatal("keyring still enabled after removal")
	}
	var m map[string]any
	_, _ = toml.DecodeFile(l.Manifest(), &m)
	if _, ok := m["encryption"]; ok {
		t.Fatal("encryption table not removed")
	}
	if m["slug"] != "work" {
		t.Fatal("other keys lost")
	}
}

func TestSetEncryptionUnknownNotebook(t *testing.T) {
	reg, _ := retentionFixture(t, "")
	e, _ := fastEnc(t, "correct horse")
	if _, err := reg.SetEncryption("nope", e); !errors.Is(err, ErrNoNotebook) {
		t.Fatalf("got %v", err)
	}
}

func TestUnlockAndLock(t *testing.T) {
	reg, l := retentionFixture(t, "")
	t.Cleanup(func() { forgetKeys(l) })
	e, k := fastEnc(t, "correct horse")
	_, _ = reg.SetEncryption("work", e)

	if err := reg.Unlock("work", []byte("wrong password")); !errors.Is(err, crypt.ErrWrongPassword) {
		t.Fatalf("want ErrWrongPassword, got %v", err)
	}
	if crypt.Keys.Lookup(l.Vault()).Key != nil {
		t.Fatal("wrong password must not unlock")
	}
	if err := reg.Unlock("work", []byte("correct horse")); err != nil {
		t.Fatal(err)
	}
	if st := crypt.Keys.Lookup(l.Vault()); st.Key == nil || *st.Key != k {
		t.Fatal("vault key not loaded")
	}
	if st := crypt.Keys.Lookup(l.Resources()); st.Key == nil || *st.Key != k {
		t.Fatal("resources key not loaded")
	}
	if !reg.Unlocked("work") {
		t.Fatal("Unlocked must be true")
	}
	if err := reg.Lock("work"); err != nil {
		t.Fatal(err)
	}
	if reg.Unlocked("work") {
		t.Fatal("still unlocked after Lock")
	}
	if err := reg.Unlock("nope", []byte("x")); !errors.Is(err, ErrNoNotebook) {
		t.Fatalf("got %v", err)
	}
	if err := reg.Lock("nope"); !errors.Is(err, ErrNoNotebook) {
		t.Fatalf("got %v", err)
	}
}

func TestUnlockPlainNotebook(t *testing.T) {
	reg, _ := retentionFixture(t, "")
	if err := reg.Unlock("work", []byte("x")); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("got %v", err)
	}
}

func TestRenameKeepsKeyring(t *testing.T) {
	reg, l := retentionFixture(t, "")
	e, _ := fastEnc(t, "correct horse")
	_, _ = reg.SetEncryption("work", e)
	_ = reg.Unlock("work", []byte("correct horse"))
	nb, err := reg.Rename("work", "play")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { forgetKeys(nb.Layout) })
	if crypt.Keys.Lookup(l.Vault()).Enabled {
		t.Fatal("old path still registered")
	}
	if st := crypt.Keys.Lookup(nb.Layout.Vault()); !st.Enabled || st.Key == nil {
		t.Fatalf("new path must stay unlocked: %+v", st)
	}
}

func TestArchiveDropsKeys(t *testing.T) {
	reg, l := retentionFixture(t, "")
	e, _ := fastEnc(t, "correct horse")
	_, _ = reg.SetEncryption("work", e)
	_ = reg.Unlock("work", []byte("correct horse"))
	if _, err := reg.Delete("work"); err != nil {
		t.Fatal(err)
	}
	if crypt.Keys.Lookup(l.Vault()).Enabled {
		t.Fatal("archived notebook still registered")
	}
}

func forgetKeys(l Layout) {
	for _, r := range l.CryptRoots() {
		crypt.Keys.Disable(r)
	}
}

func contains(b []byte, s string) bool {
	return len(b) >= len(s) && string(b) != "" && indexOf(string(b), s) >= 0
}

func indexOf(h, n string) int {
	for i := 0; i+len(n) <= len(h); i++ {
		if h[i:i+len(n)] == n {
			return i
		}
	}
	return -1
}
