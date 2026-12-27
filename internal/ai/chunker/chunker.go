// Package chunker splits a markdown note into retrieval chunks (design 6.2).
//
// The split is heading-aware and structure-preserving: it never cuts inside a
// fenced code block or a table unless that one block alone exceeds the hard
// ceiling. Every chunk carries byte offsets into the exact bytes that were
// passed in: noteroot rewrites stored notes (it injects an id: key), so the
// caller must hand over what GET raw returned, never what it sent.
package chunker

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// Skip reasons, reported by Skip.
const (
	SkipAIGenerated = "ai_generated"
	SkipUnreviewed  = "ai_unreviewed"
)

const (
	maxFrontmatter = 64 << 10
	maxCrumbRunes  = 80
	bytesPerToken  = 4
)

// ErrFrontmatter means the note opens a frontmatter block that is unterminated,
// too large or not a YAML mapping. The indexer skips such a note: without a
// readable block it cannot tell whether the note is AI generated.
var ErrFrontmatter = errors.New("chunker: invalid frontmatter")

// Options are sizes in estimated tokens (see Tokens).
type Options struct {
	TargetMin int // a heading boundary closes a chunk only once it holds this much
	TargetMax int // a chunk is closed before it grows past this
	Ceiling   int // hard limit for one chunk's text
	Overlap   int // tokens repeated at the start of a continuation chunk (15% of TargetMax)
}

// DefaultOptions is the design's 400-800 token target, 15% overlap, 1200 ceiling.
func DefaultOptions() Options { return OptionsFor(1200) }

// OptionsFor derives the target band and overlap from a ceiling, so an embedder
// with a smaller context window can be served with a smaller ceiling.
func OptionsFor(ceiling int) Options {
	max := 800
	if m := ceiling * 2 / 3; m < max {
		max = m
	}
	return Options{TargetMin: max / 2, TargetMax: max, Ceiling: ceiling, Overlap: max * 15 / 100}
}

// Meta is what the chunker reads from the frontmatter.
type Meta struct {
	Title  string
	Tags   []string
	Source string
}

// Chunk is one retrievable span of a note. ByteStart and ByteEnd address the
// input bytes (end exclusive); lines are 1-based and inclusive.
type Chunk struct {
	Ordinal    int
	ByteStart  int
	ByteEnd    int
	LineStart  int
	LineEnd    int
	Breadcrumb string
	Text       string
	EmbedText  string
	Hash       string
	Tokens     int
	// Split marks a piece of a fence, table or line that was larger than the
	// ceiling on its own and had to be cut.
	Split bool
}

// Doc is the result of Parse.
type Doc struct {
	Meta   Meta
	Chunks []Chunk
}

// Tokens is a deterministic estimate (four bytes a token). It is deliberately
// not a tokenizer: the sidecar has no model-specific dependency.
func Tokens(s string) int { return (len(s) + bytesPerToken - 1) / bytesPerToken }

// Skip reports why a note must not be indexed, or "". A note with source: ai or
// the tag ai-unreviewed stays out of the index until Mark reviewed removes both.
func Skip(m Meta) string {
	if strings.EqualFold(m.Source, "ai") {
		return SkipAIGenerated
	}
	for _, t := range m.Tags {
		if strings.EqualFold(t, "ai-unreviewed") {
			return SkipUnreviewed
		}
	}
	return ""
}

type kind int

const (
	kPara kind = iota
	kHeading
	kFence
	kTable
)

type line struct {
	start, end int // content bytes, end excludes the EOL
}

type block struct {
	kind               kind
	startByte, endByte int
	startLine, endLine int
	tokens             int
	crumb              string
	split              bool
	headingText        string
	headingLevel       int
}

func (b block) atomic() bool { return b.kind == kFence || b.kind == kTable }

