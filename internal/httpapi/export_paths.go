package httpapi

import (
	"errors"
	"net/url"
	"path"
	"regexp"
	"strings"
)

// linkTokenRe captures the link-like token around a resource sha in a
// note: whatever path text precedes it, the sha, and what follows
// (extension, query, fragment) up to the closing bracket, quote or space.
var linkTokenRe = regexp.MustCompile("([^\\s()<>\"'`\\[\\]]*?)\\b([0-9a-f]{64})\\b([^\\s()<>\"'`\\[\\]]*)")

var schemeAuthorityRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*://[^/]*`)

var errUnsafeResourcePath = errors.New("resource path escapes the archive")

// resourceRef is one link to a stored resource found in a note.
type resourceRef struct {
	SHA  string
	Path string // zip entry name; empty when Err is set
	Raw  string // the link text as written, for diagnostics
	Err  error
}

// noteResourceRefs finds every link to a sha in content and resolves it
// to the zip entry name the note's own link points at: a site-absolute
// link (/n/<slug>/resources/<sha>) keeps its path without the leading
// slash, a relative link is resolved against the note's folder. Query and
// fragment are dropped and percent-escapes decoded, so the entry is the
// file the link addresses once the zip is extracted. A path that would
// leave the archive is returned with Err set and must not be written.
func noteResourceRefs(noteRel string, content []byte, known func(sha string) bool) []resourceRef {
	var out []resourceRef
	for _, m := range linkTokenRe.FindAllSubmatch(content, -1) {
		sha := string(m[2])
		if !known(sha) {
			continue
		}
		raw := string(m[1]) + sha + string(m[3])
		p, err := resourceEntryPath(path.Dir(noteRel), raw)
		out = append(out, resourceRef{SHA: sha, Path: p, Raw: raw, Err: err})
	}
	return out
}

func resourceEntryPath(noteDir, link string) (string, error) {
	p := schemeAuthorityRe.ReplaceAllString(link, "")
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		p = p[:i]
	}
	if u, err := url.PathUnescape(p); err == nil {
		p = u
	}
	p = strings.ReplaceAll(p, `\`, "/")
	var full string
	if strings.HasPrefix(p, "/") {
		full = path.Clean(strings.TrimLeft(p, "/"))
	} else {
		full = path.Join(noteDir, p)
	}
	if full == "." || full == "" || full == ".." || strings.HasPrefix(full, "../") || strings.ContainsRune(full, 0) {
		return "", errUnsafeResourcePath
	}
	return full, nil
}
