package httpapi

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"noteroot/internal/notebooks"
	"noteroot/internal/storecfg"
)

// A notebook's mode lives in the mode file under its id (#360). What the file
// says about a notebook that is gone must not steer anything, and a deleted
// notebook takes its entry with it.

const ghostID = "0000000000000000000000000GGG"

func TestBooks_aGhostEntryNeitherEnablesTheStoreNorForcesAScopedRecord(t *testing.T) {
	e, _ := mixedEnv(t)
	e.srv.cfg.Books = map[string]string{ghostID: "external"}
	if e.srv.noteRemoteEnabled() {
		t.Error("an entry no notebook has switched the store on")
	}
	sc, ref := e.srv.resolveScope(nil, true)
	if ref != nil || sc.only != nil || len(sc.slugs) != 2 {
		t.Fatalf("a move of every notebook must be the global flip: %+v %v", sc, ref)
	}
	// an entry of a registered notebook still counts
	work := mustNb(t, e.srv, "work")
	e.srv.cfg.Books[work.Manifest.ID] = "external"
	if !e.srv.noteRemoteEnabled() {
		t.Error("a registered notebook's own mode was ignored")
	}
	if sc, _ := e.srv.resolveScope([]string{"play"}, true); sc.only == nil {
		t.Error("with a notebook of its own mode the move must stay scoped")
	}
	// every notebook picked, one of them with a mode of its own (local): never the global flip
	e.srv.cfg.Books = map[string]string{work.Manifest.ID: "local"}
	if sc, ref := e.srv.resolveScope(nil, true); ref != nil || len(sc.only) != 2 {
		t.Errorf("a notebook with its own mode contradicts a global switch: %+v %v", sc, ref)
	}
}

func TestDeleteNotebook_dropsItsModeEntryAndTheGhostsAndKeepsTheRest(t *testing.T) {
	e, play := mixedEnv(t)
	work := mustNb(t, e.srv, "work")
	mustWriteMode(t, e, storecfg.Mode{Mode: storecfg.ModeLocal, Books: map[string]string{
		play.Manifest.ID: storecfg.ModeLocal, work.Manifest.ID: storecfg.ModeLocal, ghostID: storecfg.ModeExternal,
	}})
	if rr := notebookReq(t, e.srv, http.MethodDelete, "/api/v1/notebooks/play", ""); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	m := mustMode(t, e.srv)
	if len(m.Books) != 1 || m.Books[work.Manifest.ID] != storecfg.ModeLocal || m.Mode != storecfg.ModeLocal {
		t.Fatalf("%+v", m)
	}
	// a delete with nothing to prune leaves the file alone and still works
	before, _ := os.Stat(e.srv.cfg.DataDir + "/" + storecfg.ModeFile)
	if rr := notebookReq(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"third"}`); rr.Code != http.StatusCreated {
		t.Fatalf("%d", rr.Code)
	}
	if rr := notebookReq(t, e.srv, http.MethodDelete, "/api/v1/notebooks/third", ""); rr.Code != http.StatusOK {
		t.Fatalf("%d", rr.Code)
	}
	after, _ := os.Stat(e.srv.cfg.DataDir + "/" + storecfg.ModeFile)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("the mode file was rewritten with nothing to drop")
	}
}

func TestDeleteNotebook_aBrokenModeFileDoesNotFailTheDelete(t *testing.T) {
	e, _ := mixedEnv(t)
	if err := os.WriteFile(e.srv.cfg.DataDir+"/"+storecfg.ModeFile, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if rr := notebookReq(t, e.srv, http.MethodDelete, "/api/v1/notebooks/play", ""); rr.Code != http.StatusOK {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if !strings.Contains(e.logs.String(), "mode entries") {
		t.Errorf("the failure was not logged: %s", e.logs)
	}
}

func TestPruneBooks_atStartDropsEntriesOfNotebooksThatAreGone(t *testing.T) {
	e, play := mixedEnv(t)
	mustWriteMode(t, e, storecfg.Mode{Books: map[string]string{play.Manifest.ID: storecfg.ModeLocal, ghostID: storecfg.ModeLocal}})
	e.srv.pruneBooks("")
	if m := mustMode(t, e.srv); len(m.Books) != 1 || m.Books[play.Manifest.ID] == "" {
		t.Fatalf("%+v", m)
	}
}

// SEC-1.1: noteroot never deletes from the store. A notebook that was moved
// back keeps its store copy, and deleting it does not purge that copy.
func TestDeleteNotebook_aNotebookOnDiskLeavesItsOldStoreCopyAlone(t *testing.T) {
	e, play := mixedEnv(t)
	mustWriteMode(t, e, storecfg.Mode{Books: map[string]string{play.Manifest.ID: storecfg.ModeLocal}})
	e.srv.cfg.Books = map[string]string{play.Manifest.ID: storecfg.ModeLocal}
	putStoreObject(t, e.srv, "play", "vault/p.md", "# old copy")
	if rr := notebookReq(t, e.srv, http.MethodDelete, "/api/v1/notebooks/play", ""); rr.Code != http.StatusOK {
		t.Fatalf("%d", rr.Code)
	}
	if !e.hasKeyPart("/play/vault/p.md") {
		t.Fatalf("the store copy was touched: %v", e.s3.Keys())
	}
}

// Creating a notebook must not silently adopt objects an earlier notebook of
// that name left in the store.
func TestCreateNotebook_refusesASlugWhoseStorePrefixAlreadyHoldsObjects(t *testing.T) {
	e, _ := mixedEnv(t)
	e.srv.cfg.S3Notes = true
	putStoreObject(t, e.srv, "leftover", "vault/x.md", "# x")
	rr := notebookReq(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"leftover"}`)
	if rr.Code != http.StatusConflict {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if _, ok := e.srv.reg.Get("leftover"); ok {
		t.Fatal("the notebook was created anyway")
	}
	if rr := notebookReq(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"fresh"}`); rr.Code != http.StatusCreated {
		t.Fatalf("a clean slug: %d %s", rr.Code, rr.Body)
	}
}

func TestCreateNotebook_aNotebookKeptOnDiskIgnoresTheStoreAndAFailingStoreRefuses(t *testing.T) {
	e, _ := mixedEnv(t)
	putStoreObject(t, e.srv, "leftover", "vault/x.md", "# x")
	if rr := notebookReq(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"leftover"}`); rr.Code != http.StatusCreated {
		t.Fatalf("a disk notebook never reads the store: %d %s", rr.Code, rr.Body)
	}
	e.srv.cfg.S3Notes = true
	e.s3.Inject = func(*http.Request) int { return http.StatusServiceUnavailable }
	if rr := notebookReq(t, e.srv, http.MethodPost, "/api/v1/notebooks", `{"slug":"blocked"}`); rr.Code < 500 {
		t.Fatalf("the store cannot be asked, so nothing is created: %d", rr.Code)
	}
	if _, ok := e.srv.reg.Get("blocked"); ok {
		t.Fatal("created without knowing the store is clear")
	}
}