var (
	fenceRe    = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})(.*)$")
	headingRe  = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]|$)`)
	tableSepRe = regexp.MustCompile(`^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$`)
)

// Parse chunks one note. path is only used for the breadcrumb prefix.
func Parse(path string, raw []byte, opt Options) (Doc, error) {
	meta, bodyStart, err := parseFrontmatter(raw)
	if err != nil {
		return Doc{}, err
	}
	baseLine := bytes.Count(raw[:bodyStart], []byte{'\n'})
	lines := splitLines(raw, bodyStart)
	blocks := scan(path, raw, lines, baseLine)
	var sized []block
	for _, b := range blocks {
		sized = append(sized, shrink(raw, b, opt)...)
	}
	return Doc{Meta: meta, Chunks: pack(raw, path, sized, opt)}, nil
}

func splitLines(raw []byte, from int) []line {
	var out []line
	for pos := from; pos < len(raw); {
		nl := bytes.IndexByte(raw[pos:], '\n')
		next := len(raw)
		end := len(raw)
		if nl >= 0 {
			next = pos + nl + 1
			end = pos + nl
		}
		if end > pos && raw[end-1] == '\r' {
			end--
		}
		out = append(out, line{start: pos, end: end})
		pos = next
	}
	return out
}

func parseFrontmatter(raw []byte) (Meta, int, error) {
	off := 0
	if bytes.HasPrefix(raw, []byte("\xef\xbb\xbf")) {
		off = 3
	}
	first, next := rawLine(raw, off)
	if string(first) != "---" {
		return Meta{}, off, nil
	}
	for pos := next; pos < len(raw); {
		ln, nx := rawLine(raw, pos)
		if s := string(ln); s == "---" || s == "..." {
			fm := raw[next:pos]
			if len(fm) > maxFrontmatter {
				return Meta{}, 0, fmt.Errorf("%w: block over %d bytes", ErrFrontmatter, maxFrontmatter)
			}
			m, err := decodeMeta(fm)
			return m, nx, err
		}
		if pos-next > maxFrontmatter {
			return Meta{}, 0, fmt.Errorf("%w: block over %d bytes", ErrFrontmatter, maxFrontmatter)
		}
		pos = nx
	}
	return Meta{}, 0, fmt.Errorf("%w: not terminated", ErrFrontmatter)
}

// rawLine returns the line starting at pos without its EOL, and the next start.
func rawLine(raw []byte, pos int) ([]byte, int) {
	nl := bytes.IndexByte(raw[pos:], '\n')
	if nl < 0 {
		return bytes.TrimSuffix(raw[pos:], []byte{'\r'}), len(raw)
	}
	return bytes.TrimSuffix(raw[pos:pos+nl], []byte{'\r'}), pos + nl + 1
}

func decodeMeta(fm []byte) (Meta, error) {
	var kv map[string]any
	if err := yaml.Unmarshal(fm, &kv); err != nil {
		return Meta{}, fmt.Errorf("%w: yaml", ErrFrontmatter)
	}
	if len(bytes.TrimSpace(fm)) > 0 && kv == nil {
		return Meta{}, fmt.Errorf("%w: not a mapping", ErrFrontmatter)
	}
	var m Meta
	if s, ok := kv["title"].(string); ok {
		m.Title = s
	}
	if s, ok := kv["source"].(string); ok {
		m.Source = strings.TrimSpace(s)
	}
	switch tags := kv["tags"].(type) {
	case string:
		for _, t := range strings.Split(tags, ",") {
			m.Tags = appendTag(m.Tags, t)
		}
	case []any:
		for _, t := range tags {
			if s, ok := t.(string); ok {
				m.Tags = appendTag(m.Tags, s)
			}
		}
	}
	return m, nil
}

func appendTag(tags []string, t string) []string {
	t = strings.TrimPrefix(strings.TrimSpace(t), "#")
	if t == "" {
		return tags
	}
	return append(tags, t)
}

// scan turns the body lines into blocks and tracks the heading path.
func scan(path string, raw []byte, lines []line, baseLine int) []block {
	var (
		out   []block
		stack []block // headings, by level
	)
	crumb := func() string {
		parts := []string{path}
		for _, h := range stack {
			parts = append(parts, h.headingText)
		}
		return strings.Join(parts, " > ")
	}
	text := func(i int) string { return string(raw[lines[i].start:lines[i].end]) }
	mk := func(k kind, a, b int) block {
		return block{
			kind: k, startByte: lines[a].start, endByte: lines[b].end,
			startLine: baseLine + a + 1, endLine: baseLine + b + 1,
			tokens: Tokens(string(raw[lines[a].start:lines[b].end])), crumb: crumb(),
		}
	}
	for i := 0; i < len(lines); {
		t := text(i)
		switch {
		case strings.TrimSpace(t) == "":
			i++
		case isFenceOpen(t):
			end := fenceEnd(lines, raw, i)
			out = append(out, mk(kFence, i, end))
			i = end + 1
		case headingRe.MatchString(t):
			level, name := parseHeading(t)
			for len(stack) > 0 && stack[len(stack)-1].headingLevel >= level {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, block{headingText: name, headingLevel: level})
			b := mk(kHeading, i, i)
			b.headingText, b.headingLevel = name, level
			out = append(out, b)
			i++
		case isTableStart(lines, raw, i):
			end := i + 1
			for end+1 < len(lines) && isTableRow(text(end+1)) {
				end++
			}
			out = append(out, mk(kTable, i, end))
			i = end + 1
		default:
			end := i
			for end+1 < len(lines) {
				nt := text(end + 1)
				if strings.TrimSpace(nt) == "" || isFenceOpen(nt) || headingRe.MatchString(nt) || isTableStart(lines, raw, end+1) {
					break
				}
				end++
			}
			out = append(out, mk(kPara, i, end))
			i = end + 1
		}
	}
	return out
}

func isFenceOpen(t string) bool {
	m := fenceRe.FindStringSubmatch(t)
	if m == nil {
		return false
	}
	return !(m[1][0] == '`' && strings.Contains(m[2], "`"))
}

