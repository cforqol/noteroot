package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseAIURL_acceptsLoopbackAndUnixOnly(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "ai.sock")
	good := map[string]AIUpstream{
		"http://127.0.0.1:8787":  {BaseURL: "http://127.0.0.1:8787"},
		"http://localhost:8787/": {BaseURL: "http://localhost:8787"},
		"http://[::1]:8787":      {BaseURL: "http://[::1]:8787"},
		"unix:" + sock:           {BaseURL: "http://ai.sock", Socket: sock},
	}
	for in, want := range good {
		got, err := ParseAIURL(in)
		if err != nil {
			t.Errorf("ParseAIURL(%q) = %v", in, err)
			continue
		}
		if got != want {
			t.Errorf("ParseAIURL(%q) = %+v, want %+v", in, got, want)
		}
	}
	bad := []string{
		"http://10.0.0.5:8787", "http://example.com", "https://ai.example.com:443",
		"http://0.0.0.0:8787", "http://127.0.0.1.evil.test", "http://user:pw@127.0.0.1:1",
		"http://127.0.0.1:8787/api", "ftp://127.0.0.1", "127.0.0.1:8787", "unix:relative.sock", "unix:",
		"http://127.0.0.1:8787?x=1",
	}
	for _, in := range bad {
		if _, err := ParseAIURL(in); err == nil {
			t.Errorf("ParseAIURL(%q) accepted", in)
		}
	}
}

func TestParseAIURL_refusesSocketInOpenDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ParseAIURL("unix:" + filepath.Join(dir, "ai.sock")); err == nil {
		t.Error("socket in a 0755 directory accepted")
	}
}

// A socket name that cannot form a URL host would leave the proxy without a
// base URL: refused at boot, never a panic per request.
func TestParseAIURL_refusesSocketNamesThatAreNotAURLHost(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a b.sock", "a%b.sock", "a?b.sock", "a#b.sock", "a@b.sock", "é.sock"} {
		if _, err := ParseAIURL("unix:" + filepath.Join(dir, name)); err == nil {
			t.Errorf("%q accepted", name)
		}
	}
	if _, err := ParseAIURL("unix:" + filepath.Join(dir, "ai-1_x.sock")); err != nil {
		t.Errorf("plain name refused: %v", err)
	}
}

func TestSocketDirOwnedByProcess(t *testing.T) {
	fi, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if !ownedByProcess(fi) {
		t.Error("our own directory reported as foreign")
	}
	sys, err := os.Stat("/tmp")
	if err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 && ownedByProcess(sys) {
		t.Error("a root-owned directory reported as ours")
	}
}

func aiEnv(t *testing.T) {
	t.Helper()
	setenv(t, "NOTEROOT_DATA_DIR", "/data/notes")
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	for _, k := range []string{"NOTEROOT_AI_URL", "NOTEROOT_AI_SECRET", "NOTEROOT_AI_SECRET_FILE"} {
		unsetenv(t, k)
	}
}

func TestLoad_aiUnsetChangesNothing(t *testing.T) {
	aiEnv(t)
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.AIURL != "" || cfg.AISecret != "" {
		t.Errorf("AI config = %q / %q", cfg.AIURL, cfg.AISecret)
	}
}

func TestLoad_aiNeedsASecretAndRefusesBadValues(t *testing.T) {
	aiEnv(t)
	setenv(t, "NOTEROOT_AI_URL", "http://127.0.0.1:8787")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "NOTEROOT_AI_SECRET") {
		t.Errorf("no secret: err = %v", err)
	}
	setenv(t, "NOTEROOT_AI_SECRET", "short")
	if _, err := Load(); err == nil {
		t.Error("short secret accepted")
	}
	secret := strings.Repeat("s", 32)
	setenv(t, "NOTEROOT_AI_SECRET", secret)
	cfg, err := Load()
	if err != nil || cfg.AIURL != "http://127.0.0.1:8787" || cfg.AISecret != secret {
		t.Fatalf("Load = %+v, %v", cfg, err)
	}
	setenv(t, "NOTEROOT_AI_URL", "http://10.1.2.3:8787")
	if _, err := Load(); err == nil || strings.Contains(err.Error(), secret) {
		t.Errorf("non-loopback: err = %v", err)
	}
}

func TestLoad_aiSecretFromFile(t *testing.T) {
	aiEnv(t)
	setenv(t, "NOTEROOT_AI_URL", "http://127.0.0.1:8787")
	secret := strings.Repeat("f", 40)
	file := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(file, []byte(secret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	setenv(t, "NOTEROOT_AI_SECRET_FILE", file)
	cfg, err := Load()
	if err != nil || cfg.AISecret != secret {
		t.Fatalf("Load = %v, %v", cfg.AISecret, err)
	}
	setenv(t, "NOTEROOT_AI_SECRET", secret)
	if _, err := Load(); err == nil {
		t.Error("both secret and file accepted")
	}
}
