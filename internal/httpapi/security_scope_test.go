package httpapi

import (
	"net/http"
	"testing"

	"noteroot/internal/config"
)

// moveNote reads from/to from the JSON body, so the scope check must
// cover both: a token limited to projects/* may neither pull a note out
// of secret/ nor push one in.
func TestTokens_moveScopeCoversFromAndTo(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, notesFixture(t, map[string]string{
		"secret/s.md":   "secret",
		"projects/x.md": "mine",
	}))
	tok := issueToken(t, srv, `{"name":"proj","scopes":"note:read:projects/* note:write:projects/*"}`)
	h := map[string]string{"Authorization": "Bearer " + tok.Token, "Content-Type": "application/json"}
	move := func(body string) int {
		return doReq(t, srv, http.MethodPatch, "/api/v1/n/work/note?path=projects/x.md", body, h).Code
	}

	for name, body := range map[string]string{
		"from outside":   `{"from":"secret/s.md","to":"projects/s.md"}`,
		"to outside":     `{"from":"projects/x.md","to":"secret/x.md"}`,
		"dotdot from":    `{"from":"projects/../secret/s.md","to":"projects/s.md"}`,
		"dotdot to":      `{"from":"projects/x.md","to":"projects/../secret/x.md"}`,
		"malformed body": `{"from":`,
		"missing from":   `{"to":"projects/y.md"}`,
	} {
		if got := move(body); got != http.StatusForbidden {
			t.Errorf("%s: PATCH = %d, want 403", name, got)
		}
	}
	if got := doReq(t, srv, http.MethodGet, "/n/work/note?path=secret/s.md", "", nil); got.Code != http.StatusOK {
		t.Errorf("secret/s.md must still exist, got %d", got.Code)
	}
	if got := move(`{"from":"projects/x.md","to":"projects/y.md"}`); got != http.StatusOK {
		t.Errorf("in-scope move = %d, want 200", got)
	}
}
