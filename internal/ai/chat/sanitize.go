package chat

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Model output is untrusted (design 11.1): an injected note can make an answer
// carry a remote image whose URL holds note text, a link, or HTML. The panel
// sanitizes again when it renders; this is the sidecar's own layer, applied to
// every line before it leaves the process, so the audit row and the stream
// never hold what a browser could be made to fetch.
//
// The rules are an allowlist where a link is concerned: only a relative path
// to a note (charset [A-Za-z0-9._/-], ending .md, optional #anchor, no "..")
// stays a link. Every other link, http(s) ones included, is rendered as its
// inert text with the target dropped. An entity, percent escape or backslash
// in a target is outside that charset, so an entity-encoded scheme never needs
// decoding to be refused. Known limits are in docs/threat-model.md.
var (
	tagRe = regexp.MustCompile(`<[A-Za-z/!][^>]*(?:>|$)`)
	// refDefRe is a reference definition at the start of a line, also inside
	// blockquote, list and indented containers.
	refDefRe = regexp.MustCompile(`^[\s>*+\-\d.)]*\[[^\]]*\]:(?:\s*\S.*)?$`)
	imgRe    = regexp.MustCompile(`!\[([^\]]*)\]\((?:[^()]|\([^()]*\))*\)`)
	refUseRe = regexp.MustCompile(`!?\[([^\]]*)\]\[[^\]]*\]`)
	linkRe   = regexp.MustCompile(`\[([^\]]*)\]\(((?:[^()]|\([^()]*\))*)\)`)
	noteRe   = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9._/-]*\.md(?:#[A-Za-z0-9_-]+)?$`)
	urlRe    = regexp.MustCompile(`(?i)(?:\b(?:https?|ftp)://|\bwww\.)\S+`)
	protoRe  = regexp.MustCompile(`(^|[\s(])//\S+`)
	citeRe   = regexp.MustCompile(`\(([^():\n]+\.md):(\d{1,18})(?:-(\d{1,18}))?\)`)
)

const (
	// maxPending is the longest line held back waiting for its newline. A
	// longer line is cut there and its rest dropped, never sanitized in parts.
	maxPending    = 16 << 10
	truncatedMark = " [line truncated]"
	removedMark   = "[line removed]"
	maxPasses     = 8
)

func noteLink(dest string) bool {
	return noteRe.MatchString(dest) && !strings.Contains(dest, "..")
}

// structural removes HTML, reference definitions, images, reference-style
// images and links, and every link but a note link, in one pass.
func structural(s string) string {
	s = tagRe.ReplaceAllString(s, "")
	if refDefRe.MatchString(s) {
		return ""
	}
	s = imgRe.ReplaceAllString(s, "$1")
	s = refUseRe.ReplaceAllString(s, "$1")
	return linkRe.ReplaceAllStringFunc(s, func(m string) string {
		sub := linkRe.FindStringSubmatch(m)
		if noteLink(sub[2]) {
			return m
		}
		return sub[1]
	})
}

// settle repeats structural until nothing changes: removing one construct
// can join the pieces of another (![![a](b)](http://x)). A line that is still
// changing after maxPasses is not trusted.
func settle(s string) (string, bool) {
	for i := 0; i < maxPasses; i++ {
		n := structural(s)
		if n == s {
			return s, true
		}
		s = n
	}
	return "", false
}

// sanitizeLine applies the rules to one whole line.
func sanitizeLine(s string) string {
	s, ok := settle(s)
	if !ok {
		return removedMark
	}
	s = strings.ReplaceAll(s, "![", "[") // no image syntax survives, whatever defines it
	s = urlRe.ReplaceAllString(s, "[link removed]")
	s = protoRe.ReplaceAllString(s, "$1[link removed]")
	if s, ok = settle(s); !ok {
		return removedMark
	}
	return s
}

// cutNeutral breaks the opening of a construct the cut may have interrupted.
// The rest of the line is dropped, so it cannot be completed anyway.
var cutNeutral = strings.NewReplacer("![", "[", "](", "] (")

// lineBuffer holds streamed deltas until a whole line is there, because a
// markdown image split over several deltas must be judged as one piece. A
// line longer than maxPending is cut at a rune boundary, its first part is
// sanitized as one piece and the rest up to the newline is dropped: pieces of
// one line are never judged apart, since a construct split at the cut would
// match nothing in either half.
type lineBuffer struct {
	emit     func(string) error
	buf      string
	skipping bool
}

func (l *lineBuffer) Write(d string) error {
	l.buf += d
	for {
		if l.skipping {
			i := strings.IndexByte(l.buf, '\n')
			if i < 0 {
				l.buf = ""
				return nil
			}
			l.buf = l.buf[i+1:]
			l.skipping = false
			if err := l.emit("\n"); err != nil {
				return err
			}
			continue
		}
		if i := strings.IndexByte(l.buf, '\n'); i >= 0 && i <= maxPending {
			line := l.buf[:i]
			l.buf = l.buf[i+1:]
			if err := l.emit(sanitizeLine(line) + "\n"); err != nil {
				return err
			}
			continue
		}
		if len(l.buf) <= maxPending {
			return nil
		}
		cut := maxPending
		for cut > 0 && !utf8.RuneStart(l.buf[cut]) {
			cut--
		}
		piece := l.buf[:cut]
		l.buf, l.skipping = l.buf[cut:], true
		if err := l.emit(cutNeutral.Replace(sanitizeLine(piece)) + truncatedMark); err != nil {
			return err
		}
	}
}

// Flush sanitizes and emits what is left of a line that ended without a
// newline; the rest of a cut line stays dropped.
func (l *lineBuffer) Flush() error {
	rest := l.buf
	l.buf = ""
	if rest == "" || l.skipping {
		return nil
	}
	return l.emit(sanitizeLine(rest))
}

// Citation is a (path:from-to) reference in an answer.
type Citation struct {
	Path     string
	From, To int
}

// citations extracts the citations of text that name a note in known (the
// retrieved set), once each, in order. Anything else the model wrote is not a
// citation: it is dropped, so a made-up or escaping path is never surfaced.
func citations(text string, known map[string]bool) []Citation {
	var out []Citation
	seen := map[Citation]bool{}
	for _, m := range citeRe.FindAllStringSubmatch(text, -1) {
		if !known[m[1]] {
			continue
		}
		from, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		to := from
		if m[3] != "" {
			if to, err = strconv.Atoi(m[3]); err != nil {
				continue
			}
		}
		if to < from {
			from, to = to, from
		}
		c := Citation{m[1], from, to}
		if !seen[c] {
			seen[c] = true
			out = append(out, c)
		}
	}
	return out
}