// Every write route of server.go that names a notebook must be one
// notebookOfWrite recognises, or a scoped move would not pause it. A new route
// outside the covered prefixes, or one that names no notebook and is not
// listed here, fails until somebody decides.
func TestNotebookOfWrite_coversEveryWriteRouteOfTheMux(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	matches := routeRE.FindAllStringSubmatch(string(src), -1)
	if len(matches) < 80 {
		t.Fatalf("parsed only %d routes from server.go; the pattern is stale", len(matches))
	}
	noNotebook := map[string]bool{ // writes about no notebook: a scoped move leaves them open (a whole-server move pauses them)
		"/":                                          true,
		"POST /api/v1/auth/login":                    true,
		"POST /api/v1/auth/logout":                   true,
		"POST /api/v1/client-errors":                 true,
		"POST /api/v1/storage/change":                true,
		"DELETE /api/v1/storage/change":              true,
		"POST /api/v1/storage/to-external/plan":      true,
		"POST /api/v1/storage/to-external/start":     true,
		"POST /api/v1/storage/to-external/decline":   true,
		"POST /api/v1/storage/to-local/plan":         true,
		"POST /api/v1/storage/to-local/start":        true,
		"POST /api/v1/storage/cleanup":               true,
		"POST /api/v1/storage/cleanup/decline":       true,
		"POST /api/v1/storage/change/confirm":        true,
		"PUT /api/v1/user/sidebar":                   true,
		"POST /api/v1/notebooks":                     true,
		"POST /api/v1/integrations/s3/probe":         true,
		"POST /api/v1/integrations/karakeep/archive": true,
		"POST /api/v1/integrations/slink/upload":     true,
	}
	anyVar := regexp.MustCompile(`\{[a-z.]+\}`)
	writes := 0
	for _, m := range matches {
		pattern := m[1]
		method, path := "", pattern
		if i := strings.IndexByte(pattern, ' '); i >= 0 {
			method, path = pattern[:i], pattern[i+1:]
		}
		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
			continue
		}
		writes++
		if strings.Contains(path, "{slug}") {
			sample := anyVar.ReplaceAllStringFunc(strings.ReplaceAll(path, "{slug}", "work"), func(string) string { return "x" })
			if slug, ok := notebookOfWrite(sample); !ok || slug != "work" {
				t.Errorf("%s names a notebook but notebookOfWrite does not recognise it (%q %v): a scoped move would not pause it", pattern, slug, ok)
			}
			continue
		}
		if !noNotebook[pattern] {
			t.Errorf("%s is a write route that is neither recognised by notebookOfWrite nor listed as notebook-free", pattern)
		}
	}
	if writes < 40 {
		t.Fatalf("only %d write routes found", writes)
	}
}

// A notebook the registry could not load (broken manifest) is not a deleted
// one: its mode entry survives the prune at start, and the notebook keeps
// following the store once the manifest is repaired.
func TestPruneBooks_aNotebookThatCouldNotBeLoadedKeepsItsEntry(t *testing.T) {
	e, play := mixedEnv(t)
	mustWriteMode(t, e, storecfg.Mode{Books: map[string]string{play.Manifest.ID: storecfg.ModeLocal, ghostID: storecfg.ModeExternal}})
	dir := filepath.Join(e.srv.cfg.DataDir, "notebooks", "broken")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "notebook.toml"), []byte("not = [toml"), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, problems := notebooks.Open(e.srv.cfg.DataDir)
	if len(problems) == 0 || reg.Healthy() {
		t.Fatalf("the broken notebook was not reported: %v", problems)
	}
	e.srv.reg = reg
	e.srv.pruneBooks("")
	if m := mustMode(t, e.srv); len(m.Books) != 2 {
		t.Fatalf("an unhealthy registry must not prune at start: %+v", m)
	}
	if !strings.Contains(e.logs.String(), "could not be loaded") {
		t.Errorf("the skip was not logged: %s", e.logs)
	}
	// a delete still drops the entry of the notebook just deleted
	e.srv.pruneBooks(ghostID)
	if m := mustMode(t, e.srv); len(m.Books) != 1 || m.Books[ghostID] != "" {
		t.Fatalf("%+v", m)
	}
}
