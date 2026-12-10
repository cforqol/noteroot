package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/vault"
)

// #217: the attachment reference scans read notes through the vault, so
// they see opaque notes. A scan that missed them would report an
// attachment as unreferenced.
func TestOpaqueLayoutResourceReferencesSeeEncryptedNotes(t *testing.T) {
	srv := encServer(t, map[string]string{"open.md": "x\n"})
	enableEnc(t, srv)
	sha := uploadSHA(t, srv, "plan.pdf", "application/pdf", []byte("%PDF layoffs"))
	putNote(t, srv, "acme/q4-plan.md", "# Plan\n[spec](/n/work/resources/"+sha+")\n")

	rec := get(t, srv, "/n/work/resources/"+sha+"/refs", nil)
	var refs struct {
		Refs []string `json:"refs"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &refs)
	if rec.Code != http.StatusOK || len(refs.Refs) != 1 || refs.Refs[0] != "acme/q4-plan.md" {
		t.Fatalf("refs = %d %s", rec.Code, rec.Body)
	}
	nb, _ := srv.reg.Get("work")
	shas, err := referencedSHAs(context.Background(), vault.Open(nb.Layout.Vault()), "work")
	if err != nil || !shas[sha] {
		t.Fatalf("referencedSHAs = %v %v", shas, err)
	}
	assertNoNames(t, srv, "with an attachment")
}

// A notebook import into an encrypted notebook stores notes under ids, and
// an export taken from it imports back under the same names.
func TestOpaqueLayoutImportAndExportRoundTrip(t *testing.T) {
	srv := encServer(t, map[string]string{"open.md": "x\n"})
	enableEnc(t, srv)

	archive := buildTarGz(t, map[string]string{
		"acme/q4-plan.md":    "# Q4\nlayoffs TOP-SECRET\n",
		"secret-folder/n.md": "# N\n",
	})
	rec := postImport(t, srv, "work", archive, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("import = %d %s", rec.Code, rec.Body)
	}
	tp := strings.Join(treePaths(t, srv), ",")
	if !strings.Contains(tp, "acme/q4-plan.md") || !strings.Contains(tp, "secret-folder/n.md") {
		t.Fatalf("tree after import = %s", tp)
	}
	assertNoNames(t, srv, "after import")

	exp := get(t, srv, "/n/work/export", nil)
	if exp.Code != http.StatusOK {
		t.Fatalf("export = %d", exp.Code)
	}
	members := tarMembers(t, exp.Body.Bytes())
	if !strings.Contains(string(members["acme/q4-plan.md"]), "TOP-SECRET") || len(members) < 3 {
		t.Fatalf("export members = %v", keys(members))
	}
}
