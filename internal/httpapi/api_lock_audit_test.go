package httpapi

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
)

const lockedSecret = "TOPSECRETBODY-91"

var bearerRouteRE = regexp.MustCompile(`mux\.Handle\("([A-Z]+) (/api/v1/n/\{slug\}[^"]*)", s\.bearer\("(\w+)", "(\w+)"`)

// bearerRoutes parses the token API out of server.go.
func bearerRoutes(t *testing.T) (patterns [][2]string, scopes map[string]bool) {
	t.Helper()
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	scopes = map[string]bool{}
	for _, m := range bearerRouteRE.FindAllStringSubmatch(string(src), -1) {
		patterns = append(patterns, [2]string{m[1], m[2]})
		scopes[m[3]+":"+m[4]] = true
	}
	if len(patterns) < 25 {
		t.Fatalf("parsed only %d bearer routes; the pattern is stale", len(patterns))
	}
	return patterns, scopes
}

// plainText returns what a client could read out of body, unpacking a
// gzip'd tar (the export formats) so a compressed leak is still seen.
func plainText(body []byte) string {
	out := string(body)
	if gz, err := gzip.NewReader(bytes.NewReader(body)); err == nil {
		raw, _ := io.ReadAll(gz)
		out += string(raw)
		tr := tar.NewReader(bytes.NewReader(raw))
		for {
			if _, err := tr.Next(); err != nil {
				break
			}
			b, _ := io.ReadAll(tr)
			out += string(b)
		}
	}
	return out
}

// #91: a service holding a token with every scope still cannot read
// through a content lock. There is no way to unlock over the token API,
// so every route must answer 423 or leave the locked text out. The lock is
// set at each level, not only on the notebook (#372): a note lock and a
// folder lock must hold on the whole-notebook routes too.
func TestAPI_tokenCannotReadThroughAContentLock(t *testing.T) {
	secret := "# s\n\n" + lockedSecret + "\n"
	cases := []struct {
		name, lockPath, kind, secretPath string
		files                            map[string]string
	}{
		{"notebook", "", "notebook", "secret.md", map[string]string{"secret.md": secret, "open.md": "open\n"}},
		{"note", "secret.md", "note", "secret.md", map[string]string{"secret.md": secret, "open.md": "open\n"}},
		{"folder", "d", "folder", "d/secret.md", map[string]string{"d/secret.md": secret, "open.md": "open\n"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { tokenAuditCase(t, tc.files, tc.lockPath, tc.kind, tc.secretPath) })
	}
}

func tokenAuditCase(t *testing.T, files map[string]string, lockPath, kind, secretPath string) {
	c := newLockClient(t, files)
	if rec := c.setLock(lockPath, kind, "opensesame"); rec.Code != http.StatusOK {
		t.Fatalf("lock = %d %s", rec.Code, rec.Body)
	}
	patterns, scopes := bearerRoutes(t)
	var all []string
	for s := range scopes {
		all = append(all, s)
	}
	tok := issueToken(t, c.srv, `{"name":"svc","scopes":"`+strings.Join(all, " ")+`"}`)
	bearer := map[string]string{"Authorization": "Bearer " + tok.Token}
	sha := strings.Repeat("a", 64)

	for _, p := range patterns {
		method, path := p[0], p[1]
		path = strings.NewReplacer("{slug}", "work", "{sha}", sha, "{id}", "deadbeef").Replace(path)
		target := path + "?path=" + secretPath + "&name=secret.md&q=" + lockedSecret
		body := ""
		if method == http.MethodPut {
			body = "overwrite attempt\n"
		}
		if method == http.MethodPatch {
			body = `{"from":"` + secretPath + `","to":"moved.md"}`
		}
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		for k, v := range bearer {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		c.srv.http.Handler.ServeHTTP(rec, req)

		if strings.Contains(plainText(rec.Body.Bytes()), lockedSecret) {
			t.Errorf("%s %s (%d) leaks locked text", method, p[1], rec.Code)
		}
		if (method == http.MethodPut || method == http.MethodDelete || method == http.MethodPatch) &&
			strings.HasSuffix(p[1], "/note") && rec.Code != http.StatusLocked {
			t.Errorf("%s %s on a locked note = %d, want 423", method, p[1], rec.Code)
		}
	}
	// The locked note is untouched by the write attempts.
	if got := c.srv.mustRead(t, "work", secretPath); !strings.Contains(got, lockedSecret) {
		t.Errorf("locked note was modified through the token API: %q", got)
	}
}

func (s *Server) mustRead(t *testing.T, slug, rel string) string {
	t.Helper()
	nb, ok := s.reg.Get(slug)
	if !ok {
		t.Fatal("no notebook")
	}
	b, err := os.ReadFile(nb.Layout.Vault() + "/" + rel)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// docs/api.md lists every token route with its scope, so a new bearer
// route cannot ship undocumented.
func TestAPIDocs_listEveryBearerRoute(t *testing.T) {
	doc, err := os.ReadFile("../../docs/api.md")
	if err != nil {
		t.Fatal(err)
	}
	patterns, _ := bearerRoutes(t)
	src, _ := os.ReadFile("server.go")
	for _, m := range bearerRouteRE.FindAllStringSubmatch(string(src), -1) {
		row := "| `" + m[1] + "` | `" + m[2] + "` | `" + m[3] + ":" + m[4] + "` |"
		if !strings.Contains(string(doc), row) {
			t.Errorf("docs/api.md lacks %s", row)
		}
	}
	_ = patterns
}
