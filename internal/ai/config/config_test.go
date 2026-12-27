package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const goodSecret = "0123456789abcdef-secret-0123456789abcdef"

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

var baseEnv = map[string]string{
	"AI_PROXY_SECRET": goodSecret,
	"AI_TOKEN_WORK":   "nrt_tokenvalue",
	"AI_HOOK_WORK":    "hooksecret-hooksecret-hooksecret-1234",
}

const minimal = `
[ai]
[[notebook]]
slug = "work"
noteroot_url = "http://127.0.0.1:8080"
token_env = "AI_TOKEN_WORK"
webhook_secret_env = "AI_HOOK_WORK"
`

func parse(t *testing.T, toml string, e map[string]string) (*Config, error) {
	t.Helper()
	return Parse([]byte(toml), env(e))
}

func TestParse_defaultsMatchAppendixA(t *testing.T) {
	c, err := parse(t, minimal, baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	a := c.AI
	if a.Bind != "127.0.0.1:8787" || a.WritablePrefix != "ai/" || a.MaxChunks != 12 ||
		a.MaxInputTokens != 8000 || a.MaxOutputTokens != 2000 || a.DailyRuns != 200 ||
		a.MonthlyUSD != 15 || a.ReconcileMinutes != 5 || a.ChunkCeiling != 1200 {
		t.Errorf("ai defaults = %+v", a)
	}
	if a.Embed.Endpoint != "http://127.0.0.1:11434" || a.Embed.Batch != 32 || a.Embed.AllowRemote || a.Embed.Model == "" {
		t.Errorf("embed defaults = %+v", a.Embed)
	}
	if a.MaxNoteBytes != DefaultMaxNoteBytes || a.Provider != nil {
		t.Errorf("max_note_bytes %d, provider %+v", a.MaxNoteBytes, a.Provider)
	}
	nb := c.Notebooks[0]
	if nb.Token != "nrt_tokenvalue" || nb.WebhookSecret == "" || nb.TokenName != "noteroot-ai" || !nb.HasToken() {
		t.Errorf("notebook = %+v", nb)
	}
	if len(c.Warnings) != 0 {
		t.Errorf("warnings = %v", c.Warnings)
	}
}

func TestParse_allowlistDefaultsToNone(t *testing.T) {
	c, err := parse(t, "[ai]\n", baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Notebooks) != 0 || c.Notebook("work") != nil {
		t.Errorf("notebooks = %+v", c.Notebooks)
	}
}

func TestParse_proxySecretIsMandatory(t *testing.T) {
	for name, e := range map[string]map[string]string{
		"unset": {}, "short": {"AI_PROXY_SECRET": "short"},
	} {
		_, err := parse(t, "[ai]\n", e)
		if err == nil {
			t.Errorf("%s: want error", name)
		} else if strings.Contains(err.Error(), "short") && name == "short" && strings.Contains(err.Error(), "=short") {
			t.Errorf("error repeats the secret: %v", err)
		}
	}
	c, err := parse(t, "[ai]\nproxy_secret_env = \"MY_SECRET\"\n", map[string]string{"MY_SECRET": goodSecret})
	if err != nil || c.ProxySecret != goodSecret {
		t.Errorf("custom env: %v", err)
	}
}

func TestParse_bindMustBeLoopbackOrUnix(t *testing.T) {
	ok := []string{"127.0.0.1:8787", "localhost:9", "[::1]:8787", "127.0.0.5:0", "unix:/run/noteroot-ai/ai.sock"}
	bad := []string{"0.0.0.0:8787", ":8787", "192.168.1.5:8787", "example.com:80", "8787", "unix:relative.sock", "unix:", "127.0.0.1:99999", "[::]:80"}
	for _, b := range ok {
		if _, err := parse(t, "[ai]\nbind = \""+b+"\"\n", baseEnv); err != nil {
			t.Errorf("bind %q refused: %v", b, err)
		}
	}
	for _, b := range bad {
		if _, err := parse(t, "[ai]\nbind = \""+b+"\"\n", baseEnv); err == nil {
			t.Errorf("bind %q accepted", b)
		}
	}
}

func TestParse_embedderLoopbackUnlessOptIn(t *testing.T) {
	for _, ep := range []string{"http://127.0.0.1:11434", "http://localhost:11434", "http://[::1]:8080", "unix:/run/embed.sock"} {
		c, err := parse(t, "[ai.embed]\nendpoint = \""+ep+"\"\n", baseEnv)
		if err != nil || len(c.Warnings) != 0 {
			t.Errorf("%s: err=%v warnings=%v", ep, err, c)
		}
	}
	remote := "http://embed.example.net:11434"
	if _, err := parse(t, "[ai.embed]\nendpoint = \""+remote+"\"\n", baseEnv); err == nil ||
		!strings.Contains(err.Error(), "allow_remote") {
		t.Fatalf("remote embedder without opt-in: %v", err)
	}
	c, err := parse(t, "[ai.embed]\nendpoint = \""+remote+"\"\nallow_remote = true\n", baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Warnings) == 0 || !strings.Contains(c.Warnings[0], "whole notebook") {
		t.Errorf("no startup warning for a remote embedder: %v", c.Warnings)
	}
	if !c.AI.Embed.AllowRemote {
		t.Error("opt-in not recorded")
	}
	for _, ep := range []string{"ftp://127.0.0.1", "http://", "127.0.0.1:11434", "http://u:p@127.0.0.1", "unix:rel.sock"} {
		if _, err := parse(t, "[ai.embed]\nendpoint = \""+ep+"\"\n", baseEnv); err == nil {
			t.Errorf("endpoint %q accepted", ep)
		}
	}
}

func TestParse_embedBatchAndSizes(t *testing.T) {
	for _, bad := range []string{"batch = 0", "batch = 33", "model = \"\""} {
		if _, err := parse(t, "[ai.embed]\n"+bad+"\n", baseEnv); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, bad := range []string{"reconcile_minutes = 0", "max_note_bytes = 10", "chunk_ceiling = 50", "chunk_ceiling = 9000", "max_chunks = 0"} {
		if _, err := parse(t, "[ai]\n"+bad+"\n", baseEnv); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestParse_notebookValidation(t *testing.T) {
	cases := map[string]string{
		"bad slug":     "slug = \"Bad Slug\"\nnoteroot_url = \"http://127.0.0.1:1\"",
		"no url":       "slug = \"a\"",
		"url userinfo": "slug = \"a\"\nnoteroot_url = \"http://u:p@127.0.0.1:1\"",
		"url scheme":   "slug = \"a\"\nnoteroot_url = \"file:///x\"",
		"url query":    "slug = \"a\"\nnoteroot_url = \"http://h/?x=1\"",
		"bad glob":     "slug = \"a\"\nnoteroot_url = \"http://127.0.0.1:1\"\nignore = [\"[\"]",
	}
	for name, nb := range cases {
		if _, err := parse(t, "[ai]\n[[notebook]]\n"+nb+"\n", baseEnv); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	dup := minimal + "[[notebook]]\nslug = \"work\"\nnoteroot_url = \"http://127.0.0.1:2\"\n"
	if _, err := parse(t, dup, baseEnv); err == nil {
		t.Error("duplicate slug accepted")
	}
}

func TestParse_notebookWithoutTokenOrSecretWarnsAndIsNotIndexable(t *testing.T) {
	c, err := parse(t, minimal, map[string]string{"AI_PROXY_SECRET": goodSecret})
	if err != nil {
		t.Fatal(err)
	}
	nb := c.Notebook("work")
	if nb == nil || nb.HasToken() || nb.Hooked() {
		t.Fatalf("notebook = %+v", nb)
	}
	joined := strings.Join(c.Warnings, "\n")
	if !strings.Contains(joined, "no token") || !strings.Contains(joined, "webhook") {
		t.Errorf("warnings = %v", c.Warnings)
	}
}

func TestParse_plainHTTPToRemoteNoterootWarns(t *testing.T) {
	c, err := parse(t, "[ai]\n[[notebook]]\nslug=\"w\"\nnoteroot_url=\"http://notes.example.net\"\ntoken_env=\"AI_TOKEN_WORK\"\n", baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(c.Warnings, "\n"), "cleartext") {
		t.Errorf("warnings = %v", c.Warnings)
	}
}

func TestParse_unknownKeysAndBadTOMLAreErrors(t *testing.T) {
	for _, in := range []string{"[ai]\nbnd = \"x\"\n", "[ai\n", "[ai]\n[[notebook]]\nslug = \"a\"\nnoteroot_url = \"http://127.0.0.1:1\"\nignroe = []\n"} {
		if _, err := parse(t, in, baseEnv); err == nil {
			t.Errorf("accepted %q", in)
		}
	}
}

func TestParse_providerAbsentByDefaultAndValidated(t *testing.T) {
	c, err := parse(t, "[ai.provider]\nkind = \"anthropic\"\nmodel = \"m\"\napi_key_env = \"K\"\n"+prices, baseEnv)
	if err != nil || c.AI.Provider == nil || c.AI.Provider.Kind != "anthropic" {
		t.Fatalf("provider: %v %+v", err, c)
	}
	if _, err := parse(t, "[ai.provider]\nkind = \"mystery\"\n", baseEnv); err == nil {
		t.Error("unknown provider kind accepted")
	}
}

func TestIgnored(t *testing.T) {
	nb := Notebook{Ignore: []string{"private/*", "journal/*", "*.draft.md", "exact/file.md"}}
	for p, want := range map[string]bool{
		"private/a.md": true, "private/deep/b.md": true, "journal/2026/x.md": true, "x.draft.md": true,
		"sub/x.draft.md": true, "exact/file.md": true, "privateer.md": false, "notes/a.md": false,
	} {
		if got := nb.Ignored(p); got != want {
			t.Errorf("Ignored(%q) = %v, want %v", p, got, want)
		}
	}
}

func TestLoad_readsFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "ai.toml")
	if err := os.WriteFile(p, []byte(minimal), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(p, env(baseEnv))
	if err != nil || len(c.Notebooks) != 1 {
		t.Fatalf("Load: %v", err)
	}
	if _, err := Load(filepath.Join(t.TempDir(), "missing.toml"), env(baseEnv)); err == nil {
		t.Error("missing file accepted")
	}
}

func TestIsLoopbackEndpoint(t *testing.T) {
	for in, want := range map[string]bool{
		"http://127.0.0.1:1": true, "https://localhost": true, "http://[::1]:1": true, "unix:/a.sock": true,
		"http://10.0.0.1": false, "http://example.com": false, "http://": false, "::bad": false,
	} {
		if got := IsLoopbackEndpoint(in); got != want {
			t.Errorf("IsLoopbackEndpoint(%q) = %v", in, got)
		}
	}
}

func TestParse_shortHookSecretIsRejected(t *testing.T) {
	e := map[string]string{"AI_PROXY_SECRET": goodSecret, "AI_TOKEN_WORK": "nrt_x", "AI_HOOK_WORK": "short-hook"}
	_, err := parse(t, minimal, e)
	if err == nil || strings.Contains(err.Error(), "short-hook") {
		t.Errorf("err = %v", err)
	}
}

func TestParse_plainHTTPRemoteEmbedderWarnsInCleartext(t *testing.T) {
	c, err := parse(t, "[ai.embed]\nendpoint = \"http://embed.example.com:11434\"\nallow_remote = true\n", baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(c.Warnings, "\n"), "in cleartext") {
		t.Errorf("warnings = %v", c.Warnings)
	}
	c, err = parse(t, "[ai.embed]\nendpoint = \"https://embed.example.com\"\nallow_remote = true\n", baseEnv)
	if err != nil || strings.Contains(strings.Join(c.Warnings, "\n"), "cleartext") {
		t.Errorf("https warned: %v %v", c.Warnings, err)
	}
}