// fenceEnd is the index of the closing line, or the last line when unclosed.
func fenceEnd(lines []line, raw []byte, open int) int {
	m := fenceRe.FindStringSubmatch(string(raw[lines[open].start:lines[open].end]))
	ch, n := m[1][0], len(m[1])
	for j := open + 1; j < len(lines); j++ {
		s := strings.TrimRight(strings.TrimLeft(string(raw[lines[j].start:lines[j].end]), " "), " \t")
		if len(s) >= n && strings.Trim(s, string(ch)) == "" {
			return j
		}
	}
	return len(lines) - 1
}

func isTableRow(t string) bool { return strings.TrimSpace(t) != "" && strings.Contains(t, "|") }

func isTableStart(lines []line, raw []byte, i int) bool {
	if i+1 >= len(lines) {
		return false
	}
	head := string(raw[lines[i].start:lines[i].end])
	sep := string(raw[lines[i+1].start:lines[i+1].end])
	return strings.Contains(head, "|") && strings.Contains(sep, "-") && strings.Contains(sep, "|") && tableSepRe.MatchString(sep)
}

func parseHeading(t string) (int, string) {
	s := strings.TrimLeft(t, " ")
	level := len(s) - len(strings.TrimLeft(s, "#"))
	s = strings.TrimSpace(s[level:])
	if j := strings.LastIndexAny(s, " \t"); j >= 0 && strings.Trim(s[j+1:], "#") == "" {
		s = strings.TrimSpace(s[:j])
	} else if strings.Trim(s, "#") == "" {
		s = ""
	}
	if r := []rune(s); len(r) > maxCrumbRunes {
		s = string(r[:maxCrumbRunes])
	}
	return level, s
}

