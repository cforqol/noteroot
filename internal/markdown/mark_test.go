package markdown

import (
	"strings"
	"testing"
)

func TestRender_mark(t *testing.T) {
	cases := []struct{ src, want string }{
		{"a ==b== c\n", "<p>a <mark>b</mark> c</p>"},
		{"==a **b** c==\n", "<p><mark>a <strong>b</strong> c</mark></p>"},
		{"[==x==](http://e.org)\n", `<mark>x</mark></a>`},
		{"- ==item==\n", "<mark>item</mark>"},
		{"# ==T==\n", "<mark>T</mark></h1>"},
	}
	for _, c := range cases {
		if out := render(t, c.src); !strings.Contains(out, c.want) {
			t.Errorf("%q: want %q in\n%s", c.src, c.want, out)
		}
	}
}

func TestRender_mark_staysLiteral(t *testing.T) {
	for _, src := range []string{
		"a == b == c\n",         // spaces on both sides
		"x === y === z\n",       // a run of three
		"`==code==`\n",          // code span
		"```\n==block==\n```\n", // code block
		"==unclosed\n",
		"Title\n=====\n", // a setext underline
	} {
		if out := render(t, src); strings.Contains(out, "<mark>") {
			t.Errorf("%q must not produce a mark:\n%s", src, out)
		}
	}
	if out := render(t, "a ==b== c\n"); strings.Contains(out, "data-sl") {
		t.Errorf("source lines are opt-in:\n%s", out)
	}
}

func TestRenderWith_sourceLines(t *testing.T) {
	src := "# Head\n\nfirst\nsecond\n\n- tight one\n- tight two\n\n1. loose one\n\n   para\n\n> quoted\n> text\n\n```\ncode\n```\n\n| a | b |\n|---|---|\n| 1 | 2 |\n"
	out, err := New().RenderWith([]byte(src), Options{SourceLines: true})
	if err != nil {
		t.Fatal(err)
	}
	got := string(out)
	for _, want := range []string{
		`<h1 id="head" data-sl="0-0">`,
		`<p data-sl="2-3">first`,
		`<li data-sl="5-5">tight one`,
		`<li data-sl="6-6">tight two`,
		`<p data-sl="8-8">loose one`,
		`<p data-sl="10-10">para`,
		`<p data-sl="12-13">quoted`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Contains(got, "<td data-sl") || strings.Contains(got, "<pre data-sl") {
		t.Errorf("code and tables carry no source lines:\n%s", got)
	}
}

func TestRenderWith_sourceLines_inputCannotForgeTheAttribute(t *testing.T) {
	out, err := New().RenderWith([]byte("<p data-sl=\"9-9\" onclick=\"x()\">raw</p>\n"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "data-sl") || strings.Contains(string(out), "onclick") {
		t.Errorf("raw html attributes must not survive: %s", out)
	}
}

func TestRenderWith_sourceLines_rawHTMLCannotSetItEither(t *testing.T) {
	out, err := New().RenderWith([]byte("<p data-sl=\"9-9\">raw</p>\n"), Options{SourceLines: true})
	if err != nil {
		t.Fatal(err)
	}
	// goldmark drops raw html blocks unless unsafe is on; whatever is left carries no forged tag.
	if strings.Contains(string(out), `data-sl="9-9"`) {
		t.Errorf("a note cannot forge a source line tag: %s", out)
	}
}
