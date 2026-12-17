package crypt

import (
	"bytes"
	"io"
	"testing"
	"time"
)

type countReader struct {
	r io.Reader
	n int
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

func TestReadMetaReadsOnlyTheHeader(t *testing.T) {
	var k Key
	k[0] = 7
	mt := time.Unix(1700000000, 0)
	ct, err := SealMeta(k, bytes.Repeat([]byte("x"), 3<<20), Meta{Path: "a/b.md", MTime: mt})
	if err != nil {
		t.Fatal(err)
	}
	cr := &countReader{r: bytes.NewReader(ct)}
	m, err := ReadMeta(cr, k)
	if err != nil || m.Path != "a/b.md" || !m.MTime.Equal(mt) {
		t.Fatalf("meta %+v %v", m, err)
	}
	if cr.n > MaxHeaderLen || cr.n > 1024 {
		t.Fatalf("read %d bytes of %d, header bound %d", cr.n, len(ct), MaxHeaderLen)
	}
}

func TestReadMetaRefusesWhatIsNotAnAuthenticHeader(t *testing.T) {
	var k, other Key
	k[0], other[0] = 1, 2
	ct, err := SealMeta(k, []byte("body"), Meta{Path: "a.md"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReadMeta(bytes.NewReader(ct), other); err == nil {
		t.Fatal("wrong key accepted")
	}
	if _, err := ReadMeta(bytes.NewReader([]byte("plain text")), k); err == nil {
		t.Fatal("plaintext accepted")
	}
	if _, err := ReadMeta(bytes.NewReader(ct[:20]), k); err == nil {
		t.Fatal("truncated header accepted")
	}
}

func TestReadMetaOfALongestPathReadsNoMoreThanTheHeaderBound(t *testing.T) {
	var k Key
	k[0] = 9
	long := string(bytes.Repeat([]byte("a"), maxPathLen))
	ct, err := SealMeta(k, bytes.Repeat([]byte("x"), 1<<20), Meta{Path: long})
	if err != nil {
		t.Fatal(err)
	}
	cr := &countReader{r: bytes.NewReader(ct)}
	m, err := ReadMeta(cr, k)
	if err != nil || m.Path != long {
		t.Fatalf("path of %d bytes: %v", len(m.Path), err)
	}
	if cr.n > MaxHeaderLen {
		t.Fatalf("read %d bytes, header bound %d", cr.n, MaxHeaderLen)
	}
}

func TestReadMetaOfAVersion1FileHasNoMeta(t *testing.T) {
	var k Key
	k[0] = 3
	ct, err := Seal(k, []byte("old format body"))
	if err != nil {
		t.Fatal(err)
	}
	m, err := ReadMeta(bytes.NewReader(ct), k)
	if err != nil || m.Path != "" {
		t.Fatalf("meta %+v %v", m, err)
	}
}
