package crypt

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"testing"
)

func testKey(t *testing.T) Key {
	t.Helper()
	var k Key
	if _, err := rand.Read(k[:]); err != nil {
		t.Fatal(err)
	}
	return k
}

func randBytes(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSealOpenRoundTripSizes(t *testing.T) {
	k := testKey(t)
	for _, n := range []int{0, 1, 100, ChunkSize - 1, ChunkSize, ChunkSize + 1, 3*ChunkSize + 7} {
		pt := randBytes(t, n)
		ct, err := Seal(k, pt)
		if err != nil {
			t.Fatalf("n=%d seal: %v", n, err)
		}
		if !IsEncrypted(ct) {
			t.Fatalf("n=%d: ciphertext lacks magic", n)
		}
		got, err := Open(k, ct)
		if err != nil {
			t.Fatalf("n=%d open: %v", n, err)
		}
		if !bytes.Equal(got, pt) {
			t.Fatalf("n=%d: round trip mismatch", n)
		}
	}
}

func TestCiphertextHasNoPlaintext(t *testing.T) {
	k := testKey(t)
	pt := bytes.Repeat([]byte("TOP-SECRET-NOTE "), 500)
	ct, err := Seal(k, pt)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("TOP-SECRET")) {
		t.Fatal("plaintext leaked into ciphertext")
	}
}

func TestSealIsRandomised(t *testing.T) {
	k := testKey(t)
	a, _ := Seal(k, []byte("same"))
	b, _ := Seal(k, []byte("same"))
	if bytes.Equal(a, b) {
		t.Fatal("two seals of same plaintext are identical")
	}
}

func TestOpenWrongKey(t *testing.T) {
	ct, _ := Seal(testKey(t), []byte("hello"))
	if _, err := Open(testKey(t), ct); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
}

func TestOpenTamper(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, randBytes(t, 2*ChunkSize+5))
	for _, idx := range []int{len(ct) - 1, headerLen + 3, len(ct) / 2} {
		bad := append([]byte(nil), ct...)
		bad[idx] ^= 0x01
		if _, err := Open(k, bad); !errors.Is(err, ErrDecrypt) {
			t.Fatalf("idx=%d: want ErrDecrypt, got %v", idx, err)
		}
	}
}

func TestOpenTruncated(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, randBytes(t, 2*ChunkSize+5))
	// Drop the final chunk exactly on a boundary: must be detected.
	chunkCT := ChunkSize + 16
	cut := ct[:headerLen+chunkCT]
	if _, err := Open(k, cut); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("boundary truncation: want ErrDecrypt, got %v", err)
	}
	if _, err := Open(k, ct[:len(ct)-3]); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("mid-chunk truncation: want ErrDecrypt, got %v", err)
	}
	if _, err := Open(k, ct[:headerLen-1]); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("short header: want ErrNotEncrypted, got %v", err)
	}
}

func TestOpenChunkReorder(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, randBytes(t, 3*ChunkSize))
	cs := ChunkSize + 16
	bad := append([]byte(nil), ct...)
	c0 := append([]byte(nil), bad[headerLen:headerLen+cs]...)
	copy(bad[headerLen:], bad[headerLen+cs:headerLen+2*cs])
	copy(bad[headerLen+cs:], c0)
	if _, err := Open(k, bad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
}

func TestOpenNotEncrypted(t *testing.T) {
	if IsEncrypted([]byte("# plain markdown")) {
		t.Fatal("plain text detected as encrypted")
	}
	if _, err := Open(testKey(t), []byte("# plain markdown, long enough to pass any header check......")); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("want ErrNotEncrypted, got %v", err)
	}
}

func TestOpenUnsupportedVersion(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, []byte("x"))
	ct[len(magic)] = 99
	if _, err := Open(k, ct); !errors.Is(err, ErrVersion) {
		t.Fatalf("want ErrVersion, got %v", err)
	}
}

