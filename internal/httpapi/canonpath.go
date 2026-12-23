package httpapi

import (
	"errors"
	"net/http"
	"regexp"

	"noteroot/internal/vault"
)

// errInvalidPath is what a path that the vault would not accept answers.
var errInvalidPath = errors.New("invalid path")

// canonPath is the one canonicalisation every lock decision goes through
// (SEC-11, SEC-10). It applies vault.Rel — the function the vault resolves a
// file with — so a lock is looked up on exactly the path that is then read or
// written: dot segments, doubled and backslash separators, surrounding
// whitespace and NFD spellings all collapse to the same string. "" stays ""
// (the notebook root). The result never ends in "/": the vault resolves
// "a/secret.md/" to the file a/secret.md, so a request-supplied path is
// decided on that file, never on a folder form (SEC-13). Anything the vault
// refuses is an error, never a fallback to the raw string.
func canonPath(p string) (string, error) {
	if p == "" {
		return "", nil
	}
	rel, err := vault.Rel(p)
	if err != nil {
		return "", errInvalidPath
	}
	return rel, nil
}

// canonDir is canonPath for a folder operand: the folder form "dir/" that the
// lock table stores a folder lock under. Only lockGuardDir and the callers
// that build a folder lock target use it; a path the client supplies for a
// note never gets this form.
func canonDir(p string) (string, error) {
	c, err := canonPath(p)
	if err != nil || c == "" {
		return c, err
	}
	return c + "/", nil
}

func writeInvalidPath(w http.ResponseWriter) {
	writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid path"})
}

var vaultRoutePrefix = regexp.MustCompile(`^(/api/v1)?/n/[^/]+/`)

// canonicalQueryPaths rewrites the "path" query parameter of every notebook
// route to its canonical form before routing, so the bearer scope check, the
// lock guards, git history and the vault all see the same string. A path
// the vault refuses is left as sent and rejected downstream. Other parameters (hashes,
// names) are left alone, and so are routes outside /n/{slug}/.
func canonicalQueryPaths(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !vaultRoutePrefix.MatchString(r.URL.Path) || r.URL.RawQuery == "" {
			next.ServeHTTP(w, r)
			return
		}
		q := r.URL.Query()
		vals, has := q["path"]
		if !has {
			next.ServeHTTP(w, r)
			return
		}
		for i, p := range vals {
			// a path the vault refuses stays as sent: the bearer scope
			// check answers 403 and every other route 400s it in
			// lockGuard or the vault, so it can reach nothing
			if c, err := canonPath(p); err == nil {
				vals[i] = c
			}
		}
		q["path"] = vals
		r2 := r.Clone(r.Context())
		r2.URL.RawQuery = q.Encode()
		next.ServeHTTP(w, r2)
	})
}
