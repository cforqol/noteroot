package crypt

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestMetaPathTooLongIsRefused(t *testing.T) {
	k := testKey(t)
	if _, err := SealMeta(k, nil, Meta{Path: string(bytes.Repeat([]byte("a"), maxPathLen+1))}); !errors.Is(err, ErrMeta) {
		t.Fatalf("got %v", err)
	}
	if _, err := SealMeta(k, nil, Meta{Path: string(bytes.Repeat([]byte("a"), maxPathLen))}); err != nil {
		t.Fatalf("max path: %v", err)
	}
}

func TestDecodeMetaRejectsGarbage(t *testing.T) {
	if _, err := decodeMeta([]byte{1, 2}); !errors.Is(err, ErrMeta) {
		t.Fatal("short meta accepted")
	}
	b := make([]byte, 20)
	b[9] = 200 // path length beyond the block
	if _, err := decodeMeta(b); !errors.Is(err, ErrMeta) {
		t.Fatal("overlong path length accepted")
	}
}

func TestInspectRejectsPlainAndShortInput(t *testing.T) {
	k := testKey(t)
	plain := []byte("just a note")
	if _, err := Inspect(bytes.NewReader(plain), int64(len(plain)), k); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("plain: %v", err)
	}
	ct, _ := Seal(k, []byte("x"))
	cut := ct[:v2Header+5]
	if _, err := Inspect(bytes.NewReader(cut), int64(len(cut)), k); err == nil {
		t.Fatal("truncated file inspected")
	}
	if _, err := Inspect(bytes.NewReader(ct), int64(len(ct)), testKey(t)); err == nil {
		t.Fatal("wrong key inspected")
	}
}

func TestWrongVersionAndMetaLength(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, []byte("x"))
	bad := append([]byte(nil), ct...)
	bad[len(magic)] = 9
	if _, err := Open(k, bad); !errors.Is(err, ErrVersion) {
		t.Fatalf("version: %v", err)
	}
	bad = append([]byte(nil), ct...)
	bad[headerLen], bad[headerLen+1] = 0, 1 // metaLen below the minimum
	if _, err := Open(k, bad); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("meta length: %v", err)
	}
}

// The reader never hands padding to the caller, however large the file.
func TestLargeFileStreamsWithoutPadding(t *testing.T) {
	k := testKey(t)
	pt := randBytes(t, 3<<20+17)
	var buf bytes.Buffer
	w, _ := NewWriter(&buf, k)
	_, _ = w.Write(pt)
	_ = w.Close()
	r, err := NewReader(&buf, k)
	if err != nil {
		t.Fatal(err)
	}
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, pt) {
		t.Fatalf("stream: %v (len %d want %d)", err, len(got), len(pt))
	}
}
