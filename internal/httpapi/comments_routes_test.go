package httpapi

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// A comment note sits outside the note-level lock of the note that links to it
// (#363), so every GET route that answers with the content or title of a note
// must either carry the comment check or be listed here with the reason it does
// not. A new GET route fails this test until somebody decides, like
// TestNotebookOfWrite_coversEveryWriteRouteOfTheMux does for writes.

var getRouteRE = regexp.MustCompile(`mux\.Handle(?:Func)?\("GET ([^"]+)".*\bs\.([A-Za-z]+)\)+\s*$`)

// commentChecked maps a GET handler to the code that must appear in the
// function named by the second element (the handler itself or what it calls).
var commentChecked = map[string][3]string{
	"note":            {"note", "note", "commentGuard("},
	"raw":             {"raw", "raw", "commentGuard("},
	"noteHistory":     {"noteHistory", "noteHistory", "commentGuard("},
	"noteDiff":        {"noteDiff", "noteDiff", "commentGuard("},
	"noteAt":          {"noteAt", "noteAt", "commentGuard("},
	"listComments":    {"listComments", "listComments", "commentHidden("},
	"search":          {"search", "runSearch", "commentHidden("},
	"collectionNotes": {"collectionNotes", "runSearch", "commentHidden("},
	"trashedNote":     {"trashedNote", "trashedNote", "trashedCommentHidden("},
	"exportNoteHTML":  {"exportNoteHTML", "exportNoteHTML", "commentGuard("},
	"exportNoteArchive": {
		"exportNoteArchive", "exportNoteArchive", "commentGuard(",
	},
	"exportSelection":       {"exportSelection", "exportSelection", "readHider("},
	"exportNotebook":        {"exportNotebook", "exportNotebook", "planExport("},
	"exportNotebookHTML":    {"exportNotebookHTML", "exportNotebookHTML", "unreadableNoteSet("},
	"downloadExportJob":     {"downloadExportJob", "createExportJob", "planExport("}, // the archive is built at creation
	"listTags":              {"listTags", "listTags", "lazyReadHider("},
	"listDuplicates":        {"listDuplicates", "listDuplicates", "lazyReadHider("},
	"listResourceRefs":      {"listResourceRefs", "listResourceRefs", "lazyReadHider("},
	"listKarakeepBookmarks": {"listKarakeepBookmarks", "listKarakeepBookmarks", "lazyReadHider("},
}

// notNoteContent lists the GET handlers that carry neither text nor title of a
// note, with the reason.
var notNoteContent = map[string]string{
	"adminHealth": "server health", "authSession": "login state", "testS3": "probe of the object store",
	"contentLockStatus": "lock paths and kinds, no text", "drillStatus": "backup drill result",
	"encryptionEstimate": "counts", "encryptionStatus": "state flags", "exportJobStatus": "job state",
	"getUserSidebar": "sidebar layout", "health": "health", "importJobStatus": "job state",
	"integrationStatus": "state flags", "listCollections": "saved queries, no results",
	"listFolderPrefs": "folder settings", "listHooks": "hook names", "listIntegrations": "integration names",
	"listNotebooks": "notebook names", "listPlugins": "plugin names", "listTokens": "token names and scopes",
	"notebookRoot": "static shell", "offsiteStatus": "backup state", "ready": "readiness",
	"storageChangeStatus": "storage job state", "storageModeStatus": "storage mode", "storageStatus": "storage state",
	"testKarakeep": "probe of an integration", "testSlink": "probe of an integration", "uploadStatus": "upload state",
	"tree": "path names only, and the tree leaves out _comments segments",
}

// residual lists the GET handlers that stay as they are for comments, with the
// reason; docs/threat-model.md names each of them under the comments section.
var residual = map[string]string{
	"getResource": "attachment bytes, not a note", "thumbResource": "attachment bytes, not a note",
	"posterResource": "attachment bytes, not a note", "presignRead": "attachment URL, not a note",
	"verifyResource": "attachment hash check", "listResources": "attachment names", "resourceStats": "attachment counts",
	"listTrash":    "original paths of trashed notes (a comment shows as its id), no title or text",
	"pluginPanels": "panel specs a plugin computes; a plugin reads notes with the notebook's own rights",
}

// funcBody returns the source of the Server method name.
func funcBody(t *testing.T, name string) string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	head := "func (s *Server) " + name + "("
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if i := strings.Index(string(src), head); i >= 0 {
			rest := string(src)[i:]
			if j := strings.Index(rest, "\n}\n"); j >= 0 {
				return rest[:j]
			}
			return rest
		}
	}
	t.Fatalf("no method %s", name)
	return ""
}

func TestCommentLock_everyGetRouteIsCheckedOrClassified(t *testing.T) {
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatal(err)
	}
	doc, err := os.ReadFile("../../docs/threat-model.md")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]string{} // handler -> first route
	for _, line := range strings.Split(string(src), "\n") {
		if m := getRouteRE.FindStringSubmatch(line); m != nil {
			if _, ok := routes[m[2]]; !ok || len(m[1]) < len(routes[m[2]]) {
				routes[m[2]] = m[1]
			}
		}
	}
	if len(routes) < 50 {
		t.Fatalf("parsed only %d GET handlers from server.go; the pattern is stale", len(routes))
	}
	for handler, route := range routes {
		switch check, guarded := commentChecked[handler]; {
		case guarded:
			if body := funcBody(t, check[1]); !strings.Contains(body, check[2]) {
				t.Errorf("GET %s (%s) must call %s in %s", route, handler, check[2], check[1])
			}
		case notNoteContent[handler] != "":
		case residual[handler] != "":
			if !strings.Contains(string(doc), "`GET "+route+"`") {
				t.Errorf("GET %s (%s) is a residual but docs/threat-model.md does not name `GET %s`", route, handler, route)
			}
		default:
			t.Errorf("GET %s (%s) is not classified: it needs the comment check (commentGuard, commentHider or lazyCommentHider after lockGuard) or an entry in notNoteContent or residual with a reason", route, handler)
		}
	}
	for handler := range commentChecked {
		if _, ok := routes[handler]; !ok {
			t.Errorf("commentChecked lists %s, which is no GET handler any more", handler)
		}
	}
}
