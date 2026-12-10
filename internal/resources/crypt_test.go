package resources

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

func encStore(t *testing.T) (*LocalStore, crypt.Key) {
	t.Helper()
	s, err := NewLocalStore(filepath.Join(t.TempDir(), "resources"))
	if err != nil {
		t.Fatal(err)
	}
	var k crypt.Key
	copy(k[:], bytes.Repeat([]byte{9}, 32))
	crypt.Keys.Unlock(s.Root(), k)
	t.Cleanup(func() { crypt.Keys.Disable(s.Root()) })
	return s, k
}

func TestEncryptedPutGetRoundTrip(t *testing.T) {
	s, _ := encStore(t)
	data := bytes.Repeat([]byte("ATTACHMENT-SECRET "), 20000) // spans chunks
	want := sha256.Sum256(data)

	sha, n, created, err := s.Put(bytes.NewReader(data))
	if err != nil || !created || n != int64(len(data)) || sha != hex.EncodeToString(want[:]) {
		t.Fatalf("put: sha=%s n=%d created=%v err=%v", sha, n, created, err)
	}
	raw, _ := os.ReadFile(filepath.Join(s.Root(), sha[:2], sha))
	if bytes.Contains(raw, []byte("ATTACHMENT-SECRET")) || !crypt.IsEncrypted(raw) {
		t.Fatal("blob on disk is not ciphertext")
	}
	rc, err := s.Get(sha)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("get mismatch err=%v", err)
	}
	if sz, err := s.Size(sha); err != nil || sz != int64(len(data)) {
		t.Fatalf("size = %d err %v", sz, err)
	}
	// Dedup still works (random nonce must not defeat it).
	if _, _, created, _ := s.Put(bytes.NewReader(data)); created {
		t.Fatal("second put should dedup")
	}
}

func TestLockedStoreRefuses(t *testing.T) {
	s, _ := encStore(t)
	sha, _, _, _ := s.Put(bytes.NewReader([]byte("x")))
	crypt.Keys.Lock(s.Root())
	if _, _, _, err := s.Put(bytes.NewReader([]byte("y"))); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("put: %v", err)
	}
	if _, err := s.Get(sha); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("get: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Root(), sha[:2], sha)); err != nil {
		t.Fatal("blob must remain")
	}
}

func TestEncryptedStorePlainBlobStillReadable(t *testing.T) {
	s, _ := encStore(t)
	crypt.Keys.Disable(s.Root())
	data := []byte("plain legacy blob")
	sha, _, _, _ := s.Put(bytes.NewReader(data))
	var k crypt.Key
	crypt.Keys.Unlock(s.Root(), k)
	rc, err := s.Get(sha)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	_ = rc.Close()
	if !bytes.Equal(got, data) {
		t.Fatal("mixed-state blob unreadable")
	}
	if sz, _ := s.Size(sha); sz != int64(len(data)) {
		t.Fatalf("plain size %d", sz)
	}
}

func TestGetCorruptBlob(t *testing.T) {
	s, _ := encStore(t)
	sha, _, _, _ := s.Put(bytes.NewReader([]byte("hello world")))
	p := filepath.Join(s.Root(), sha[:2], sha)
	b, _ := os.ReadFile(p)
	b[len(b)-1] ^= 1
	_ = os.WriteFile(p, b, 0o644)
	rc, err := s.Get(sha)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	if _, err := io.ReadAll(rc); !errors.Is(err, crypt.ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
}

func TestSizeMissingEncrypted(t *testing.T) {
	s, _ := encStore(t)
	if _, err := s.Size(hex.EncodeToString(make([]byte, 32))); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}

func TestStoreConvertBothWays(t *testing.T) {
	s, _ := encStore(t)
	crypt.Keys.Disable(s.Root())
	data := []byte("blob TOP-SECRET")
	sha, _, _, _ := s.Put(bytes.NewReader(data))
	var k crypt.Key
	k[0] = 1
	crypt.Keys.Unlock(s.Root(), k)

	shas, err := s.ConvertSHAs()
	if err != nil || len(shas) != 1 || shas[0] != sha {
		t.Fatalf("shas %v %v", shas, err)
	}
	if ch, err := s.Convert(sha, true); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	raw, _ := os.ReadFile(filepath.Join(s.Root(), sha[:2], sha))
	if bytes.Contains(raw, []byte("TOP-SECRET")) {
		t.Fatal("plaintext remained")
	}
	if ch, _ := s.Convert(sha, true); ch {
		t.Fatal("no-op expected")
	}
	if ch, err := s.Convert(sha, false); err != nil || !ch {
		t.Fatalf("%v %v", ch, err)
	}
	if _, err := s.Convert(hex.EncodeToString(make([]byte, 32)), true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if _, err := s.Convert("bad", true); err == nil {
		t.Fatal("bad sha must error")
	}
	crypt.Keys.Lock(s.Root())
	if _, err := s.Convert(sha, true); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("locked: %v", err)
	}
}
