package embed

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type req struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

// server answers /v1/embeddings with a vector derived from the text length, so
// order mistakes are visible.
func server(t *testing.T, mutate func(w http.ResponseWriter, r *req, n int) bool) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(calls.Add(1))
		if r.URL.Path != "/v1/embeddings" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
			http.Error(w, "bad", http.StatusNotFound)
			return
		}
		var body req
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, "bad json", http.StatusBadRequest)
			return
		}
		if mutate != nil && mutate(w, &body, n) {
			return
		}
		writeVecs(w, body.Input, false)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func writeVecs(w http.ResponseWriter, in []string, reverse bool) {
	type item struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	data := make([]item, len(in))
	for i, s := range in {
		data[i] = item{Index: i, Embedding: []float32{float32(len(s)), 1, 0}}
	}
	if reverse {
		for i, j := 0, len(data)-1; i < j; i, j = i+1, j-1 {
			data[i], data[j] = data[j], data[i]
		}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func newClient(t *testing.T, url string) *Client {
	t.Helper()
	c, err := New(Config{Endpoint: url, Model: "nomic-embed-text", Batch: 32, Timeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestEmbed_batchesOf32KeepOrderAndSendModel(t *testing.T) {
	var sizes []int
	var models []string
	srv, calls := server(t, func(w http.ResponseWriter, r *req, n int) bool {
		sizes = append(sizes, len(r.Input))
		models = append(models, r.Model)
		writeVecs(w, r.Input, n == 1) // first batch answered in reverse order
		return true
	})
	texts := make([]string, 70)
	for i := range texts {
		texts[i] = strings.Repeat("x", i+1)
	}
	got, err := newClient(t, srv.URL).Embed(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 3 || fmt.Sprint(sizes) != "[32 32 6]" {
		t.Fatalf("calls=%d sizes=%v", calls.Load(), sizes)
	}
	for _, m := range models {
		if m != "nomic-embed-text" {
			t.Errorf("model = %q", m)
		}
	}
	for i, v := range got {
		if len(v) != 3 || int(v[0]) != i+1 {
			t.Fatalf("vector %d = %v (order lost)", i, v)
		}
	}
	if out, err := newClient(t, srv.URL).Embed(context.Background(), nil); err != nil || out != nil {
		t.Errorf("empty input = %v %v", out, err)
	}
}

func TestEmbed_rejectsMalformedAnswers(t *testing.T) {
	cases := map[string]string{
		"short":      `{"data":[{"index":0,"embedding":[1,2]}]}`,
		"dup index":  `{"data":[{"index":0,"embedding":[1,2]},{"index":0,"embedding":[1,2]}]}`,
		"bad index":  `{"data":[{"index":0,"embedding":[1,2]},{"index":7,"embedding":[1,2]}]}`,
		"empty vec":  `{"data":[{"index":0,"embedding":[]},{"index":1,"embedding":[1]}]}`,
		"dims":       `{"data":[{"index":0,"embedding":[1,2]},{"index":1,"embedding":[1,2,3]}]}`,
		"not json":   `<html>`,
		"zero":       `{"data":[{"index":0,"embedding":[0,0]},{"index":1,"embedding":[1,2]}]}`,
		"no data":    `{}`,
		"huge float": `{"data":[{"index":0,"embedding":[1e999,2]},{"index":1,"embedding":[1,2]}]}`,
	}
	for name, body := range cases {
		srv, _ := server(t, func(w http.ResponseWriter, _ *req, _ int) bool {
			_, _ = w.Write([]byte(body))
			return true
		})
		_, err := newClient(t, srv.URL).Embed(context.Background(), []string{"a", "b"})
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: a bad answer is not an outage: %v", name, err)
		}
	}
}

func TestEmbed_errorClasses(t *testing.T) {
	for status, wantOutage := range map[int]bool{
		http.StatusServiceUnavailable: true, http.StatusInternalServerError: true, http.StatusTooManyRequests: true,
		http.StatusBadRequest: false, http.StatusNotFound: false, http.StatusUnauthorized: false,
	} {
		srv, _ := server(t, func(w http.ResponseWriter, _ *req, _ int) bool {
			// A server may echo the input in an error: it must not reach the error text.
			http.Error(w, "input too long: SECRET-NOTE-TEXT", status)
			return true
		})
		_, err := newClient(t, srv.URL).Embed(context.Background(), []string{"SECRET-NOTE-TEXT"})
		if err == nil || errors.Is(err, ErrUnavailable) != wantOutage {
			t.Errorf("status %d: err=%v outage=%v", status, err, errors.Is(err, ErrUnavailable))
		}
		if err != nil && strings.Contains(err.Error(), "SECRET") {
			t.Errorf("status %d: error leaks text: %v", status, err)
		}
		var se *StatusError
		if !wantOutage && !errors.As(err, &se) {
			t.Errorf("status %d: not a StatusError: %v", status, err)
		}
	}
}

func TestEmbed_embedderDownIsUnavailable(t *testing.T) {
	srv, _ := server(t, nil)
	url := srv.URL
	srv.Close() // connection refused
	if _, err := newClient(t, url).Embed(context.Background(), []string{"a"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("refused: %v", err)
	}
	// Killed mid request: the connection is cut after the request was read.
	cut := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, _ := w.(http.Hijacker).Hijack()
		_ = conn.Close()
	}))
	defer cut.Close()
	if _, err := newClient(t, cut.URL).Embed(context.Background(), []string{"a"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("cut: %v", err)
	}
	// Hung: the per-request timeout trips.
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer hung.Close()
	c, _ := New(Config{Endpoint: hung.URL, Model: "m", Batch: 32, Timeout: 100 * time.Millisecond})
	if _, err := c.Embed(context.Background(), []string{"a"}); !errors.Is(err, ErrUnavailable) {
		t.Errorf("timeout: %v", err)
	}
}

func TestEmbed_callerCancellationIsNotAnOutage(t *testing.T) {
	hung := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.Copy(io.Discard, r.Body); <-r.Context().Done() }))
	defer hung.Close()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	_, err := newClient(t, hung.URL).Embed(ctx, []string{"a"})
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v", err)
	}
}

