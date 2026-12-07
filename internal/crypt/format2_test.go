package crypt

import (
	"bytes"
	"errors"
	"testing"
	"time"
)

// #208: ciphertext sizes fall in buckets, so file size does not reveal the
// note's length.
func TestSealPadsToBuckets(t *testing.T) {
	k := testKey(t)
	sizeOf := func(n int) int {
		ct, err := Seal(k, randBytes(t, n))
		if err != nil {
			t.Fatal(err)
		}
		return len(ct)
	}
	if a, b := sizeOf(1), sizeOf(3000); a != b {
		t.Errorf("1 and 3000 bytes in the same bucket differ on disk: %d vs %d", a, b)
	}
	if a, b := sizeOf(5000), sizeOf(8000); a != b {
		t.Errorf("5000 and 8000 bytes differ on disk: %d vs %d", a, b)
	}
	if a, b := sizeOf(3000), sizeOf(5000); a >= b {
		t.Errorf("larger bucket not larger: %d vs %d", a, b)
	}
	// Large files round up to whole MiB.
	big := sizeOf(2<<20 + 5)
	if big < 3<<20 || big > 3<<20+4096 {
		t.Errorf("2 MiB+5 sealed to %d, want about 3 MiB", big)
	}
}

func TestRoundTripV2EdgeSizes(t *testing.T) {
	k := testKey(t)
	for _, n := range []int{0, 1, 4087, 4088, 4089, ChunkSize - 8, ChunkSize - 7, ChunkSize, ChunkSize + 1, 5*ChunkSize + 3, 1<<20 + 1} {
		pt := randBytes(t, n)
		ct, err := Seal(k, pt)
		if err != nil {
			t.Fatalf("n=%d: %v", n, err)
		}
		got, err := Open(k, ct)
		if err != nil || !bytes.Equal(got, pt) {
			t.Fatalf("n=%d: round trip failed: %v", n, err)
		}
		info, err := Inspect(bytes.NewReader(ct), int64(len(ct)), k)
		if err != nil || info.PlainSize != int64(n) {
			t.Fatalf("n=%d: Inspect = %+v, %v", n, info, err)
		}
	}
}

func TestMetaCarriesMTimeAndIsNotPlaintext(t *testing.T) {
	k := testKey(t)
	when := time.Date(2026, 3, 4, 5, 6, 7, 8, time.UTC)
	ct, err := SealMeta(k, []byte("body"), Meta{MTime: when, Path: "clients/acme/q4-layoffs.md"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(ct, []byte("layoffs")) || bytes.Contains(ct, []byte("acme")) {
		t.Fatal("path visible in ciphertext")
	}
	info, err := Inspect(bytes.NewReader(ct), int64(len(ct)), k)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Meta.MTime.Equal(when) || info.Meta.Path != "clients/acme/q4-layoffs.md" {
		t.Errorf("meta = %+v", info.Meta)
	}
}

func TestTamperedHeaderMetaIsDetected(t *testing.T) {
	k := testKey(t)
	ct, _ := SealMeta(k, []byte("body"), Meta{Path: "a.md"})
	bad := append([]byte(nil), ct...)
	bad[headerLen+2+3] ^= 1 // inside the sealed meta block
	if _, err := Open(k, bad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("tampered meta: %v", err)
	}
	if _, err := Inspect(bytes.NewReader(bad), int64(len(bad)), k); err == nil {
		t.Fatal("Inspect accepted tampered meta")
	}
}

func TestTamperedPaddingTrailerIsDetected(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, []byte("body"))
	bad := append([]byte(nil), ct[:len(ct)-1]...)
	if _, err := Open(k, bad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("truncated: %v", err)
	}
}

// Version 1 files written before this change still open and inspect.
func TestV1StillReadable(t *testing.T) {
	k := testKey(t)
	var buf bytes.Buffer
	w, err := newWriter(&buf, k, Meta{}, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("old note"))
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Open(k, buf.Bytes())
	if err != nil || string(got) != "old note" {
		t.Fatalf("v1 open: %q %v", got, err)
	}
	info, err := Inspect(bytes.NewReader(buf.Bytes()), int64(buf.Len()), k)
	if err != nil || info.PlainSize != 8 || !info.Meta.MTime.IsZero() {
		t.Fatalf("v1 inspect: %+v %v", info, err)
	}
}

func TestNormalizedTimeIsFixed(t *testing.T) {
	if NormalizedTime.Unix() != 0 && NormalizedTime.IsZero() {
		t.Fatal("NormalizedTime unusable")
	}
}

// v2Header is the header length of a file sealed with empty metadata.
const v2Header = headerLen + 2 + metaUnit + tagLen
