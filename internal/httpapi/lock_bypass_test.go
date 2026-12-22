package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// #372 (SEC-14..17): the routes that bypassed content locks. The matrices in
// this family of files run every route over the three lock kinds, each case on
// a fresh client, in the way canonpath_test.go does for the read routes.

const (
	bypassSecret = "BYPASSSECRETBODY"
	secretA      = bypassSecret + "-A" // a/secret.md
	secretF      = bypassSecret + "-F" // f/secret.md
	secretD      = bypassSecret + "-D" // f/inner/deep.md
)

func bypassFiles() map[string]string {
	return map[string]string{
		"a/secret.md":     "---\ntitle: S\ntags: [sectag]\n---\n" + secretA + "\n",
		"a/open.md":       "---\ntitle: O\ntags: [opentag]\n---\nopen text\n",
		"f/secret.md":     "---\ntitle: F\ntags: [sectag, foldertag]\n---\n" + secretF + "\n",
		"f/inner/deep.md": "---\ntitle: D\n---\n" + secretD + "\n",
		"g/plain.md":      "plain text\n",
		"top.md":          "---\ntitle: T\ntags: [opentag]\n---\ntop text\n",
	}
}

// bypassLock is one kind of lock and what it covers in bypassFiles.
type bypassLock struct {
	name, path, kind string
	// covered is an existing note behind the lock, fresh a path that does not
	// exist yet inside it ("" when the lock covers no room for a new note).
	covered, fresh string
}

var bypassLocks = []bypassLock{
	{"note", "a/secret.md", "note", "a/secret.md", ""},
	{"folder", "f", "folder", "f/secret.md", "f/inner/new.md"},
	{"notebook", "", "notebook", "a/secret.md", "g/new.md"},
}

const bypassPW = "pw12"

func newBypassClient(t *testing.T) *lockClient {
	t.Helper()
	return newCanonClient(t, bypassFiles())
}

func (l bypassLock) set(t *testing.T, c *lockClient) {
	t.Helper()
	if rec := c.setLock(l.path, l.kind, bypassPW); rec.Code != http.StatusOK {
		t.Fatalf("set %s lock = %d %s", l.name, rec.Code, rec.Body)
	}
}

var csrfHdr = map[string]string{"Origin": "http://example.com"}

func hdrWith(extra map[string]string) map[string]string {
	out := map[string]string{"Origin": "http://example.com"}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func (c *lockClient) vaultFile(rel string) (string, bool) {
	c.t.Helper()
	nb, _ := c.srv.reg.Get("work")
	b, err := os.ReadFile(filepath.Join(nb.Layout.Vault(), filepath.FromSlash(rel)))
	if err != nil {
		return "", false
	}
	return string(b), true
}

// assertUntouched fails when any file of bypassFiles changed or went away, or a
// path in absent exists.
func (c *lockClient) assertUntouched(absent ...string) {
	c.t.Helper()
	c.assertUntouchedExcept("", absent...)
}

// assertUntouchedExcept is assertUntouched for a vault that lost the note
// except on purpose (it sits in the trash).
func (c *lockClient) assertUntouchedExcept(except string, absent ...string) {
	c.t.Helper()
	for rel, want := range bypassFiles() {
		if rel == except {
			continue
		}
		got, ok := c.vaultFile(rel)
		if !ok || got != want {
			c.t.Errorf("%s changed or went away: %v %q", rel, ok, got)
		}
	}
	for _, rel := range absent {
		if _, ok := c.vaultFile(rel); ok {
			c.t.Errorf("%s exists but must not", rel)
		}
	}
}

// getJSON GETs target, waiting out a 202 (index still building).
func (c *lockClient) getJSON(target string, hdr map[string]string, out any) *httptest.ResponseRecorder {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rec := c.do(http.MethodGet, target, "", hdr)
		if rec.Code != http.StatusAccepted || time.Now().After(deadline) {
			if out != nil && rec.Code == http.StatusOK {
				if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
					c.t.Fatalf("decode %s: %v: %s", target, err, rec.Body)
				}
			}
			return rec
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// spellings of the note dir/file that the vault reads as the same file.
func spellingsOf(dir, file string) []string {
	p := dir + "/" + file
	return []string{
		p,
		"./" + p,
		dir + "//" + file,
		dir + "/x/../" + file,
		strings.ReplaceAll(p, "/", `\`),
		" " + p,
	}
}

// spellingsOfDir spells a folder operand in every way the vault reads as it.
func spellingsOfDir(d string) []string {
	return []string{d, d + "/", "./" + d, d + "//", "x/../" + d, strings.ReplaceAll(d, "/", `\`), " " + d}
}
