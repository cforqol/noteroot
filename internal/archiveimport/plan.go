package archiveimport

import (
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"
)

var noteExts = map[string]bool{".md": true, ".markdown": true, ".txt": true, ".html": true, ".htm": true}

// IsNoteFile reports whether an archive member is imported as a note
// (everything else is a candidate attachment).
func IsNoteFile(name string) bool {
	return noteExts[strings.ToLower(path.Ext(name))]
}

// IsMarkdown reports whether the note needs no conversion.
func IsMarkdown(name string) bool {
	e := strings.ToLower(path.Ext(name))
	return e == ".md" || e == ".markdown"
}

// NotePath maps an archive member to its vault path below dest: the
// extension becomes .md and the directory structure is kept. dest is a
// vault-relative folder ("" for the notebook root).
func NotePath(dest, member string) string {
	ext := path.Ext(member)
	p := strings.TrimSuffix(member, ext) + ".md"
	if dest != "" {
		p = path.Join(dest, p)
	}
	return p
}

// Title derives a note title from its member name.
func Title(member string) string {
	base := path.Base(member)
	return strings.TrimSuffix(base, path.Ext(base))
}

// ToMarkdown returns the note body to store. Markdown is kept verbatim.
// Any other format becomes a new note whose first header is the file title
// and whose body is the whole original text copied in after it.
func ToMarkdown(member string, body []byte) string {
	if IsMarkdown(member) {
		return string(body)
	}
	text := strings.TrimPrefix(string(body), "\ufeff")
	return "# " + Title(member) + "\n\n" + text
}

var (
	mdLinkRe  = regexp.MustCompile(`(!?\[[^\]\n]*\]\(\s*)([^()\s]+)((?:\s+"[^"]*")?\s*\))`)
	htmlImgRe = regexp.MustCompile(`(?i)(<img\b[^>]*\bsrc=["'])([^"']+)(["'][^>]*>)`)
)

// RewriteRefs calls fn for every attachment-like reference (Markdown image
// or link target, or <img src>) that could be a local file and substitutes
// the returned target when ok is true. References that fn declines are left
// byte-for-byte untouched.
func RewriteRefs(text string, fn func(target string) (string, bool)) string {
	sub := func(re *regexp.Regexp, s string) string {
		return re.ReplaceAllStringFunc(s, func(m string) string {
			g := re.FindStringSubmatch(m)
			if !IsLocalRef(g[2]) {
				return m
			}
			if repl, ok := fn(g[2]); ok {
				return g[1] + repl + g[3]
			}
			return m
		})
	}
	return sub(htmlImgRe, sub(mdLinkRe, text))
}

// Refs lists the distinct local reference targets in first-seen order.
func Refs(text string) []string {
	seen := map[string]bool{}
	var out []string
	RewriteRefs(text, func(t string) (string, bool) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
		return "", false
	})
	return out
}

var schemeRe = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.-]*:`)

// IsLocalRef reports whether target names a file inside the archive: not a
// URL (any scheme), anchor, or site-absolute link.
func IsLocalRef(target string) bool {
	if target == "" || strings.HasPrefix(target, "#") || strings.HasPrefix(target, "//") {
		return false
	}
	return !schemeRe.MatchString(target)
}

// Index resolves reference targets against the extracted attachments.
type Index struct {
	files  map[string]bool
	byBase map[string][]string
}

// NewIndex builds an Index from the archive's non-note files, so the
// resource folder can have any name (or none at all).
func NewIndex(files []string) *Index {
	ix := &Index{files: map[string]bool{}, byBase: map[string][]string{}}
	for _, f := range files {
		if IsNoteFile(f) {
			continue
		}
		ix.files[f] = true
		b := strings.ToLower(path.Base(f))
		ix.byBase[b] = append(ix.byBase[b], f)
	}
	for _, v := range ix.byBase {
		sort.Strings(v)
	}
	return ix
}

// Resolve finds the archive member a reference of the note at member points
// to. It tries the path relative to the note, then relative to the archive
// root, then falls back to a unique (or best suffix-matching) file name
// anywhere in the archive.
func (ix *Index) Resolve(member, target string) (string, bool) {
	clean := target
	if i := strings.IndexAny(clean, "?#"); i >= 0 {
		clean = clean[:i]
	}
	if u, err := url.PathUnescape(clean); err == nil {
		clean = u
	}
	clean = strings.ReplaceAll(clean, `\`, "/")
	if clean == "" {
		return "", false
	}
	cands := []string{path.Join(path.Dir(member), clean), path.Clean(clean)}
	for _, c := range cands {
		if ix.files[c] {
			return c, true
		}
	}
	list := ix.byBase[strings.ToLower(path.Base(clean))]
	switch len(list) {
	case 0:
		return "", false
	case 1:
		return list[0], true
	}
	// Several files share the name: prefer the one sharing the most
	// trailing path segments with the reference, then the one next to the
	// note, then the first in sorted order.
	refSegs := strings.Split(strings.ToLower(path.Clean(clean)), "/")
	dir := path.Dir(member)
	best, bestScore := list[0], -1
	for _, f := range list {
		segs := strings.Split(strings.ToLower(f), "/")
		score := 0
		for i, j := len(refSegs)-1, len(segs)-1; i >= 0 && j >= 0 && refSegs[i] == segs[j]; i, j = i-1, j-1 {
			score += 2
		}
		if path.Dir(f) == dir {
			score++
		}
		if score > bestScore {
			best, bestScore = f, score
		}
	}
	return best, true
}
