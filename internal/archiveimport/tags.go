package archiveimport

import (
	"bytes"
	"regexp"
	"strings"

	"gopkg.in/yaml.v3"

	"noteroot/internal/frontmatter"
)

// maxTags bounds the tags one imported note gets, so a body full of
// hashtags cannot bloat the frontmatter or the index.
const maxTags = 100

// tagAliases are frontmatter keys other applications use for what noteroot
// calls `tags`. Their values move into `tags` and the key is dropped.
var tagAliases = map[string]bool{"tag": true, "keywords": true, "labels": true}

// inlineTagRe finds a #hashtag at the start of a line or after white space.
// A heading ("# Title") has a space after the hash and a link anchor
// ("(#section)") has a parenthesis before it; neither matches. The tag needs
// a letter, so issue numbers like #123 are left alone.
var inlineTagRe = regexp.MustCompile(`(?:^|\s)#([\p{L}\p{N}_][\p{L}\p{N}_/-]*)`)

var (
	tagSplitRe = regexp.MustCompile(`[,\s]+`)
	letterRe   = regexp.MustCompile(`\p{L}`)
	codeSpanRe = regexp.MustCompile("`+[^`\n]*`+")
	hexRe      = regexp.MustCompile(`^[0-9A-Fa-f]+$`)
	digitRe    = regexp.MustCompile(`\d`)
)

// ConvertFrontmatter turns the tags another notebook application wrote into
// noteroot's form: a `tags` list in the frontmatter. It reads the keys
// `tags`, `tag`, `keywords` and `labels` (a list, or a text split at commas
// and white space; a leading `#` is dropped) and the #hashtags of the body
// (not inside code), merges them without duplicates (case-insensitive, the
// first spelling wins), writes them as `tags` and removes the alias keys.
// Everything else in the frontmatter keeps its order and comments, and the
// body is not touched. A note that already has what it should, a frontmatter
// that is not valid YAML or not a mapping, and a note without tags come back
// unchanged: nothing is guessed and nothing is lost.
func ConvertFrontmatter(text string) string {
	src := []byte(text)
	block, body, hasBlock := frontmatter.Split(src)
	doc := frontmatter.Parse(src)
	var root yaml.Node
	if hasBlock {
		if err := yaml.Unmarshal(block, &root); err != nil || len(root.Content) != 1 || root.Content[0].Kind != yaml.MappingNode {
			if len(bytes.TrimSpace(block)) != 0 {
				return text
			}
			root = yaml.Node{}
		}
	}
	var seen []string
	add := func(raw string, limit bool) {
		t := cleanTag(raw)
		if t == "" || (limit && len(seen) >= maxTags) {
			return
		}
		for _, have := range seen {
			if strings.EqualFold(have, t) {
				return
			}
		}
		seen = append(seen, t)
	}
	hasAlias := false
	var mapping *yaml.Node
	if len(root.Content) == 1 {
		mapping = root.Content[0]
		for i := 0; i+1 < len(mapping.Content); i += 2 {
			key := mapping.Content[i].Value
			if key == "tags" || tagAliases[key] {
				hasAlias = hasAlias || tagAliases[key]
				items, ok := nodeTags(mapping.Content[i+1])
				if !ok {
					return text // a list of lists or a mapping: not something to guess at
				}
				for _, t := range items {
					add(t, false)
				}
			}
		}
	}
	explicit := len(seen)
	for _, t := range inlineTags(string(body)) {
		add(t, true)
	}
	if len(seen) == 0 {
		return text
	}
	if !hasAlias && len(seen) == explicit && sameStrings(seen, frontmatter.Strings(doc.Meta, "tags")) && isList(doc.Meta["tags"]) {
		return text
	}
	seq := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, t := range seen {
		seq.Content = append(seq.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: t})
	}
	if mapping == nil {
		mapping = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{mapping}}
	}
	setTags(mapping, seq)
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if err := enc.Encode(&root); err != nil {
		return text
	}
	_ = enc.Close()
	block = []byte("---\n" + out.String() + "---\n")
	if bytes.Contains(src[:min(len(src), 200)], []byte("\r\n")) {
		block = bytes.ReplaceAll(block, []byte("\n"), []byte("\r\n"))
	}
	return string(block) + string(body)
}

// setTags puts seq under `tags` (where the first tag-like key was, else at
// the end) and drops the alias keys.
func setTags(mapping, seq *yaml.Node) {
	kept := make([]*yaml.Node, 0, len(mapping.Content)+2)
	placed := false
	for i := 0; i+1 < len(mapping.Content); i += 2 {
		k, v := mapping.Content[i], mapping.Content[i+1]
		switch {
		case k.Value == "tags" || tagAliases[k.Value]:
			if !placed {
				kept = append(kept, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tags", HeadComment: k.HeadComment, LineComment: k.LineComment}, seq)
				placed = true
			}
		default:
			kept = append(kept, k, v)
		}
	}
	if !placed {
		kept = append(kept, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "tags"}, seq)
	}
	mapping.Content = kept
}

func isList(v any) bool {
	_, ok := v.([]any)
	return ok
}

// nodeTags reads the tag texts of a frontmatter value: each list element is
// one tag; a plain text is split at commas and white space.
func nodeTags(n *yaml.Node) ([]string, bool) {
	switch n.Kind {
	case yaml.SequenceNode:
		var out []string
		for _, e := range n.Content {
			if e.Kind != yaml.ScalarNode {
				return nil, false
			}
			if e.Tag != "!!null" {
				out = append(out, e.Value)
			}
		}
		return out, true
	case yaml.ScalarNode:
		if n.Tag == "!!null" {
			return nil, true
		}
		return tagSplitRe.Split(strings.TrimSpace(n.Value), -1), true
	}
	return nil, false
}

// cleanTag drops the leading `#` and surrounding white space or separators;
// an empty result means "not a tag".
func cleanTag(raw string) string {
	t := strings.Trim(strings.TrimSpace(raw), "#")
	t = strings.TrimRight(t, "/-")
	if t == "" || strings.ContainsAny(t, "\r\n") {
		return ""
	}
	return t
}

// inlineTags returns the #hashtags of a note body in order of appearance,
// leaving out fenced code, code spans and tags that are only digits.
func inlineTags(body string) []string {
	var out []string
	fence := ""
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			continue // indented code (a list item's text is rare enough to give up)
		}
		trimmed := strings.TrimLeft(line, " \t")
		if marker := fenceMarker(trimmed); marker != "" {
			switch {
			case fence == "":
				fence = marker
			case strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]+" \t\r") == "":
				fence = "" // a closing fence has no text after the marks
			}
			continue
		}
		if fence != "" {
			continue
		}
		line = codeSpanRe.ReplaceAllString(line, " ")
		for _, m := range inlineTagRe.FindAllStringSubmatch(line, -1) {
			if letterRe.MatchString(m[1]) && !isColour(m[1]) {
				out = append(out, m[1])
			}
		}
	}
	return out
}

// isColour: a CSS hex colour (#ff0000, #1a2) is not a tag.
func isColour(t string) bool {
	switch len(t) {
	case 3, 4, 6, 8:
		return hexRe.MatchString(t) && digitRe.MatchString(t)
	}
	return false
}

// fenceMarker returns the opening fence characters of a code fence line
// (three or more backticks or tildes), or "".
func fenceMarker(trimmed string) string {
	for _, c := range []string{"`", "~"} {
		n := 0
		for n < len(trimmed) && trimmed[n:n+1] == c {
			n++
		}
		if n >= 3 {
			return strings.Repeat(c, n)
		}
	}
	return ""
}

func sameStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
