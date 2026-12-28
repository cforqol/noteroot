// Package save derives, validates and renders the note an AI answer is saved
// as. Everything here is pure: no I/O, no clock, no randomness.
package save

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	maxPathLen     = 200
	maxPathDepth   = 5
	maxSlug        = 40
	maxQuestion    = 500
	maxModel       = 256
	maxSources     = 50
	maxOutputBytes = 256 << 10
)

var (
	pathRe     = regexp.MustCompile(`^ai/[a-z0-9._-]+(/[a-z0-9._-]+)*$`)
	runIDRe    = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,64}$`)
	citationRe = regexp.MustCompile(`\(([^():\s]+):(\d+)(?:-(\d+))?\)`)
	nonSlugRe  = regexp.MustCompile(`[^a-z0-9]+`)
	nonRunRe   = regexp.MustCompile(`[^a-z0-9]+`)
)

// Path derives the vault path for a saved answer. n>1 disambiguates
// collisions. The result always satisfies ValidatePath.
func Path(day time.Time, question, runID string, n int) string {
	slug := nonSlugRe.ReplaceAllString(strings.ToLower(question), "-")
	if len(slug) > maxSlug {
		slug = slug[:maxSlug]
	}
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "answer"
	}
	run := nonRunRe.ReplaceAllString(strings.ToLower(runID), "")
	if len(run) > 8 {
		run = run[:8]
	}
	if run == "" {
		run = "run"
	}
	p := "ai/" + day.Format("2006-01-02") + "-" + slug + "-" + run
	if n > 1 {
		p += "-" + strconv.Itoa(n)
	}
	return p + ".md"
}

// ValidatePath reports whether p is an acceptable save target. Errors never
// echo p.
func ValidatePath(p string) error {
	switch {
	case p == "":
		return errors.New("path is empty")
	case len(p) > maxPathLen:
		return errors.New("path is too long")
	case strings.Contains(p, ".."):
		return errors.New("path must not contain '..'")
	case strings.Contains(p, `\`):
		return errors.New("path must not contain backslashes")
	case strings.Contains(p, "//"):
		return errors.New("path must not contain empty segments")
	case strings.HasPrefix(p, "/"):
		return errors.New("path must be relative")
	case strings.Contains(p, "%"):
		return errors.New("path must not contain '%'")
	case !strings.HasSuffix(p, ".md"):
		return errors.New("path must end in .md")
	case !pathRe.MatchString(p):
		return errors.New("path must be under ai/ and use only a-z, 0-9, '.', '_', '-'")
	}
	segs := strings.Split(p, "/")
	if len(segs) > maxPathDepth {
		return errors.New("path is nested too deeply")
	}
	for _, s := range segs {
		if strings.HasPrefix(s, ".") {
			return errors.New("path segments must not start with '.'")
		}
	}
	return nil
}

// Confidence grades how well answer is cited against the retrieved paths:
// "grounded" when every substantive paragraph carries a valid citation,
// "partial" when some do, else "speculative".
func Confidence(answer string, retrieved map[string]bool) string {
	total, cited := 0, 0
	for _, para := range paragraphs(answer) {
		total++
		if hasCitation(para, retrieved) {
			cited++
		}
	}
	switch {
	case total > 0 && cited == total:
		return "grounded"
	case cited > 0:
		return "partial"
	}
	return "speculative"
}

func hasCitation(para string, retrieved map[string]bool) bool {
	for _, m := range citationRe.FindAllStringSubmatch(para, -1) {
		if !retrieved[m[1]] {
			continue
		}
		if _, err := strconv.Atoi(m[2]); err != nil {
			continue
		}
		if m[3] != "" {
			if _, err := strconv.Atoi(m[3]); err != nil {
				continue
			}
		}
		return true
	}
	return false
}

// paragraphs splits text into blank-line separated blocks, keeping fenced
// code intact and dropping blocks that are only headings, rules or code.
func paragraphs(text string) []string {
	var blocks [][]string
	var cur []string
	inFence := false
	flush := func() {
		if len(cur) > 0 {
			blocks = append(blocks, cur)
			cur = nil
		}
	}
	for _, ln := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		t := strings.TrimSpace(ln)
		if isFence(t) {
			inFence = !inFence
		} else if t == "" && !inFence {
			flush()
			continue
		}
		cur = append(cur, ln)
	}
	flush()

	var out []string
	for _, b := range blocks {
		if !ignorable(b) {
			out = append(out, strings.Join(b, "\n"))
		}
	}
	return out
}

// isRule reports a markdown thematic break: 3+ of one of - * _ and spaces.
func isRule(ln string) bool {
	t := strings.TrimSpace(ln)
	if len(t) < 3 || strings.IndexByte("-*_", t[0]) < 0 {
		return false
	}
	n := 0
	for i := 0; i < len(t); i++ {
		switch t[i] {
		case t[0]:
			n++
		case ' ':
		default:
			return false
		}
	}
	return n >= 3
}

func isFence(t string) bool {
	return strings.HasPrefix(t, "```") || strings.HasPrefix(t, "~~~")
}

