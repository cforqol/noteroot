package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/ai/nrstub"
)

// startWith runs the binary against a config with extra TOML and returns its address.
func startWith(t *testing.T, extra string) (addr string, stub *nrstub.Stub) {
	t.Helper()
	stub = nrstub.New(t, "work", token)
	stub.Put("raft.md", "---\nid: x\n---\n# Raft\n\nraft leader election randomized timeouts\n")
	emb := nrstub.NewEmbedder(t)
	dir := t.TempDir()
	cfg := "[ai]\nbind = \"127.0.0.1:0\"\ndata_dir = \"" + filepath.Join(dir, "data") + "\"\n" +
		"[ai.embed]\nendpoint = \"" + emb.URL() + "\"\n" + extra +
		"[[notebook]]\nslug = \"work\"\nnoteroot_url = \"" + stub.URL() + "\"\ntoken_env = \"T_WORK\"\nwebhook_secret_env = \"H_WORK\"\n"
	p := filepath.Join(dir, "ai.toml")
	if err := os.WriteFile(p, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan net.Addr, 1)
	done := make(chan error, 1)
	var logs bytes.Buffer
	go func() {
		done <- run(ctx, []string{"-config", p}, env(map[string]string{"AI_PROXY_SECRET": secret, "T_WORK": token, "H_WORK": "hook-secret-0123456789-0123456789-abcdef"}), &logs, func(a net.Addr) { ready <- a })
	}()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case a := <-ready:
		return a.String(), stub
	case err := <-done:
		t.Fatalf("run ended: %v\n%s", err, logs.String())
	case <-time.After(5 * time.Second):
		t.Fatal("not ready")
	}
	return "", nil
}

func call(t *testing.T, addr, method, target, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, "http://"+addr+target, strings.NewReader(body))
	req.Header.Set("X-Noteroot-AI-Secret", secret)
	req.Header.Set("X-Noteroot-Notebook", "work")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func waitIndexed(t *testing.T, addr string) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if _, b := call(t, addr, "GET", "/health", ""); strings.Contains(b, `"files":1`) {
			return
		}
	}
	t.Fatal("not indexed")
}

func TestRun_noProviderMeansChatSaysSo(t *testing.T) {
	addr, _ := startWith(t, "")
	waitIndexed(t, addr)
	code, body := call(t, addr, "POST", "/chat", `{"question":"raft leader"}`)
	if code != 503 || !strings.Contains(body, "no provider configured") {
		t.Errorf("%d %s", code, body)
	}
}

func TestRun_localProviderAnswersAChat(t *testing.T) {
	var calls atomic.Int32
	prov := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Leaders win (raft.md:1-9).\\n\"}}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":9,\"completion_tokens\":4}}\n\ndata: [DONE]\n\n")
	}))
	defer prov.Close()
	addr, _ := startWith(t, "[ai.provider]\nkind = \"local\"\nmodel = \"m\"\nendpoint = \""+prov.URL+"\"\n")
	waitIndexed(t, addr)
	code, body := call(t, addr, "POST", "/chat", `{"question":"raft leader election"}`)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	id := strings.Split(strings.Split(body, `"run_id":"`)[1], `"`)[0]
	code, stream := call(t, addr, "GET", "/chat/"+id+"/stream", "")
	if code != 200 || !strings.Contains(stream, "event: done") || !strings.Contains(stream, "event: citation") || calls.Load() != 1 {
		t.Errorf("%d calls %d\n%s", code, calls.Load(), stream)
	}
	if code, b := call(t, addr, "GET", "/runs", ""); code != 200 || !strings.Contains(b, id) {
		t.Errorf("runs %d %s", code, b)
	}
}
