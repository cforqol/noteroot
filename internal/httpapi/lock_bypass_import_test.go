package httpapi

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// SEC-14: notebook import and the foreign archive import decide every entry on
// the canonical path, dry run included, and answer the same for identical and
// for different content.

type impEntry struct {
	Path, Status, Message, SHA string
}

func entriesOf(t *testing.T, rec *httptest.ResponseRecorder) []impEntry {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	var out struct{ Entries []impEntry }
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out.Entries
}

func (c *lockClient) importDirect(archive []byte, dry bool) *httptest.ResponseRecorder {
	u := "/n/work/import"
	if dry {
		u += "?dry_run=true"
	}
	return c.do(http.MethodPost, u, string(archive), hdrWith(map[string]string{"Content-Type": "application/gzip"}))
}

func (c *lockClient) importJob(archive []byte, dry bool) *httptest.ResponseRecorder {
	c.t.Helper()
	rec := c.do(http.MethodPost, "/n/work/import/jobs", "", csrfHdr)
	var job struct{ ID string }
	if rec.Code != http.StatusCreated || json.Unmarshal(rec.Body.Bytes(), &job) != nil {
		c.t.Fatalf("create job = %d %s", rec.Code, rec.Body)
	}
	rec = c.do(http.MethodPatch, "/n/work/import/jobs/"+job.ID, string(archive),
		hdrWith(map[string]string{"Content-Type": "application/octet-stream", "X-Noteroot-Offset": "0"}))
	if rec.Code >= 300 {
		c.t.Fatalf("append = %d %s", rec.Code, rec.Body)
	}
	u := "/n/work/import/jobs/" + job.ID + "/complete"
	if dry {
		u += "?dry_run=true"
	}
	return c.do(http.MethodPost, u, "", csrfHdr)
}

func TestLockBypass_importMatrix(t *testing.T) {
	routes := map[string]func(*lockClient, []byte, bool) *httptest.ResponseRecorder{
		"import":     (*lockClient).importDirect,
		"import-job": (*lockClient).importJob,
	}
	for _, l := range bypassLocks {
		for rname, route := range routes {
			for _, dry := range []bool{true, false} {
				for _, identical := range []bool{true, false} {
					t.Run(strings.Join([]string{l.name, rname, map[bool]string{true: "dry", false: "apply"}[dry], map[bool]string{true: "same", false: "diff"}[identical]}, "/"), func(t *testing.T) {
						c := newBypassClient(t)
						l.set(t, c)
						content := "OVERWRITTEN\n"
						if identical {
							content = bypassFiles()[l.covered]
						}
						names := []string{}
						files := map[string]string{"g/plain.md": "plain changed\n"}
						dir, file := l.covered[:strings.LastIndex(l.covered, "/")], l.covered[strings.LastIndex(l.covered, "/")+1:]
						for _, sp := range spellingsOf(dir, file) {
							names = append(names, sp)
							files[sp] = content
						}
						if l.fresh != "" {
							names = append(names, l.fresh)
							files[l.fresh] = "NEW\n"
						}
						names = append(names, "g/plain.md")
						got := entriesOf(t, route(c, buildTarGzOrdered(t, names, files), dry))
						if len(got) != len(names) {
							t.Fatalf("entries = %d, want %d: %+v", len(got), len(names), got)
						}
						for i, e := range got {
							if names[i] == "g/plain.md" {
								if l.name != "notebook" && e.Status != "updated" {
									t.Errorf("unlocked entry = %+v, want updated", e)
								}
								if l.name == "notebook" && e.Status != "error" {
									t.Errorf("entry under a notebook lock = %+v", e)
								}
								continue
							}
							// the same refusal whether or not the content differs
							if e.Status != "error" || !strings.Contains(e.Message, "locked") {
								t.Errorf("%q = %+v, want a locked error", names[i], e)
							}
						}
						if dry || l.name == "notebook" {
							c.assertUntouched(l.fresh)
						} else {
							got, _ := c.vaultFile("g/plain.md")
							if got != "plain changed\n" {
								t.Errorf("the unlocked entry was not applied: %q", got)
							}
							rest := bypassFiles()
							delete(rest, "g/plain.md")
							for rel, want := range rest {
								if g, ok := c.vaultFile(rel); !ok || g != want {
									t.Errorf("%s changed: %q", rel, g)
								}
							}
							if _, ok := c.vaultFile(l.fresh); l.fresh != "" && ok {
								t.Errorf("%s was created", l.fresh)
							}
						}
					})
				}
			}
		}
	}
}