func ignorable(lines []string) bool {
	first := strings.TrimSpace(lines[0])
	last := strings.TrimSpace(lines[len(lines)-1])
	if isFence(first) && (len(lines) == 1 || isFence(last)) {
		return true
	}
	for _, ln := range lines {
		if !strings.HasPrefix(strings.TrimSpace(ln), "#") && !isRule(ln) {
			return false
		}
	}
	return true
}

// Source is one retrieved span the answer drew on.
type Source struct {
	Path     string
	From, To int
	ETag     string
}

// Note is everything Build renders.
type Note struct {
	Model       string
	GeneratedAt time.Time
	RunID       string
	Question    string
	Confidence  string
	Sources     []Source
	Answer      string
}

// Build renders the note: a YAML frontmatter block, then the answer.
func Build(n Note) ([]byte, error) {
	switch n.Confidence {
	case "grounded", "partial", "speculative":
	default:
		return nil, errors.New("confidence must be grounded, partial or speculative")
	}
	if err := validModel(n.Model); err != nil {
		return nil, err
	}
	if !runIDRe.MatchString(n.RunID) {
		return nil, errors.New("invalid run id")
	}

	sum := sha256.Sum256([]byte(n.Question))
	root := &yaml.Node{Kind: yaml.MappingNode}
	add := func(k string, v *yaml.Node) {
		root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
	}
	add("source", qstr("ai"))
	add("model", qstr(n.Model))
	add("generated_at", qstr(n.GeneratedAt.UTC().Format(time.RFC3339)))
	add("run_id", qstr(n.RunID))
	add("prompt_hash", qstr(hex.EncodeToString(sum[:])))
	add("question", qstr(cleanQuestion(n.Question)))
	add("retrieved_from", sourcesNode(n.Sources))
	add("confidence", qstr(n.Confidence))
	add("tags", &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{qstr("ai-unreviewed")}})

	var buf bytes.Buffer
	buf.WriteString("---\n")
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(root); err != nil {
		return nil, errors.New("cannot encode frontmatter")
	}
	if err := enc.Close(); err != nil {
		return nil, errors.New("cannot encode frontmatter")
	}
	buf.WriteString("---\n\n")
	buf.WriteString(strings.TrimSpace(n.Answer))
	buf.WriteString("\n")
	if buf.Len() > maxOutputBytes {
		return nil, errors.New("note is too large")
	}
	return buf.Bytes(), nil
}

func qstr(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: s}
}

func intNode(i int) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(i)}
}

func sourcesNode(src []Source) *yaml.Node {
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if len(src) == 0 {
		seq.Style = yaml.FlowStyle
		return seq
	}
	seen := map[Source]bool{}
	for _, s := range src {
		if len(seq.Content) >= maxSources {
			break
		}
		if seen[s] {
			continue
		}
		seen[s] = true
		m := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		key := func(k string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k} }
		m.Content = append(m.Content,
			key("path"), qstr(s.Path),
			key("lines"), &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Style: yaml.FlowStyle, Content: []*yaml.Node{intNode(s.From), intNode(s.To)}},
			key("etag"), qstr(s.ETag),
		)
		seq.Content = append(seq.Content, m)
	}
	return seq
}

func isBreak(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) ||
		r == '\u2028' || r == '\u2029' || r == '\u0085'
}

func validModel(m string) error {
	if len(m) > maxModel {
		return errors.New("model is too long")
	}
	if !utf8.ValidString(m) {
		return errors.New("model is not valid UTF-8")
	}
	for _, r := range m {
		if r == '\n' || r == '\r' || r == '\u2028' || r == '\u2029' || r == '\u0085' || unicode.IsControl(r) {
			return errors.New("model must be a single line")
		}
	}
	return nil
}

// cleanQuestion flattens q to one line of at most maxQuestion bytes.
func cleanQuestion(q string) string {
	var b strings.Builder
	space := true // swallows leading whitespace
	for _, r := range q {
		if isBreak(r) {
			if !space {
				b.WriteByte(' ')
			}
			space = true
			continue
		}
		b.WriteRune(r)
		space = false
	}
	s := strings.TrimSpace(b.String())
	if len(s) > maxQuestion {
		cut := maxQuestion
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = strings.TrimSpace(s[:cut])
	}
	return s
}
