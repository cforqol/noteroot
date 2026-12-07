package version

import (
	"os"
	"strings"
	"testing"
)

func TestSource_matchesVersionFile(t *testing.T) {
	raw, err := os.ReadFile("VERSION")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Source(), strings.TrimSpace(string(raw)); got != want {
		t.Fatalf("Source() = %q, VERSION file = %q", got, want)
	}
}

func TestParse(t *testing.T) {
	cases := []struct {
		in      string
		release string
		build   int
		ok      bool
	}{
		{"0.3.0+12", "0.3.0", 12, true},
		{"0.3.0+12-abcd5", "0.3.0", 12, true},
		{"0.3.0", "0.3.0", 0, true},
		{"1.2.3-dev", "", 0, false},
		{"0.3+4", "", 0, false},
		{"0.3.0+x", "", 0, false},
		{"", "", 0, false},
	}
	for _, c := range cases {
		release, build, ok := Parse(c.in)
		if release != c.release || build != c.build || ok != c.ok {
			t.Errorf("Parse(%q) = %q, %d, %v; want %q, %d, %v", c.in, release, build, ok, c.release, c.build, c.ok)
		}
	}
}

func TestString_defaultsToSource(t *testing.T) {
	old := V
	t.Cleanup(func() { V = old })
	V = ""
	if got := String(); got != Source() {
		t.Fatalf("String() = %q, want the VERSION file %q", got, Source())
	}
	V = "0.3.0+7-abcd5"
	if got := String(); got != "0.3.0+7-abcd5" {
		t.Fatalf("stamped String() = %q", got)
	}
}

func TestBuildNumber(t *testing.T) {
	old := V
	t.Cleanup(func() { V = old })
	V = "0.3.0+7-abcd5"
	if got := BuildNumber(); got != "7" {
		t.Fatalf("BuildNumber() = %q, want 7", got)
	}
	V = "dev"
	if got := BuildNumber(); got != "" {
		t.Fatalf("BuildNumber() for unparsable = %q, want empty", got)
	}
}

func TestSetEnv_exportsAppVariables(t *testing.T) {
	old := V
	t.Cleanup(func() { V = old })
	V = "0.3.0+7-abcd5"
	env := map[string]string{}
	SetEnv(func(k, v string) error { env[k] = v; return nil })
	if env["APP_VERSION"] != "0.3.0+7-abcd5" || env["APP_BUILD_NUMBER"] != "7" {
		t.Fatalf("env = %v", env)
	}
}
