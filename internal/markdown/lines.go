package markdown

import (
	"strconv"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

// Source lines (#362): with Options.SourceLines every paragraph, heading and
// tight list item gets data-sl="first-last", the 0-based, inclusive lines of
// the rendered text in the markdown it was rendered from. The reader uses it to
// find the part of the source a selection belongs to, so a highlight lands on
// the right occurrence of repeated text. Table cells, code and the like carry
// none (a selection there is not highlighted). The count is of the text handed
// to Render, which normalizeTables leaves line for line.

type sourceLines struct{}

// attrSL is the attribute name; the sanitizer allows it on p, li and headings.
const attrSL = "data-sl"

func (t *sourceLines) Transform(doc *ast.Document, reader text.Reader, pc parser.Context) {
	src := reader.Source()
	starts := lineStarts(src)
	lineOf := func(off int) int {
		lo, hi := 0, len(starts)-1
		for lo < hi {
			mid := (lo + hi + 1) / 2
			if starts[mid] <= off {
				lo = mid
			} else {
				hi = mid - 1
			}
		}
		return lo
	}
	span := func(n ast.Node) (string, bool) {
		lines := n.Lines()
		if lines == nil || lines.Len() == 0 {
			return "", false
		}
		first := lines.At(0)
		last := lines.At(lines.Len() - 1)
		end := last.Stop - 1
		if end < last.Start {
			end = last.Start
		}
		return strconv.Itoa(lineOf(first.Start)) + "-" + strconv.Itoa(lineOf(end)), true
	}
	_ = ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n.Kind() {
		case ast.KindParagraph, ast.KindHeading:
			if v, ok := span(n); ok {
				n.SetAttributeString(attrSL, []byte(v))
			}
		case ast.KindListItem:
			// A tight item holds its text in a TextBlock, which has no tag of its own.
			var first, last ast.Node
			for c := n.FirstChild(); c != nil; c = c.NextSibling() {
				if c.Kind() != ast.KindTextBlock {
					continue
				}
				if first == nil {
					first = c
				}
				last = c
			}
			if first == nil {
				break
			}
			a, ok1 := span(first)
			b, ok2 := span(last)
			if !ok1 || !ok2 {
				break
			}
			from, _, _ := splitSpan(a)
			_, to, _ := splitSpan(b)
			n.SetAttributeString(attrSL, []byte(strconv.Itoa(from)+"-"+strconv.Itoa(to)))
		}
		return ast.WalkContinue, nil
	})
}

func splitSpan(s string) (int, int, bool) {
	for i := 0; i < len(s); i++ {
		if s[i] == '-' {
			a, err1 := strconv.Atoi(s[:i])
			b, err2 := strconv.Atoi(s[i+1:])
			return a, b, err1 == nil && err2 == nil
		}
	}
	return 0, 0, false
}

func lineStarts(src []byte) []int {
	starts := []int{0}
	for i, b := range src {
		if b == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

type sourceLinesExtension struct{}

func (e *sourceLinesExtension) Extend(m goldmark.Markdown) {
	m.Parser().AddOptions(parser.WithASTTransformers(util.Prioritized(&sourceLines{}, 900)))
}