func TestEmbed_doesNotFollowRedirectsOrReadHugeAnswers(t *testing.T) {
	red := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://127.0.0.1:1/x", http.StatusTemporaryRedirect)
	}))
	defer red.Close()
	if _, err := newClient(t, red.URL).Embed(context.Background(), []string{"a"}); err == nil {
		t.Error("redirect followed")
	}
	srv, _ := server(t, func(w http.ResponseWriter, _ *req, _ int) bool {
		_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[` + strings.Repeat("1,", 5000) + `1]}]}`))
		return true
	})
	c, _ := New(Config{Endpoint: srv.URL, Model: "m", Batch: 32, Timeout: time.Second, MaxResponse: 1024})
	if _, err := c.Embed(context.Background(), []string{"a"}); err == nil {
		t.Error("oversized answer accepted")
	}
}

func TestEmbed_unixSocketEndpoint(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "e.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no unix sockets: %v", err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b req
		_ = json.NewDecoder(r.Body).Decode(&b)
		writeVecs(w, b.Input, false)
	}))
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	c, err := New(Config{Endpoint: "unix:" + sock, Model: "m", Batch: 32, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if v, err := c.Embed(context.Background(), []string{"abc"}); err != nil || len(v) != 1 || v[0][0] != 3 {
		t.Errorf("unix embed = %v %v", v, err)
	}
}

func TestLoopbackOnlyDialer(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:80": true, "[::1]:80": true, "10.0.0.5:80": false, "93.184.216.34:80": false, "[fe80::1]:80": false,
	} {
		err := loopbackOnly("tcp", addr, nil)
		if (err == nil) != ok {
			t.Errorf("loopbackOnly(%s) = %v", addr, err)
		}
	}
	if err := loopbackOnly("tcp", "nonsense", nil); err == nil {
		t.Error("unparseable address accepted")
	}
}

func TestNew_validation(t *testing.T) {
	for name, c := range map[string]Config{
		"no model":     {Endpoint: "http://127.0.0.1:1", Batch: 32},
		"bad endpoint": {Endpoint: "ftp://x", Model: "m", Batch: 32},
		"bad batch":    {Endpoint: "http://127.0.0.1:1", Model: "m", Batch: 0},
		"remote":       {Endpoint: "http://embed.example.net", Model: "m", Batch: 32},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
	c, err := New(Config{Endpoint: "http://embed.example.net/", Model: "m", Batch: 8, AllowRemote: true})
	if err != nil || c.Model() != "m" {
		t.Errorf("opt-in remote: %v", err)
	}
}
