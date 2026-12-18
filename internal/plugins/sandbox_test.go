package plugins

import (
	"strings"
	"testing"
	"time"
)

// sandboxCmd loads a plugin whose only command, "go", runs body, with a
// short command timeout so a missing guard fails the test, not the run.
func sandboxCmd(t *testing.T, body string) *fixture {
	t.Helper()
	f := newFixture(t, "test", printManifest, `register_command("go", function() `+body+` end)`)
	f.ensure(t)
	f.plugin(t).cmdTimeout = 2 * time.Second
	return f
}

// A table that contains itself (or nests absurdly deep) must come back
// as a plugin error, not recurse the host's Go stack to a fatal overflow.
func TestSandboxCyclicAndDeepTablesAreErrors(t *testing.T) {
	for name, body := range map[string]string{
		"cycle return": `local t = {} t.a = t return t`,
		"deep return":  `local t = {} for i = 1, 100000 do t = {t} end return t`,
		"cycle panel":  `local t = {} t.a = t ui.set_panel("p", t) return 1`,
		"cycle write":  `local m = {} m.m = m note.write("x.md", {content = "c", meta = m}) return 1`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "test", `name = "test"
version = "0.1.0"
permissions = ["note:write", "ui:write"]
`, `register_command("go", function() `+body+` end)`)
			f.ensure(t)
			f.plugin(t).cmdTimeout = 2 * time.Second
			if _, err := f.run(t, "go", ""); err == nil {
				t.Fatal("want an error")
			}
		})
	}
}

func TestSandboxStringRepIsBounded(t *testing.T) {
	f := sandboxCmd(t, `return #string.rep("x", 1073741824)`)
	_, err := f.run(t, "go", "")
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("want a too-large error, got %v", err)
	}
	ok := sandboxCmd(t, `return #string.rep("ab", 1000, ",")`)
	if v, err := ok.run(t, "go", ""); err != nil || v != float64(2*1000+999) {
		t.Fatalf("small rep = %v, %v", v, err)
	}
}

// Backtracking patterns run inside one Go call the VM context cannot
// interrupt, so they are refused up front instead of wedging the plugin.
func TestSandboxPathologicalPatternsRefused(t *testing.T) {
	for name, body := range map[string]string{
		"find":   `return tostring(("a"):rep(20000):find(".-.-.-b"))`,
		"match":  `return tostring(("a"):rep(20000):match(".-.-.-b"))`,
		"gsub":   `return tostring(("a"):rep(20000):gsub(".-.-.-b", ""))`,
		"gmatch": `for _ in ("a"):rep(20000):gmatch(".-.-.-b") do end return 1`,
		"long":   `return tostring(("a"):find(("a"):rep(5000)))`,
	} {
		t.Run(name, func(t *testing.T) {
			f := sandboxCmd(t, body)
			start := time.Now()
			_, err := f.run(t, "go", "")
			if err == nil || !strings.Contains(err.Error(), "pattern") {
				t.Fatalf("want a pattern error, got %v", err)
			}
			if time.Since(start) > time.Second {
				t.Fatalf("took %v", time.Since(start))
			}
		})
	}
	f := sandboxCmd(t, `local s = "  hi there  " local a = s:match("^%s*(.-)%s*$")
local n = 0 for w in ("a b c"):gmatch("%a+") do n = n + 1 end
local r = ("x-y"):gsub("%-", "+")
return a .. n .. r .. tostring(("abc"):find("b", 1, true))`)
	if v, err := f.run(t, "go", ""); err != nil || v != "hi there3x+y2" {
		t.Fatalf("ordinary patterns = %v, %v", v, err)
	}
}

// Memory has no VM-level limit; the invocation watchdog tears down a
// plugin that retains more than the allowance.
func TestSandboxMemoryBombIsStopped(t *testing.T) {
	old := memoryAllowance
	memoryAllowance = 48 << 20
	t.Cleanup(func() { memoryAllowance = old })
	f := sandboxCmd(t, `local t = {} for i = 1, 1000000 do t[i] = string.rep("x", 1000000) .. i end return 1`)
	f.plugin(t).cmdTimeout = 20 * time.Second
	start := time.Now()
	_, err := f.run(t, "go", "")
	if err == nil || !strings.Contains(err.Error(), "memory") {
		t.Fatalf("want a memory error, got %v", err)
	}
	if time.Since(start) > 15*time.Second {
		t.Fatalf("took %v", time.Since(start))
	}
	if f.plugin(t).L == nil {
		t.Fatal("plugin should be rebuilt after teardown")
	}
}
