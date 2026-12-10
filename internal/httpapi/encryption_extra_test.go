package httpapi

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"noteroot/internal/crypt"
	"noteroot/internal/notebooks"
)

func TestEncryption_unknownNotebook404s(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/n/nope/encryption"},
		{http.MethodGet, "/n/nope/encryption/estimate"},
		{http.MethodPost, "/n/nope/encryption/unlock"},
		{http.MethodPost, "/n/nope/encryption/lock"},
		{http.MethodPost, "/n/nope/encryption/disable"},
		{http.MethodPost, "/n/nope/encryption/resume"},
	} {
		req := httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(w, req)
		if w.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d", tc.method, tc.path, w.Code)
		}
	}
}

func TestEncryption_conflictsAndBadBodies(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	// Plain notebook: disable/resume have nothing to act on.
	for _, p := range []string{"disable", "resume"} {
		body := `{"password":"` + encPW + `","confirm":true}`
		if rec := postJSON(t, srv, "/n/work/encryption/"+p, body); rec.Code != http.StatusConflict {
			t.Errorf("%s on plain: %d", p, rec.Code)
		}
		if rec := postJSON(t, srv, "/n/work/encryption/"+p, `{`); rec.Code != http.StatusBadRequest {
			t.Errorf("%s bad json: %d", p, rec.Code)
		}
	}
	enableEnc(t, srv)
	// While a job is running every conversion verb refuses.
	srv.enc.markRunning("work")
	for _, p := range []string{"lock", "disable", "resume"} {
		body := `{"password":"` + encPW + `","confirm":true}`
		if rec := postJSON(t, srv, "/n/work/encryption/"+p, body); rec.Code != http.StatusConflict {
			t.Errorf("%s while busy: %d %s", p, rec.Code, rec.Body)
		}
	}
	srv.enc.clear("work")
}

func TestEncryption_enableFailsCleanlyWhenKDFFails(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	srv.encParams = func() (crypt.Params, error) { return crypt.Params{}, io.ErrUnexpectedEOF }
	if rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("%d", rec.Code)
	}
	srv.encParams = func() (crypt.Params, error) { return crypt.Params{}, nil } // invalid params
	if rec := postJSON(t, srv, "/n/work/encryption/enable", `{"password":"`+encPW+`"}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("%d", rec.Code)
	}
	if st := encState(t, srv); st.Enabled || st.Job != nil {
		t.Fatalf("failed enable left state behind: %+v", st)
	}
}

func TestEncryption_corruptManifestParamsReported(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	e := notebooks.NewEncryption(crypt.Params{Salt: []byte("short")})
	if _, err := srv.reg.SetEncryption("work", e); err != nil {
		t.Fatal(err)
	}
	rec := postJSON(t, srv, "/n/work/encryption/unlock", `{"password":"`+encPW+`"}`)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "short") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestEncryption_estimateFailureIsGeneric(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "x"})
	nb, _ := srv.reg.Get("work")
	if err := os.RemoveAll(nb.Layout.Vault()); err != nil {
		t.Fatal(err)
	}
	rec := get(t, srv, "/n/work/encryption/estimate", nil)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), nb.Layout.Root()) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestEncryption_resumeWhileUnlockedNeedsNoPassword(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	p, _ := fastKDF()
	k, p, _ := crypt.Setup([]byte(encPW), p)
	e := notebooks.NewEncryption(p)
	e.Pending = notebooks.PendingEncrypt
	nb, _ := srv.reg.SetEncryption("work", e)
	for _, r := range nb.Layout.CryptRoots() {
		crypt.Keys.Unlock(r, k)
	}
	if rec := postJSON(t, srv, "/n/work/encryption/resume", `{}`); rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if st := waitJob(t, srv); st.Job.State != "done" {
		t.Fatalf("%+v", st.Job)
	}
}
