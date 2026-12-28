package main

import (
	"bytes"
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"noteroot/internal/ai/nrstub"
)

const (
	secret = "proxy-secret-0123456789-0123456789-abcd"
	token  = "nrt_binary-test-token"
)

func writeConfig(t *testing.T, nrURL, embURL string) string {
	t.Helper()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	cfg := "[ai]\nbind = \"127.0.0.1:0\"\ndata_dir = \"" + data + "\"\nreconcile_minutes = 5\n" +
		"[ai.embed]\nendpoint = \"" + embURL + "\"\n" +
		"[[notebook]]\nslug = \"work\"\nnoteroot_url = \"" + nrURL + "\"\ntoken_env = \"T_WORK\"\nwebhook_secret_env = \"H_WORK\"\n"
	p := filepath.Join(dir, "ai.toml")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestRun_servesHealthAndStopsOnCancel(t *testing.T) {
	stub := nrstub.New(t, "work", token)
	stub.Put("a.md", "# A\n\nalpha\n")
	emb := nrstub.NewEmbedder(t)
	cfg := writeConfig(t, stub.URL(), emb.URL())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	var logs bytes.Buffer
	go func() {
		done <- run(ctx, []string{"-config", cfg}, env(map[string]string{"AI_PROXY_SECRET": secret, "T_WORK": token, "H_WORK": "hook-secret-0123456789-0123456789-abcdef"}), &logs, func(a net.Addr) { ready <- a })
	}()
	var addr net.Addr
	select {
	case addr = <-ready:
	case err := <-done:
		t.Fatalf("run ended: %v\n%s", err, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	req, _ := http.NewRequest("GET", "http://"+addr.String()+"/health", nil)
	req.Header.Set("X-Noteroot-AI-Secret", secret)
	req.Header.Set("X-Noteroot-Notebook", "work")
	deadline := time.Now().Add(5 * time.Second)
	for {
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == 200 && strings.Contains(b.String(), `"files":1`) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not indexed: %d %s", resp.StatusCode, b.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Errorf("run = %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("run did not stop")
	}
	out := logs.String()
	for _, bad := range []string{secret, token, "hook-secret"} {
		if strings.Contains(out, bad) {
			t.Errorf("log leaks a secret")
		}
	}
	if !strings.Contains(out, "noteroot-ai starting") || !strings.Contains(out, `"version":`) {
		t.Errorf("no startup line:\n%s", out)
	}
}

func TestRun_startupFailures(t *testing.T) {
	stub := nrstub.New(t, "work", token)
	emb := nrstub.NewEmbedder(t)
	good := writeConfig(t, stub.URL(), emb.URL())
	e := map[string]string{"AI_PROXY_SECRET": secret, "T_WORK": token}
	cases := map[string]struct {
		args []string
		env  map[string]string
	}{
		"no config flag": {nil, e},
		"missing file":   {[]string{"-config", filepath.Join(t.TempDir(), "nope.toml")}, e},
		"no secret":      {[]string{"-config", good}, map[string]string{"T_WORK": token}},
		"bad flag":       {[]string{"-bogus"}, e},
	}
	for name, tc := range cases {
		var logs bytes.Buffer
		if err := run(context.Background(), tc.args, env(tc.env), &logs, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestRun_notebookWithoutTokenIsNotIndexed(t *testing.T) {
	stub := nrstub.New(t, "work", token)
	stub.Put("a.md", "# A\n\nalpha\n")
	emb := nrstub.NewEmbedder(t)
	cfg := writeConfig(t, stub.URL(), emb.URL())
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	var logs bytes.Buffer
	go func() {
		done <- run(ctx, []string{"-config", cfg}, env(map[string]string{"AI_PROXY_SECRET": secret}), &logs, func(a net.Addr) { ready <- a })
	}()
	select {
	case <-ready:
	case err := <-done:
		t.Fatalf("run ended: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	time.Sleep(100 * time.Millisecond)
	if stub.Calls("tree") != 0 {
		t.Error("a notebook without a token was indexed")
	}
	cancel()
	<-done
	if !strings.Contains(logs.String(), "no token") {
		t.Errorf("no warning:\n%s", logs.String())
	}
}

func TestRun_runtimeFailures(t *testing.T) {
	stub := nrstub.New(t, "work", token)
	emb := nrstub.NewEmbedder(t)
	e := env(map[string]string{"AI_PROXY_SECRET": secret, "T_WORK": token})

	// The data directory is a file: the store cannot open.
	cfg := writeConfig(t, stub.URL(), emb.URL())
	raw, _ := os.ReadFile(cfg)
	dataLine := ""
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(l, "data_dir") {
			dataLine = l
		}
	}
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(string(raw), dataLine, "data_dir = \""+file+"\"", 1)
	if err := os.WriteFile(cfg, []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"-config", cfg}, e, &bytes.Buffer{}, nil); err == nil {
		t.Error("unusable data dir accepted")
	}

	// The port is taken: Listen fails after the indexers started, and they are stopped.
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	defer busy.Close()
	cfg2 := writeConfig(t, stub.URL(), emb.URL())
	raw2, _ := os.ReadFile(cfg2)
	taken := strings.Replace(string(raw2), `bind = "127.0.0.1:0"`, `bind = "`+busy.Addr().String()+`"`, 1)
	if err := os.WriteFile(cfg2, []byte(taken), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"-config", cfg2}, e, &bytes.Buffer{}, nil); err == nil {
		t.Error("busy port accepted")
	}
}

func TestRealMain_versionFlagPrintsTheVersionAndNeedsNoConfig(t *testing.T) {
	var out bytes.Buffer
	if code := realMain(context.Background(), []string{"-version"}, env(nil), &out); code != 0 {
		t.Fatalf("exit code = %d, out %s", code, out.String())
	}
	if got := strings.TrimSpace(out.String()); got == "" || strings.ContainsAny(got, " {") {
		t.Errorf("version output = %q, want one bare version string", got)
	}
}

func TestRealMain_fatalIsLoggedAndExitsNonZero(t *testing.T) {
	var out bytes.Buffer
	if code := realMain(context.Background(), []string{"-config", filepath.Join(t.TempDir(), "none.toml")}, env(nil), &out); code != 1 {
		t.Errorf("exit code = %d", code)
	}
	if !strings.Contains(out.String(), `"msg":"fatal"`) {
		t.Errorf("no fatal line: %s", out.String())
	}
}

func TestRealMain_cleanShutdownExitsZero(t *testing.T) {
	stub := nrstub.New(t, "work", token)
	emb := nrstub.NewEmbedder(t)
	cfg := writeConfig(t, stub.URL(), emb.URL())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e := env(map[string]string{"AI_PROXY_SECRET": secret, "T_WORK": token})
	if code := realMain(ctx, []string{"-config", cfg}, e, &bytes.Buffer{}); code != 0 {
		t.Errorf("exit code = %d", code)
	}
}

func TestRun_serveFailureEndsRun(t *testing.T) {
	stub := nrstub.New(t, "work", token)
	emb := nrstub.NewEmbedder(t)
	cfg := writeConfig(t, stub.URL(), emb.URL())
	old := listen
	defer func() { listen = old }()
	listen = func(string) (net.Listener, error) {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err == nil {
			_ = ln.Close() // Serve on a closed listener fails at once
		}
		return ln, err
	}
	e := env(map[string]string{"AI_PROXY_SECRET": secret, "T_WORK": token})
	if err := run(context.Background(), []string{"-config", cfg}, e, &bytes.Buffer{}, nil); err == nil {
		t.Error("a failing listener ended run without an error")
	}
}

func TestMain_exitsWithTheCodeOfRealMain(t *testing.T) {
	oldArgs, oldExit := os.Args, exit
	defer func() { os.Args, exit = oldArgs, oldExit }()
	got := -1
	exit = func(c int) { got = c }
	os.Args = []string{"noteroot-ai", "-config", filepath.Join(t.TempDir(), "none.toml")}
	main()
	if got != 1 {
		t.Errorf("exit code = %d", got)
	}
}
