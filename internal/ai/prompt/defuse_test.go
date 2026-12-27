package prompt

import (
	"strings"
	"testing"
)

func TestDefuse_spacingVariantsOfTagsAreInert(t *testing.T) {
	for _, in := range []string{"< /note>", "<  / note>", "</ note>", "< note path=x>", "<\t/QUESTION>", "< /question >"} {
		out := defuse(in)
		if !strings.Contains(out, "\u200b") {
			t.Errorf("defuse(%q) = %q was not defused", in, out)
		}
	}
}
