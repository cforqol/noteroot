package httpapi

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

// keysVisible (#269): with the S3 notes opt-in a plain notebook's note
// paths are object keys the bucket operator can read.

func encStatusJSON(t *testing.T, srv *Server) map[string]any {
	t.Helper()
	rr := httpDo(t, srv, http.MethodGet, "/n/work/encryption", "", nil)
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d %s", rr.Code, rr.Body)
	}
	var m map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEncryptionStatus_keysVisibleOnlyForAPlainNotebookWithTheOptIn(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	if v, ok := encStatusJSON(t, srv)["keysVisible"]; !ok || v != false {
		t.Fatalf("without the opt-in keysVisible must be false, got %v", v)
	}
	srv.cfg.S3Notes = true
	if encStatusJSON(t, srv)["keysVisible"] != true {
		t.Fatal("a plain notebook with the opt-in must report keysVisible")
	}
}

func TestEncryptionStatus_noKeysVisibleOnceNamesAreHidden(t *testing.T) {
	srv, _, _ := countedServer(t)
	srv.encParams = fastKDF
	nb, _ := srv.reg.Get("work")
	t.Cleanup(func() {
		srv.encWG.Wait()
		for _, r := range nb.Layout.CryptRoots() {
			crypt.Keys.Disable(r)
		}
	})
	putNoteReq(t, srv, "a.md", "alpha")
	if encStatusJSON(t, srv)["keysVisible"] != true {
		t.Fatal("setup: plain notebook")
	}
	enableEnc(t, srv)
	st := encStatusJSON(t, srv)
	if st["namesHidden"] != true || st["keysVisible"] != false {
		t.Fatalf("an opaque notebook has opaque keys: %v", st)
	}
}

func TestEncryptionStatus_keysStayVisibleWhileAConversionIsUnfinished(t *testing.T) {
	srv, _ := drillServer(t)
	withFakeS3(t, srv)
	srv.cfg.S3Notes = true
	nb, _ := srv.reg.Get("work")
	nb.Manifest.Encryption = &notebooks.Encryption{Pending: "encrypt"} // plain names are still on disk
	if encStatusJSON(t, srv)["keysVisible"] != true {
		t.Fatal("plain names remain until the run finishes")
	}
}

func TestWarnVisibleKeys_logsTheSlugOnlyForPlainNotebooks(t *testing.T) {
	srv, logs := drillServer(t)
	withFakeS3(t, srv)
	srv.warnVisibleKeys() // no opt-in: silent
	if strings.Contains(logs.String(), "object keys") {
		t.Fatalf("warned without the opt-in:\n%s", logs)
	}
	srv.cfg.S3Notes = true
	putNoteReq(t, srv, "secret-name.md", "# x")
	srv.warnVisibleKeys()
	out := logs.String()
	if !strings.Contains(out, "note paths are object keys") || !strings.Contains(out, "notebook=work") {
		t.Fatalf("no WARN with the slug:\n%s", out)
	}
	for _, leak := range []string{"secret-name", offsiteSecret, "bkt"} {
		if strings.Contains(out, leak) {
			t.Errorf("the log carries %q", leak)
		}
	}
}