// Once the session holds the lock, the import is the user's own and applies.
func TestLockBypass_importAppliesWhenTheSessionHoldsTheLock(t *testing.T) {
	for _, l := range bypassLocks {
		t.Run(l.name, func(t *testing.T) {
			c := newBypassClient(t)
			l.set(t, c)
			if rec := c.unlock(l.path, bypassPW); rec.Code != http.StatusOK {
				t.Fatal(rec.Code)
			}
			got := entriesOf(t, c.importDirect(buildTarGz(t, map[string]string{l.covered: "MINE\n"}), false))
			if len(got) != 1 || got[0].Status != "updated" {
				t.Fatalf("entries = %+v", got)
			}
			if b, _ := c.vaultFile(l.covered); b != "MINE\n" {
				t.Errorf("not applied: %q", b)
			}
		})
	}
}

// A closed lock keeps the bundled git history out of the notebook: grafting it
// would rewrite what the locked notes' history says.
func TestLockBypass_importIgnoresTheHistoryBundleWhileALockIsClosed(t *testing.T) {
	c := newBypassClient(t)
	nb, _ := c.srv.reg.Get("work")
	makeCommit(t, nb.Layout.Vault(), "initial")
	rec := c.do(http.MethodGet, "/n/work/export", "", nil)
	if _, ok := tarMembers(t, rec.Body.Bytes())["history.bundle"]; !ok {
		t.Fatal("setup: the export has no bundle")
	}
	c2 := newBypassClient(t)
	bypassLocks[0].set(t, c2)
	res := c2.importDirect(rec.Body.Bytes(), false)
	if res.Code != http.StatusOK {
		t.Fatalf("import = %d %s", res.Code, res.Body)
	}
	if !strings.Contains(res.Body.String(), `"historySkipped":true`) {
		t.Errorf("the response does not say the history was left out: %s", res.Body)
	}
}

func TestLockBypass_foreignArchiveImportMatrix(t *testing.T) {
	type tc struct {
		l      bypassLock
		member string
		dests  []string
	}
	cases := []tc{
		{bypassLocks[0], "secret.md", spellingsOfDir("a")},
		{bypassLocks[1], "new.md", spellingsOfDir("f/inner")},
		{bypassLocks[1], "secret.md", spellingsOfDir("f")},
		{bypassLocks[2], "new.md", spellingsOfDir("g")},
	}
	for _, k := range cases {
		for _, dry := range []bool{true, false} {
			for i, dest := range k.dests {
				name := strings.Join([]string{k.l.name, k.member, k.dests[0], strconv.Itoa(i), map[bool]string{true: "dry", false: "apply"}[dry]}, "/")
				t.Run(name, func(t *testing.T) {
					c := newBypassClient(t)
					k.l.set(t, c)
					q := "?dest=" + strings.ReplaceAll(dest, " ", "%20")
					q = strings.ReplaceAll(q, `\`, "%5C")
					if dry {
						q += "&dry_run=true"
					}
					rec := c.do(http.MethodPost, "/n/work/import/archive"+q,
						string(zipOf(t, []amember{{k.member, "# imported\n"}})), hdrWith(map[string]string{"Content-Type": "application/octet-stream"}))
					if rec.Code != http.StatusOK {
						t.Fatalf("import = %d %s", rec.Code, rec.Body)
					}
					var out struct {
						Notes []struct{ Path, Status, Message string }
					}
					if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || len(out.Notes) != 1 {
						t.Fatalf("answer: %v %s", err, rec.Body)
					}
					if n := out.Notes[0]; n.Status != "error" || !strings.Contains(n.Message, "locked") {
						t.Errorf("note = %+v, want a locked error", n)
					}
					c.assertUntouched("f/inner/new.md", "g/new.md", "f/new.md", "a/secret (2).md", "f/secret (2).md")
				})
			}
		}
	}
}

// An import into a folder nobody locked still works, next to a closed lock.
func TestLockBypass_foreignArchiveImportOutsideTheLockStillWorks(t *testing.T) {
	c := newBypassClient(t)
	bypassLocks[1].set(t, c)
	rec := c.do(http.MethodPost, "/n/work/import/archive?dest=g",
		string(zipOf(t, []amember{{"new.md", "# imported\n"}})), hdrWith(map[string]string{"Content-Type": "application/octet-stream"}))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"created"`) {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	if _, ok := c.vaultFile("g/new.md"); !ok {
		t.Error("the note was not written")
	}
}