// shrink cuts a block that alone exceeds the ceiling into pieces of at most
// TargetMax tokens, at line boundaries, and inside a line at a rune boundary.
func shrink(raw []byte, b block, opt Options) []block {
	if b.tokens <= opt.Ceiling {
		return []block{b}
	}
	limit := opt.TargetMax * bytesPerToken
	var out []block
	emit := func(start, end, sl, el int) {
		p := b
		p.startByte, p.endByte, p.startLine, p.endLine = start, end, sl, el
		p.tokens = Tokens(string(raw[start:end]))
		p.split = true
		if len(out) > 0 {
			p.kind = kPara
			if b.kind == kFence || b.kind == kTable {
				p.kind = b.kind
			}
		}
		out = append(out, p)
	}
	ln := b.startLine
	pos := b.startByte
	pieceStart, pieceLine := pos, ln
	for pos < b.endByte {
		nl := bytes.IndexByte(raw[pos:b.endByte], '\n')
		lineEnd := b.endByte
		next := b.endByte
		if nl >= 0 {
			lineEnd = pos + nl
			next = lineEnd + 1
		}
		contentEnd := lineEnd
		if contentEnd > pos && raw[contentEnd-1] == '\r' {
			contentEnd--
		}
		if contentEnd-pos > limit {
			// A line over the limit: flush what is pending, then cut the line.
			if pieceStart < pos {
				emit(pieceStart, trimEOL(raw, pos), pieceLine, ln-1)
			}
			for s := pos; s < contentEnd; {
				e := s + limit
				if e >= contentEnd {
					e = contentEnd
				} else {
					for e > s && !utf8.RuneStart(raw[e]) {
						e--
					}
				}
				emit(s, e, ln, ln)
				s = e
			}
			pieceStart, pieceLine = next, ln+1
		} else if contentEnd-pieceStart > limit && pieceStart < pos {
			emit(pieceStart, trimEOL(raw, pos), pieceLine, ln-1)
			pieceStart, pieceLine = pos, ln
		}
		pos = next
		ln++
	}
	if pieceStart < b.endByte {
		emit(pieceStart, b.endByte, pieceLine, b.endLine)
	}
	return out
}

func trimEOL(raw []byte, pos int) int {
	e := pos
	if e > 0 && raw[e-1] == '\n' {
		e--
	}
	if e > 0 && raw[e-1] == '\r' {
		e--
	}
	return e
}

func pack(raw []byte, path string, blocks []block, opt Options) []Chunk {
	var (
		out []Chunk
		cur []block
		tok int
	)
	flush := func() {
		if len(cur) == 0 {
			return
		}
		first, last := cur[0], cur[len(cur)-1]
		text := string(raw[first.startByte:last.endByte])
		sum := sha256.Sum256([]byte(text))
		c := Chunk{
			Ordinal: len(out), ByteStart: first.startByte, ByteEnd: last.endByte,
			LineStart: first.startLine, LineEnd: last.endLine,
			Breadcrumb: first.crumb, Text: text, Tokens: Tokens(text),
			Hash: hex.EncodeToString(sum[:]),
		}
		c.EmbedText = c.Breadcrumb + "\n\n" + text
		for _, b := range cur {
			c.Split = c.Split || b.split
		}
		out = append(out, c)
	}
	for _, b := range blocks {
		if len(cur) > 0 {
			boundary := b.kind == kHeading
			over := tok+b.tokens > opt.TargetMax
			switch {
			case boundary && tok >= opt.TargetMin, over && !(onlyHeadings(cur) && tok+b.tokens <= opt.Ceiling):
				flush()
				var carry []block
				var carried int
				if !boundary {
					carry, carried = overlapTail(cur, opt.Overlap)
				}
				if carried+b.tokens > opt.Ceiling {
					carry, carried = nil, 0
				}
				cur, tok = carry, carried
			}
		}
		cur = append(cur, b)
		tok += b.tokens
	}
	flush()
	return out
}

func onlyHeadings(bs []block) bool {
	for _, b := range bs {
		if b.kind != kHeading {
			return false
		}
	}
	return true
}

// overlapTail returns the trailing whole paragraph blocks that fit the budget.
// Fences, tables and headings are never repeated.
func overlapTail(cur []block, budget int) ([]block, int) {
	var total, from int
	from = len(cur)
	for i := len(cur) - 1; i >= 0; i-- {
		b := cur[i]
		if b.kind != kPara || total+b.tokens > budget {
			break
		}
		total += b.tokens
		from = i
	}
	if from == len(cur) {
		return nil, 0
	}
	return append([]block(nil), cur[from:]...), total
}
