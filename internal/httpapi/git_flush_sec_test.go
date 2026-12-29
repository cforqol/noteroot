package httpapi

import (
	"net/http"
	"testing"

	"noteroot/internal/git"
)

// The route commits what is already marked; for an encrypted notebook the
// subject still carries no path (#206, ADR 0006), and with no actor it is
// just the action.
func TestGitFlush_encryptedNotebookSubjectCarriesNoPath(t *testing.T) {
	srv := encServer(t, map[string]string{"a.md": "alpha"})
	vaultWithHistory(t, srv)
	enableEnc(t, srv)
	nb, _ := srv.reg.Get("work")
	touchVault(t, nb.Layout.Vault())
	srv.markGitDirty(nb, git.Op{Action: "write", Path: "secret-plans/q4-layoffs.md"})
	rec := doReq(t, srv, http.MethodPost, "/n/work/git/flush", "", map[string]string{"Origin": "http://example.com"})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("flush = %d %s", rec.Code, rec.Body)
	}
	if got := lastCommitSubject(t, nb.Layout.Vault()); got != "noteroot: write" {
		t.Errorf("subject = %q, want %q", got, "noteroot: write")
	}
}

// Bearer tokens (including the AI sidecar's) authenticate /api/v1 only; the
// flush route is for the signed-in user, so a token cannot trigger it.
func TestGitFlush_isNotReachableWithABearerToken(t *testing.T) {
	srv, _ := newLoginServer(t, nil)
	rec := doReq(t, srv, http.MethodPost, "/n/work/git/flush", "", map[string]string{
		"Origin": "http://example.com", "Authorization": "Bearer nrk_notarealtoken",
	})
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("bearer on flush = %d, want 401", rec.Code)
	}
}
