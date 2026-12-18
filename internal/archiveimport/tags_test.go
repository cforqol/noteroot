package archiveimport

import (
	"strings"
	"testing"

	"noteroot/internal/frontmatter"
)

func tagsOf(t *testing.T, text string) []string {
	t.Helper()
	return frontmatter.Strings(frontmatter.Parse([]byte(text)).Meta, "tags")
}

func TestConvertFrontmatter(t *testing.T) {
	cases := []struct {
		name string
		in   string
		tags []string
		same bool // the text must come back byte for byte
	}{
		{"no tags at all", "# Title\n\nplain text\n", nil, true},
		{"a clean list is left alone", "---\ntitle: A\ntags:\n  - a\n  - b\n---\nbody\n", []string{"a", "b"}, true},
		{"a text of tags is split at commas and spaces", "---\ntitle: A\ntags: one, two three\n---\nbody\n", []string{"one", "two", "three"}, false},
		{"hash signs and duplicates are dropped", "---\ntags: [\"#a\", A, b]\n---\nbody\n", []string{"a", "b"}, false},
		{"alias keys move into tags", "---\ntitle: A\nkeywords: x, y\ntag: z\nlabels: [w]\n---\nbody\n", []string{"x", "y", "z", "w"}, false},
		{"inline hashtags are added", "---\ntags: [a]\n---\nsome #b text\n#c at the start\n", []string{"a", "b", "c"}, false},
		{"inline hashtags without a block create one", "text #idea and #todo/now\n", []string{"idea", "todo/now"}, false},
		{"headings, anchors, numbers and urls are not tags", "# Heading\n## Two\nsee [x](#anchor) issue #123 http://a/b#frag\n", nil, true},
		{"code is not searched", "```\n#in-fence\n```\n~~~\n#in-tilde\n~~~\n`#span` and #real\n", []string{"real"}, false},
		{"a longer fence closes only with itself", "````\n```\n#hidden\n````\n#shown\n", []string{"shown"}, false},
		{"unicode tags", "#café and #日本語\n", []string{"café", "日本語"}, false},
		{"trailing separators are trimmed", "#a/ and #b-\n", []string{"a", "b"}, false},
		{"a changed list is rewritten", "---\ntags: [a, b]\n---\n#c\n", []string{"a", "b", "c"}, false},
		{"a list that differs from the clean one is rewritten", "---\ntags: [\"#a\", b]\n---\nbody\n", []string{"a", "b"}, false},
		{"a null tags value gives none", "---\ntags:\n---\n#c\n", []string{"c"}, false},
		{"a null element is skipped", "---\ntags: [a, ~, b]\n---\nbody\n", []string{"a", "b"}, false},
		{"a fence with an info string does not close a fence", "```\n```go\n#hidden\n```\n#shown\n", []string{"shown"}, false},
		{"a mapping as tags is left alone", "---\ntags: {a: b}\n---\n#c\n", nil, true},
		{"a list of lists is left alone", "---\ntags: [[a], b]\n---\n#c\n", []string{"b"}, true},
		{"colours are not tags", "color #ff0000 and #1a2 and #facade\n", []string{"facade"}, false},
		{"indented code is not searched", "text\n\n    #indented\n\t#tabbed\n#real\n", []string{"real"}, false},
		{"longer code spans are skipped", "``#a`b`` #c\n", []string{"c"}, false},
		{"a line break inside a tag is refused", "---\ntags: [\"a\\nb\", c]\n---\nbody\n", []string{"c"}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := ConvertFrontmatter(c.in)
			if c.same && got != c.in {
				t.Fatalf("changed:\n%s", got)
			}
			if !equalStrings(tagsOf(t, got), c.tags) {
				t.Fatalf("tags = %v, want %v\n%s", tagsOf(t, got), c.tags, got)
			}
			if again := ConvertFrontmatter(got); again != got {
				t.Fatalf("not idempotent:\n%s\n---\n%s", got, again)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) == 0 && len(b) == 0 {
		return true
	}
	return sameStrings(a, b)
}

func TestConvertFrontmatter_keepsTheRestOfTheBlockAndTheBody(t *testing.T) {
	in := "---\n# a comment\nid: 01ARZ3NDEKTSV4RRFFQ69G5FAV\ntitle: \"Hello: world\"\nkeywords: x\ncreated: 2024-01-02\n---\n\nBody #y\n\n- list\n"
	got := ConvertFrontmatter(in)
	for _, want := range []string{"# a comment", "id: 01ARZ3NDEKTSV4RRFFQ69G5FAV", "title: \"Hello: world\"", "created: 2024-01-02", "\nBody #y\n\n- list\n"} {
		if !strings.Contains(got, want) {
			t.Fatalf("lost %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "keywords") {
		t.Fatalf("alias key kept:\n%s", got)
	}
	// tags take the place of the first tag-like key, in key order
	if strings.Index(got, "tags:") < strings.Index(got, "title:") || strings.Index(got, "tags:") > strings.Index(got, "created:") {
		t.Fatalf("tags moved:\n%s", got)
	}
	if !equalStrings(tagsOf(t, got), []string{"x", "y"}) {
		t.Fatalf("tags = %v", tagsOf(t, got))
	}
	if fm := frontmatter.Parse([]byte(got)); fm.Title != "Hello: world" {
		t.Fatalf("frontmatter damaged: %+v", fm)
	}
}

func TestConvertFrontmatter_refusesWhatItCannotReadSafely(t *testing.T) {
	for name, in := range map[string]string{
		"invalid yaml":      "---\ntags: [a\ntitle: : :\n---\n#tag body\n",
		"not a mapping":     "---\n- a\n- b\n---\n#tag body\n",
		"a scalar document": "---\njust text\n---\n#tag\n",
	} {
		t.Run(name, func(t *testing.T) {
			if got := ConvertFrontmatter(in); got != in {
				t.Fatalf("changed:\n%s", got)
			}
		})
	}
}

func TestConvertFrontmatter_anUnterminatedBlockIsBodyAndStaysIntact(t *testing.T) {
	in := "---\ntags: a\n\n#tag body\n"
	got := ConvertFrontmatter(in)
	if !strings.HasSuffix(got, in) || !equalStrings(tagsOf(t, got), []string{"tag"}) {
		t.Fatalf("got:\n%s", got)
	}
}

func TestConvertFrontmatter_aForeignIdDoesNotStopTheConversion(t *testing.T) {
	got := ConvertFrontmatter("---\nid: 42\ntags: a b\n---\nbody\n")
	if !equalStrings(tagsOf(t, got), []string{"a", "b"}) || !strings.Contains(got, "id: 42") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestConvertFrontmatter_emptyBlockGetsTags(t *testing.T) {
	got := ConvertFrontmatter("---\n---\nbody #a\n")
	if !equalStrings(tagsOf(t, got), []string{"a"}) || !strings.HasSuffix(got, "---\nbody #a\n") {
		t.Fatalf("got:\n%s", got)
	}
}

func TestConvertFrontmatter_capsTheNumberOfTags(t *testing.T) {
	var b strings.Builder
	for i := 0; i < maxTags+50; i++ {
		b.WriteString("#t")
		b.WriteString(strings.Repeat("x", i%7))
		b.WriteString(string(rune('a' + i%26)))
		b.WriteString(strings.Repeat("y", i/26))
		b.WriteString(" ")
	}
	got := ConvertFrontmatter(b.String())
	if n := len(tagsOf(t, got)); n != maxTags {
		t.Fatalf("tags = %d, want %d", n, maxTags)
	}
}

func TestConvertFrontmatter_crlf(t *testing.T) {
	got := ConvertFrontmatter("---\r\ntags: a, b\r\n---\r\nbody\r\n")
	if !equalStrings(tagsOf(t, got), []string{"a", "b"}) {
		t.Fatalf("tags = %v\n%q", tagsOf(t, got), got)
	}
	if strings.Contains(strings.ReplaceAll(got, "\r\n", ""), "\n") {
		t.Fatalf("mixed line endings: %q", got)
	}
}

func TestConvertFrontmatter_theCapLimitsOnlyInlineTags(t *testing.T) {
	var list []string
	for i := 0; i < maxTags+20; i++ {
		list = append(list, "t"+strings.Repeat("x", i/26)+string(rune('a'+i%26)))
	}
	got := ConvertFrontmatter("---\ntags: [" + strings.Join(list, ", ") + "]\n---\n#extra\n")
	if n := len(tagsOf(t, got)); n != maxTags+20 {
		t.Fatalf("explicit tags were cut: %d", n)
	}
}
