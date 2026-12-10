package resources

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/crypt"
)

func TestGetBlobWithUnsupportedVersion(t *testing.T) {
	s, _ := encStore(t)
	sha, _, _, _ := s.Put(bytes.NewReader([]byte("hello")))
	p := filepath.Join(s.Root(), sha[:2], sha)
	b, _ := os.ReadFile(p)
	b[len("NRENC\x00")] = 99 // version byte
	_ = os.WriteFile(p, b, 0o644)
	if _, err := s.Get(sha); !errors.Is(err, crypt.ErrVersion) {
		t.Fatalf("want ErrVersion, got %v", err)
	}
}

func TestPutWhileLockedLeavesNoTempFile(t *testing.T) {
	s, _ := encStore(t)
	crypt.Keys.Lock(s.Root())
	if _, _, _, err := s.Put(bytes.NewReader([]byte("x"))); !errors.Is(err, crypt.ErrLocked) {
		t.Fatalf("got %v", err)
	}
	ents, _ := os.ReadDir(s.Root())
	if len(ents) != 0 {
		t.Fatalf("temp files left behind: %v", ents)
	}
}

func TestEncryptedPutPropagatesReaderError(t *testing.T) {
	s, _ := encStore(t)
	if _, _, _, err := s.Put(&failingReader{}); err == nil {
		t.Fatal("reader error must surface")
	}
	ents, _ := os.ReadDir(s.Root())
	if len(ents) != 0 {
		t.Fatalf("temp files left behind: %v", ents)
	}
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("network reset") }
