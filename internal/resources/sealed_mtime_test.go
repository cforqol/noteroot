package resources

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"noteroot/internal/crypt"
)

// plantBlob stores a sealed blob whose sealed upload time is `age` ago and
// whose disk mtime is normalized, as an encrypted notebook has it.
func plantBlob(t *testing.T, s *LocalStore, k crypt.Key, sha string, age time.Duration) string {
	t.Helper()
	ct, err := crypt.SealMeta(k, []byte("blob "+sha), crypt.Meta{MTime: time.Now().Add(-age)})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(s.Root(), sha[:2], sha)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, ct, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, crypt.NormalizedTime, crypt.NormalizedTime); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	shaOld = "aa00000000000000000000000000000000000000000000000000000000000001"
	shaNew = "bb00000000000000000000000000000000000000000000000000000000000002"
)

// #216: an encrypted blob's disk mtime shows nothing; the upload time is
// sealed in its header, and the GC reads it from there.
func TestEncryptedPutNormalizesTheDiskMTime(t *testing.T) {
	s, _ := encStore(t)
	sha, _, _, err := s.Put(bytes.NewReader([]byte("attachment")))
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(s.Root(), sha[:2], sha))
	if err != nil || !fi.ModTime().Equal(crypt.NormalizedTime) {
		t.Fatalf("disk mtime = %v (%v)", fi.ModTime(), err)
	}
	// Reading and a dedup re-upload leave the disk mtime alone too.
	rc, _ := s.Get(sha)
	_ = rc.Close()
	_, _, _, _ = s.Put(bytes.NewReader([]byte("attachment")))
	fi, _ = os.Stat(filepath.Join(s.Root(), sha[:2], sha))
	if !fi.ModTime().Equal(crypt.NormalizedTime) {
		t.Fatalf("a read or a dedup hit rewrote the disk mtime: %v", fi.ModTime())
	}
}

func TestGCUsesTheSealedUploadTime(t *testing.T) {
	s, k := encStore(t)
	old := plantBlob(t, s, k, shaOld, 72*time.Hour)
	fresh := plantBlob(t, s, k, shaNew, time.Minute)
	n, err := s.GC(24*time.Hour, map[string]bool{})
	if err != nil || n != 1 {
		t.Fatalf("GC = %d %v", n, err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Fatal("an old unreferenced blob survived")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a fresh blob was swept although its disk mtime is the epoch")
	}
}

func TestGCNeverDeletesWhatItCannotDate(t *testing.T) {
	s, k := encStore(t)
	old := plantBlob(t, s, k, shaOld, 72*time.Hour)
	crypt.Keys.Lock(s.Root())
	if n, err := s.GC(time.Hour, map[string]bool{}); err != nil || n != 0 {
		t.Fatalf("GC on a locked store = %d %v", n, err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("a locked store lost a blob")
	}
	// Unlocked again, a blob whose header cannot be read is kept too.
	crypt.Keys.Unlock(s.Root(), k)
	bad := filepath.Join(s.Root(), shaNew[:2], shaNew)
	_ = os.MkdirAll(filepath.Dir(bad), 0o755)
	_ = os.WriteFile(bad, []byte("NRENC\x00garbage"), 0o644)
	_ = os.Chtimes(bad, crypt.NormalizedTime, crypt.NormalizedTime)
	if _, err := s.GC(time.Hour, map[string]bool{shaOld: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bad); err != nil {
		t.Fatal("an unreadable blob was deleted")
	}
}

func TestReferencedBlobsSurviveTheSealedGC(t *testing.T) {
	s, k := encStore(t)
	p := plantBlob(t, s, k, shaOld, 72*time.Hour)
	if n, _ := s.GC(time.Hour, map[string]bool{shaOld: true}); n != 0 {
		t.Fatalf("a referenced blob was swept (%d)", n)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
}

// A dedup hit on an old unreferenced blob starts its grace again, in memory,
// without touching the disk.
func TestTouchProtectsAnEncryptedBlobFromTheNextSweep(t *testing.T) {
	s, k := encStore(t)
	p := plantBlob(t, s, k, shaOld, 72*time.Hour)
	s.Touch(shaOld)
	fi, _ := os.Stat(p)
	if !fi.ModTime().Equal(crypt.NormalizedTime) {
		t.Fatalf("Touch wrote the disk mtime: %v", fi.ModTime())
	}
	if n, _ := s.GC(24*time.Hour, map[string]bool{}); n != 0 {
		t.Fatalf("a blob in use was swept (%d)", n)
	}
}

// Plain notebooks keep the old behaviour: the disk mtime is the age.
func TestPlainStoreStillAgesByDiskMTime(t *testing.T) {
	s, err := NewLocalStore(filepath.Join(t.TempDir(), "resources"))
	if err != nil {
		t.Fatal(err)
	}
	sha, _, _, _ := s.Put(bytes.NewReader([]byte("plain blob")))
	p := filepath.Join(s.Root(), sha[:2], sha)
	old := time.Now().Add(-72 * time.Hour)
	_ = os.Chtimes(p, old, old)
	if n, _ := s.GC(24*time.Hour, map[string]bool{}); n != 1 {
		t.Fatalf("GC = %d", n)
	}
}
