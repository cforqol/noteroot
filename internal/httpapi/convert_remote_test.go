package httpapi

import (
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
	"noteroot/internal/vault"
)

func TestEncryption_withTheOptInTheStoreHoldsOnlyTheSealedObjects(t *testing.T) {
	srv, f, _ := countedServer(t)
	srv.encParams = fastKDF
	nb, _ := srv.reg.Get("work")
	t.Cleanup(func() {
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	putNoteReq(t, srv, "a.md", "alpha TOP-SECRET")
	putNoteReq(t, srv, "d/b.md", "beta TOP-SECRET")
	if !hasKeySuffix(f.Keys(), "/work/vault/a.md") {
		t.Fatalf("setup keys %v", f.Keys())
	}
	enableEnc(t, srv)
	if hasKeySuffix(f.Keys(), "/work/vault/a.md") || hasKeySuffix(f.Keys(), "/work/vault/d/b.md") {
		t.Fatalf("a name keyed object is left: %v", f.Keys())
	}
	n := 0
	for _, k := range f.Keys() {
		if !strings.Contains(k, "/work/vault/") {
			continue
		}
		n++
		b, _ := f.Object(k)
		if strings.Contains(string(b), "TOP-SECRET") || !crypt.IsEncrypted(b) {
			t.Fatalf("object %s is not ciphertext", k)
		}
	}
	notes, err := vault.Open(nb.Layout.Vault()).NotePaths()
	if err != nil || n != len(notes) || n < 2 {
		t.Fatalf("one object per note expected: %d objects, %d notes (%v): %v", n, len(notes), err, f.Keys())
	}
	rr := httpDo(t, srv, http.MethodGet, "/n/work/note?path=a.md", "", nil)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), "alpha TOP-SECRET") {
		t.Fatalf("read %d %s", rr.Code, rr.Body)
	}
}

func TestEncManager_aPausedRunIsReportedAndClearsWhenItResumes(t *testing.T) {
	m := newEncManager()
	m.tryStart("work", dirEncrypt)
	m.progress("work", notebooks.Progress{Done: 1, Total: 5, Paused: true})
	if j := m.snapshot("work"); !j.Paused || j.State != jobRunning {
		t.Fatalf("%+v", j)
	}
	m.progress("work", notebooks.Progress{Done: 2, Total: 5})
	if j := m.snapshot("work"); j.Paused {
		t.Fatalf("%+v", j)
	}
	m.progress("work", notebooks.Progress{Done: 2, Total: 5, Paused: true})
	m.finish("work", "")
	if j := m.snapshot("work"); j.Paused || j.State != jobDone {
		t.Fatalf("%+v", j)
	}
}