func TestStreamingWriterReader(t *testing.T) {
	k := testKey(t)
	pt := randBytes(t, 5*ChunkSize+123)
	var buf bytes.Buffer
	w, err := NewWriter(&buf, k)
	if err != nil {
		t.Fatal(err)
	}
	// write in awkward pieces
	for off := 0; off < len(pt); off += 10007 {
		end := off + 10007
		if end > len(pt) {
			end = len(pt)
		}
		if _, err := w.Write(pt[off:end]); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil { // idempotent
		t.Fatal(err)
	}
	r, err := NewReader(&buf, k)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, pt) {
		t.Fatal("stream mismatch")
	}
}

func TestWriterWriteAfterClose(t *testing.T) {
	w, _ := NewWriter(io.Discard, testKey(t))
	_ = w.Close()
	if _, err := w.Write([]byte("x")); err == nil {
		t.Fatal("expected error writing after close")
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestWriterPropagatesErrors(t *testing.T) {
	if _, err := NewWriter(failWriter{}, testKey(t)); err == nil {
		t.Fatal("header write error not propagated")
	}
}

func TestPlaintextSize(t *testing.T) {
	k := testKey(t)
	for _, n := range []int{0, 1, ChunkSize, ChunkSize + 1, 4*ChunkSize + 9} {
		var buf bytes.Buffer
		w, _ := newWriter(&buf, k, Meta{}, 1) // size arithmetic is a v1 property
		_, _ = w.Write(randBytes(t, n))
		_ = w.Close()
		got, err := PlaintextSize(int64(buf.Len()))
		if err != nil || got != int64(n) {
			t.Fatalf("n=%d: got %d err %v", n, got, err)
		}
	}
	if _, err := PlaintextSize(3); err == nil {
		t.Fatal("expected error for tiny size")
	}
}

// ---- password / key derivation ----

func fastParams(t *testing.T) Params {
	t.Helper()
	p, err := NewParams()
	if err != nil {
		t.Fatal(err)
	}
	p.Time, p.MemoryKiB, p.Threads = 1, 8, 1
	return p
}

func TestSetupAndUnlock(t *testing.T) {
	p := fastParams(t)
	k, p, err := Setup([]byte("correct horse"), p)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Check) == 0 {
		t.Fatal("no key check recorded")
	}
	k2, err := p.Unlock([]byte("correct horse"))
	if err != nil {
		t.Fatalf("unlock: %v", err)
	}
	if k != k2 {
		t.Fatal("derived keys differ")
	}
	if _, err := p.Unlock([]byte("wrong")); !errors.Is(err, ErrWrongPassword) {
		t.Fatalf("want ErrWrongPassword, got %v", err)
	}
}

func TestSetupRejectsEmptyPassword(t *testing.T) {
	if _, _, err := Setup(nil, fastParams(t)); err == nil {
		t.Fatal("empty password accepted")
	}
}

func TestUnlockRejectsBadParams(t *testing.T) {
	p := Params{}
	if _, err := p.Unlock([]byte("x")); !errors.Is(err, ErrBadParams) {
		t.Fatalf("want ErrBadParams, got %v", err)
	}
	p = fastParams(t)
	p.Time = 1000
	if _, err := p.Unlock([]byte("x")); !errors.Is(err, ErrBadParams) {
		t.Fatalf("excessive cost: want ErrBadParams, got %v", err)
	}
}

func TestNewParamsDefaults(t *testing.T) {
	a, _ := NewParams()
	b, _ := NewParams()
	if len(a.Salt) != 16 || bytes.Equal(a.Salt, b.Salt) {
		t.Fatal("salt must be 16 random bytes")
	}
	if a.Time == 0 || a.MemoryKiB == 0 || a.Threads == 0 {
		t.Fatal("defaults unset")
	}
}

func TestKeyZero(t *testing.T) {
	k := testKey(t)
	k.Zero()
	if k != (Key{}) {
		t.Fatal("key not zeroed")
	}
}
