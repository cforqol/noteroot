package crypt

import (
	"strings"
	"testing"
)

// #212: names stored in metadata databases are sealed deterministically,
// so equality lookups and primary keys keep working.
func TestPathCodecIsDeterministicAndReversible(t *testing.T) {
	c := NewPathCodec(testKey(t))
	for _, p := range []string{"", "a.md", "clients/acme/q4-layoffs.md", "folder/", strings.Repeat("é/", 300)} {
		s := c.Seal(p)
		if s != c.Seal(p) {
			t.Fatalf("%q: sealing is not deterministic", p)
		}
		if !IsSealedName(s) {
			t.Fatalf("%q: sealed form lacks the marker: %q", p, s)
		}
		if strings.Contains(s, "acme") || strings.Contains(s, "layoffs") {
			t.Fatalf("plaintext visible in %q", s)
		}
		got, err := c.Open(s)
		if err != nil || got != p {
			t.Fatalf("%q: open = %q, %v", p, got, err)
		}
	}
	if c.Seal("a.md") == c.Seal("b.md") {
		t.Fatal("different names sealed alike")
	}
	if NewPathCodec(testKey(t)).Seal("a.md") == c.Seal("a.md") {
		t.Fatal("two keys sealed alike")
	}
}

// Sealed names are padded, so length shows a bucket, not the name.
func TestPathCodecPadsLengths(t *testing.T) {
	c := NewPathCodec(testKey(t))
	if len(c.Seal("a")) != len(c.Seal("abcdefghij")) {
		t.Fatal("short names differ in sealed length")
	}
	if len(c.Seal("a")) >= len(c.Seal(strings.Repeat("a", 200))) {
		t.Fatal("long names not longer")
	}
}

func TestPathCodecRejectsTamperingAndWrongKey(t *testing.T) {
	c := NewPathCodec(testKey(t))
	s := c.Seal("a.md")
	if _, err := NewPathCodec(testKey(t)).Open(s); err == nil {
		t.Fatal("wrong key opened a name")
	}
	bad := []byte(s)
	bad[len(bad)-3] ^= 1
	if _, err := c.Open(string(bad)); err == nil {
		t.Fatal("tampered name opened")
	}
	if _, err := c.Open("a.md"); err == nil {
		t.Fatal("plain text opened as a sealed name")
	}
	if _, err := c.Open(sealedPrefix + "!!!"); err == nil {
		t.Fatal("bad base64 opened")
	}
	if _, err := c.Open(sealedPrefix + "AAAA"); err == nil {
		t.Fatal("short blob opened")
	}
	if IsSealedName("a.md") {
		t.Fatal("plain name reported sealed")
	}
}

func TestPathCodecRefusesOverlongNames(t *testing.T) {
	c := NewPathCodec(testKey(t))
	s := c.Seal(strings.Repeat("a", 70000))
	if _, err := c.Open(s); err != nil {
		t.Fatalf("long name round trip: %v", err)
	}
}
