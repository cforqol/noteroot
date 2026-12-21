package resources

import (
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestEscapeKey_escapesEverythingButUnreservedAndSlash(t *testing.T) {
	cases := map[string]string{
		"a/b-c_d.e~f":       "a/b-c_d.e~f",
		"my%20note.md":      "my%2520note.md",
		"sp ace":            "sp%20ace",
		"a+b#c?d":           "a%2Bb%23c%3Fd",
		"ü/é":               "%C3%BC/%C3%A9",
		"(x)!*'$&,;=:@":     "%28x%29%21%2A%27%24%26%2C%3B%3D%3A%40",
		"p/q%2Fr":           "p/q%252Fr",
		"\"<>[]{}|^`":       "%22%3C%3E%5B%5D%7B%7D%7C%5E%60",
		"vault/sub%20dir/n": "vault/sub%2520dir/n",
	}
	for in, want := range cases {
		if got := escapeKey(in); got != want {
			t.Errorf("escapeKey(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestObjectURL_keyIsStoredUnderItsExactNameInBothAddressingStyles(t *testing.T) {
	const key = "id/work/vault/sub%20dir/my%20note é+#?.md"
	for _, pathStyle := range []bool{true, false} {
		c := testS3Config()
		c.PathStyle = pathStyle
		s, err := NewS3Store(c)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := s.objectURL(key)
		if err != nil {
			t.Fatal(err)
		}
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if u.Fragment != "" || u.RawQuery != "" {
			t.Errorf("pathStyle=%v: # or ? leaked out of the path: %q", pathStyle, raw)
		}
		prefix := "/"
		if pathStyle {
			prefix = "/" + c.Bucket + "/"
		} else if !strings.HasPrefix(u.Host, c.Bucket+".") {
			t.Errorf("host %q", u.Host)
		}
		// what a server stores: the path decoded exactly once
		if got := strings.TrimPrefix(u.Path, prefix); got != key {
			t.Errorf("pathStyle=%v: server would store %q, want %q", pathStyle, got, key)
		}
		// presigning signs the very path that is sent
		signed, err := s.presignFull("GET", key, time.Minute, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		su, _ := url.Parse(signed)
		if su.EscapedPath() != u.EscapedPath() {
			t.Errorf("signed path %q != request path %q", su.EscapedPath(), u.EscapedPath())
		}
	}
}
