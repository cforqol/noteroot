// Package retrieve builds the context for one question (design 7): a safe
// lexical query, hybrid ranking fused at chunk level with RRF, a per-file cap,
// a relevance floor and a size cap, then a revalidation of every chosen chunk
// against noteroot before anything is handed to the prompt (design 6.4).
package retrieve

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	maxTerms   = 24
	minTermLen = 2
	maxAnchor  = 512
)

var stopwords = func() map[string]bool {
	m := map[string]bool{}
	for _, w := range strings.Fields(`a about above after again all also am an and any are as at be because been before being below
		between both but by can could did do does doing down during each few for from further had has have having he her here hers
		him his how i if in into is it its just me more most my no nor not of off on once only or other our out over own same she
		should so some such than that the their them then there these they this those through to too under until up very was we
		were what when where which while who whom why will with would you your`) {
		m[w] = true
	}
	return m
}()

// FTSQuery turns a question into an FTS5 MATCH expression: lowercase terms of
// letters and digits, stopwords and one-letter terms dropped, each term quoted,
// joined with OR. Because only letters and digits survive, no operator, column
// filter, prefix star, parenthesis or quote can reach MATCH, so the expression
// cannot be a syntax error. It returns "" when nothing is left.
func FTSQuery(q string) string {
	terms := Terms(q)
	for i, t := range terms {
		terms[i] = `"` + t + `"`
	}
	return strings.Join(terms, " OR ")
}

// Terms is the term list behind FTSQuery: distinct, lowercase, at most maxTerms.
func Terms(q string) []string {
	seen := map[string]bool{}
	var terms []string
	for _, w := range strings.FieldsFunc(strings.ToLower(q), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if utf8.RuneCountInString(w) < minTermLen || stopwords[w] || seen[w] {
			continue
		}
		seen[w] = true
		terms = append(terms, w)
		if len(terms) == maxTerms {
			break
		}
	}
	return terms
}

// StripFences removes fenced code (``` or ~~~, an unterminated fence runs to
// the end) from text.
func StripFences(s string) string {
	var out []string
	fence := ""
	for _, ln := range strings.Split(s, "\n") {
		t := strings.TrimSpace(ln)
		switch {
		case fence != "":
			if strings.HasPrefix(t, fence) {
				fence = ""
			}
		case strings.HasPrefix(t, "```"):
			fence = "```"
		case strings.HasPrefix(t, "~~~"):
			fence = "~~~"
		default:
			out = append(out, ln)
		}
	}
	return strings.Join(out, "\n")
}

// ValidAnchor reports whether p is a plain notebook-relative markdown path. An
// anchor is only ever used as query text, never to read a file, but a clean
// shape keeps junk out of the query and the logs.
func ValidAnchor(p string) bool {
	if p == "" || len(p) > maxAnchor || p != path.Clean(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") {
		return false
	}
	if strings.ContainsAny(p, "\\\x00") || strings.ContainsFunc(p, unicode.IsControl) {
		return false
	}
	return strings.EqualFold(path.Ext(p), ".md")
}

// Shape builds the two queries for a question asked from an open note (design
// 7.2): the lexical query gets the question, the note path and the nearest
// heading; the embedding query gets the same with fenced code removed from the
// question, because code tokens drown the meaning of a sentence in a vector.
func Shape(question, anchorPath, anchorHeading string) (lexical, semantic string) {
	extra := ""
	if anchorPath != "" {
		extra += "\n" + anchorPath
	}
	if anchorHeading != "" {
		extra += "\n" + anchorHeading
	}
	return question + extra, StripFences(question) + extra
}
