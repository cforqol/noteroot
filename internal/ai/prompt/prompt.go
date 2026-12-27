// Package prompt assembles the model input: a versioned system prompt and a
// user message in which retrieved note text is delimited as DATA.
package prompt

import (
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"fmt"
	"html"
	"regexp"
	"strings"

	"noteroot/internal/ai/store"
)

// Version names the system prompt revision (system_v1.txt).
const Version = "v1"

// System is the versioned system prompt.
//
//go:embed system_v1.txt
var System string

// Hash is the sha256 (hex) of the system prompt, recorded per run.
func Hash() string {
	sum := sha256.Sum256([]byte(System))
	return hex.EncodeToString(sum[:])
}

// tagRe matches the opening or closing delimiter tags, with any spacing.
var tagRe = regexp.MustCompile(`(?i)<\s*(/?)\s*(note|question)\b`)

// defuse makes delimiter tags in untrusted text inert (a zero width space
// after the angle bracket), so text cannot close or forge a block.
func defuse(s string) string {
	return tagRe.ReplaceAllString(s, "<\u200b${1}${2}")
}

// Build returns the user message: every chunk in a note block, then the
// question block.
func Build(question string, chunks []store.Chunk) string {
	var b strings.Builder
	if len(chunks) == 0 {
		b.WriteString("No notes were retrieved for this question.\n\n")
	}
	for _, c := range chunks {
		fmt.Fprintf(&b, "<note path=\"%s\" lines=\"%d-%d\">\n%s\n</note>\n\n",
			html.EscapeString(c.Path), c.LineStart, c.LineEnd, defuse(c.Text))
	}
	b.WriteString("<question>\n")
	b.WriteString(defuse(question))
	b.WriteString("\n</question>")
	return b.String()
}

// Tokens estimates the token count of the prompt parts (4 bytes per token).
func Tokens(parts ...string) int {
	n := 0
	for _, p := range parts {
		n += (len(p) + 3) / 4
	}
	return n
}
