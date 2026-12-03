package crypt

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

type limitWriter struct{ left int }

func (l *limitWriter) Write(p []byte) (int, error) {
	if len(p) > l.left {
		return 0, errors.New("disk full")
	}
	l.left -= len(p)
	return len(p), nil
}

func TestWriterMidStreamErrorSticks(t *testing.T) {
	k := testKey(t)
	w, err := NewWriter(&limitWriter{left: headerLen + 10}, k)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Write(make([]byte, 3*ChunkSize))
	if err == nil {
		t.Fatal("expected write error")
	}
	if _, err2 := w.Write([]byte("x")); err2 == nil {
		t.Fatal("error must be sticky")
	}
	if err3 := w.Close(); err3 == nil {
		t.Fatal("close must report earlier error")
	}
}

func TestWriterCloseFlushError(t *testing.T) {
	w, err := NewWriter(&limitWriter{left: headerLen}, testKey(t))
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("abc"))
	if err := w.Close(); err == nil {
		t.Fatal("expected flush error on close")
	}
	if err := w.Close(); err == nil {
		t.Fatal("second close must return same error")
	}
}

type errReader struct{ n int }

func (e *errReader) Read(p []byte) (int, error) {
	if e.n <= 0 {
		return 0, errors.New("io broke")
	}
	k := copy(p, make([]byte, min(len(p), e.n)))
	e.n -= k
	return k, nil
}

func TestReaderUnderlyingError(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, []byte("hello"))
	r, err := NewReader(io.MultiReader(bytes.NewReader(ct[:headerLen]), &errReader{n: 0}), k)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadAll(r); err == nil || errors.Is(err, ErrDecrypt) {
		t.Fatalf("want raw io error, got %v", err)
	}
}

func TestReaderEmptyBodyIsDecryptError(t *testing.T) {
	k := testKey(t)
	ct, _ := Seal(k, []byte("hello"))
	r, _ := NewReader(bytes.NewReader(ct[:headerLen]), k)
	if _, err := io.ReadAll(r); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("want ErrDecrypt, got %v", err)
	}
	// error is sticky
	if _, err := r.Read(make([]byte, 1)); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("want sticky ErrDecrypt, got %v", err)
	}
}

func TestReaderSmallReads(t *testing.T) {
	k := testKey(t)
	pt := randBytes(t, ChunkSize+50)
	ct, _ := Seal(k, pt)
	r, _ := NewReader(bytes.NewReader(ct), k)
	var got []byte
	b := make([]byte, 7)
	for {
		n, err := r.Read(b)
		got = append(got, b[:n]...)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if !bytes.Equal(got, pt) {
		t.Fatal("mismatch")
	}
}

func TestNewReaderWrongBadHeader(t *testing.T) {
	if _, err := NewReader(bytes.NewReader([]byte("not encrypted at all, plain text here")), testKey(t)); !errors.Is(err, ErrNotEncrypted) {
		t.Fatalf("got %v", err)
	}
}

func TestPlaintextSizeCorrupt(t *testing.T) {
	// body remainder smaller than a tag
	if _, err := PlaintextSize(int64(headerLen + ChunkSize + tagLen + 3)); !errors.Is(err, ErrDecrypt) {
		t.Fatalf("got %v", err)
	}
}

func TestSetupBadParams(t *testing.T) {
	if _, _, err := Setup([]byte("longenough"), Params{}); !errors.Is(err, ErrBadParams) {
		t.Fatalf("got %v", err)
	}
	if _, _, err := Setup([]byte("short"), fastParams(t)); !errors.Is(err, ErrPasswordTooShort) {
		t.Fatalf("got %v", err)
	}
}
