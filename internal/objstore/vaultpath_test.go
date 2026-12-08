package objstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"

	"noteroot/internal/objstore"
)

func TestKeyspaceVaultPathEncodesEachSegment(t *testing.T) {
	ks, _ := objstore.NewKeyspace("s", "nb")
	cases := map[string]string{
		"a.md":           "s/nb/vault/a.md",
		"dir/sub/a.md":   "s/nb/vault/dir/sub/a.md",
		"my note.md":     "s/nb/vault/my%20note.md",
		"100%.md":        "s/nb/vault/100%25.md",
		"日本/ノート.md":      "s/nb/vault/%E6%97%A5%E6%9C%AC/%E3%83%8E%E3%83%BC%E3%83%88.md",
		"a?b#c.md":       "s/nb/vault/a%3Fb%23c.md",
		"Mixed/Case.MD":  "s/nb/vault/Mixed/Case.MD",
		"semi;colon&.md": "s/nb/vault/semi%3Bcolon&.md",
	}
	for rel, want := range cases {
		got, err := ks.VaultPath(rel)
		if err != nil {
			t.Fatalf("%q: %v", rel, err)
		}
		if got != want {
			t.Errorf("%q: got %q want %q", rel, got, want)
		}
		if err := ks.Owns(got); err != nil {
			t.Errorf("%q: %v", rel, err)
		}
	}
}

func TestKeyspaceVaultPathRefusesUnsafe(t *testing.T) {
	ks, _ := objstore.NewKeyspace("s", "nb")
	for _, rel := range []string{"", "/a.md", "a/../b.md", "./a.md", "a//b.md", "a/", "a\\b.md", "a\nb.md"} {
		if _, err := ks.VaultPath(rel); !errors.Is(err, objstore.ErrBadKey) {
			t.Errorf("%q: want ErrBadKey, got %v", rel, err)
		}
	}
}

func TestKeyspaceVaultPathIsInjective(t *testing.T) {
	ks, _ := objstore.NewKeyspace("s", "nb")
	a, _ := ks.VaultPath("a b.md")
	b, _ := ks.VaultPath("a%20b.md")
	if a == b {
		t.Fatalf("distinct notes share key %q", a)
	}
}

func TestTypedClassifiesWithoutRemoteText(t *testing.T) {
	for _, tc := range []struct {
		in   error
		want error
	}{
		{nil, nil},
		{objstore.ErrTimeout, objstore.ErrTimeout},
		{objstore.ErrAccessDenied, objstore.ErrAccessDenied},
		{context.DeadlineExceeded, objstore.ErrTimeout},
		{context.Canceled, context.Canceled},
		{errors.New("https://h/b?X-Amz-Signature=SECRET"), objstore.ErrUnavailable},
	} {
		got := objstore.Typed(tc.in)
		if tc.want == nil {
			if got != nil {
				t.Errorf("nil became %v", got)
			}
			continue
		}
		if !errors.Is(got, tc.want) {
			t.Errorf("%v: got %v want %v", tc.in, got, tc.want)
		}
	}
	if got := objstore.Typed(errors.New("SECRET")); strings.Contains(got.Error(), "SECRET") {
		t.Errorf("remote text leaked: %v", got)
	}
}
