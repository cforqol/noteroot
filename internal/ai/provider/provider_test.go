package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/ai/config"
)

const apiKey = "sk-TEST-KEY-VALUE"

type fake struct {
	t       *testing.T
	srv     *httptest.Server
	mu      sync.Mutex
	calls   int
	bodies  []map[string]any
	auths   []string
	handler func(n int, w http.ResponseWriter, r *http.Request)
}

func newFake(t *testing.T, h func(n int, w http.ResponseWriter, r *http.Request)) *fake {
	f := &fake{t: t, handler: h}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.calls++
		n := f.calls
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.bodies = append(f.bodies, b)
		f.auths = append(f.auths, r.Header.Get("Authorization"))
		f.mu.Unlock()
		if r.URL.Path != "/v1/chat/completions" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		h(n, w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) n() int { f.mu.Lock(); defer f.mu.Unlock(); return f.calls }

func sse(w http.ResponseWriter, chunks ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, c := range chunks {
		fmt.Fprintf(w, "data: %s\n\n", c)
		w.(http.Flusher).Flush()
	}
}

func delta(s string) string {
	b, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": s}}}})
	return string(b)
}

const usageChunk = `{"choices":[],"usage":{"prompt_tokens":42,"completion_tokens":7}}`

type sleeps struct {
	mu sync.Mutex
	ds []time.Duration
}

func (s *sleeps) sleep(_ context.Context, d time.Duration) error {
	s.mu.Lock()
	s.ds = append(s.ds, d)
	s.mu.Unlock()
	return nil
}

func mk(t *testing.T, f *fake, s *sleeps) Provider {
	t.Helper()
	p, err := New(&config.Provider{Kind: "local", Model: "m1", Endpoint: f.srv.URL, APIKey: apiKey}, Options{Sleep: s.sleep, Jitter: func(d time.Duration) time.Duration { return d }})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func collect(p Provider, ctx context.Context) (string, Usage, error) {
	var sb strings.Builder
	u, err := p.Stream(ctx, Request{System: "sys", User: "usr", MaxOutputTokens: 100}, func(s string) error { sb.WriteString(s); return nil })
	return sb.String(), u, err
}

func TestStream_streamsTokensUsageAndSendsTheExpectedRequest(t *testing.T) {
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, delta("Hel"), delta("lo"), `{"choices":[{"delta":{}}]}`, usageChunk, "[DONE]")
	})
	got, u, err := collect(mk(t, f, &sleeps{}), context.Background())
	if err != nil || got != "Hello" || u != (Usage{In: 42, Out: 7}) {
		t.Fatalf("got %q %+v %v", got, u, err)
	}
	b := f.bodies[0]
	msgs, _ := b["messages"].([]any)
	if b["model"] != "m1" || b["stream"] != true || b["max_tokens"] != float64(100) || len(msgs) != 2 {
		t.Errorf("body = %v", b)
	}
	if m := msgs[0].(map[string]any); m["role"] != "system" || m["content"] != "sys" {
		t.Errorf("system message = %v", m)
	}
	if f.auths[0] != "Bearer "+apiKey {
		t.Errorf("auth = %q", f.auths[0])
	}
}

func TestStream_retriesThrice429And5xxWithGrowingBackoffThenReportsTyped(t *testing.T) {
	for name, tc := range map[string]struct {
		code int
		want error
	}{"429": {429, ErrRateLimited}, "503": {503, ErrUnavailable}} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { http.Error(w, "secret-body-text", tc.code) })
			s := &sleeps{}
			_, _, err := collect(mk(t, f, s), context.Background())
			if !errors.Is(err, tc.want) || f.n() != 3 {
				t.Fatalf("err = %v after %d calls", err, f.n())
			}
			if len(s.ds) != 2 || s.ds[1] <= s.ds[0] {
				t.Errorf("backoff = %v", s.ds)
			}
			if strings.Contains(err.Error(), "secret-body-text") {
				t.Error("a provider body must never be in an error")
			}
		})
	}
}

func TestStream_recoversWhenALaterAttemptSucceedsAndHonoursRetryAfter(t *testing.T) {
	f := newFake(t, func(n int, w http.ResponseWriter, _ *http.Request) {
		if n == 1 {
			w.Header().Set("Retry-After", "3")
			http.Error(w, "slow down", 429)
			return
		}
		sse(w, delta("ok"), "[DONE]")
	})
	s := &sleeps{}
	got, _, err := collect(mk(t, f, s), context.Background())
	if err != nil || got != "ok" || f.n() != 2 || s.ds[0] != 3*time.Second {
		t.Fatalf("got %q err %v calls %d sleeps %v", got, err, f.n(), s.ds)
	}
}

func TestStream_401And403AreNotRetriedAndNameNoKey(t *testing.T) {
	for _, code := range []int{401, 403} {
		f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { http.Error(w, "bad key "+apiKey, code) })
		_, _, err := collect(mk(t, f, &sleeps{}), context.Background())
		if !errors.Is(err, ErrUnauthorized) || f.n() != 1 || strings.Contains(err.Error(), apiKey) {
			t.Errorf("%d: err %v calls %d", code, err, f.n())
		}
	}
}

func TestStream_otherClientErrorsAreNotRetried(t *testing.T) {
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", 400) })
	_, _, err := collect(mk(t, f, &sleeps{}), context.Background())
	if !errors.Is(err, ErrRequest) || f.n() != 1 {
		t.Errorf("err %v calls %d", err, f.n())
	}
}

func TestStream_noRetryOnceTokensHaveBeenDelivered(t *testing.T) {
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		sse(w, delta("partial"))
		// the connection drops without [DONE]
		if hj, ok := w.(http.Hijacker); ok {
			c, _, _ := hj.Hijack()
			_ = c.Close()
		}
	})
	got, _, err := collect(mk(t, f, &sleeps{}), context.Background())
	if f.n() != 1 || got != "partial" || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("got %q err %v calls %d", got, err, f.n())
	}
}

func TestStream_cancellationReachesTheServerAndReturnsContextError(t *testing.T) {
	gone := make(chan struct{})
	f := newFake(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		sse(w, delta("a"))
		<-r.Context().Done()
		close(gone)
	})
	ctx, cancel := context.WithCancel(context.Background())
	p := mk(t, f, &sleeps{})
	_, err := p.Stream(ctx, Request{User: "u", MaxOutputTokens: 10}, func(string) error { cancel(); return nil })
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Fatal("the upstream request was not cancelled")
	}
	// a context that is already dead makes no call at all
	before := f.n()
	if _, _, err := collect(p, ctx); !errors.Is(err, context.Canceled) || f.n() != before {
		t.Errorf("dead context: %v, calls %d -> %d", err, before, f.n())
	}
}

func TestStream_emitErrorStopsTheStream(t *testing.T) {
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, delta("a"), delta("b"), "[DONE]") })
	boom := errors.New("client gone")
	_, err := mk(t, f, &sleeps{}).Stream(context.Background(), Request{User: "u"}, func(string) error { return boom })
	if !errors.Is(err, boom) {
		t.Errorf("err = %v", err)
	}
}

func TestStream_outputCapTruncatesARunawayAnswer(t *testing.T) {
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) {
		for i := 0; i < 200; i++ {
			sse(w, delta(strings.Repeat("x", 100)))
		}
		sse(w, "[DONE]")
	})
	var n int
	p := mk(t, f, &sleeps{})
	u, err := p.Stream(context.Background(), Request{User: "u", MaxOutputTokens: 100}, func(s string) error { n += len(s); return nil })
	if err != nil || n > 100*8+100 || n == 0 || u.Out != 0 {
		t.Errorf("emitted %d bytes, usage %+v, err %v", n, u, err)
	}
}

func TestStream_malformedAndOversizedLinesAreBadResponses(t *testing.T) {
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, "{not json") })
	if _, _, err := collect(mk(t, f, &sleeps{}), context.Background()); !errors.Is(err, ErrBadResponse) {
		t.Errorf("malformed: %v", err)
	}
	f = newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { sse(w, strings.Repeat("a", 2<<20)) })
	if _, _, err := collect(mk(t, f, &sleeps{}), context.Background()); !errors.Is(err, ErrBadResponse) {
		t.Errorf("oversized: %v", err)
	}
}

func TestStream_redirectIsNotFollowedSoTheKeyStaysAtItsOrigin(t *testing.T) {
	var leaked atomic.Bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Store(true) }))
	defer other.Close()
	f := newFake(t, func(_ int, w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	})
	_, _, err := collect(mk(t, f, &sleeps{}), context.Background())
	if err == nil || leaked.Load() {
		t.Errorf("err %v leaked %v", err, leaked.Load())
	}
}

func TestStream_headerTimeoutIsAnOutageNotAHang(t *testing.T) {
	release := make(chan struct{})
	f := newFake(t, func(_ int, w http.ResponseWriter, _ *http.Request) { <-release })
	defer close(release)
	p, _ := New(&config.Provider{Kind: "local", Model: "m", Endpoint: f.srv.URL}, Options{Sleep: (&sleeps{}).sleep, HeaderTimeout: 50 * time.Millisecond})
	if _, _, err := collect(p, context.Background()); !errors.Is(err, ErrUnavailable) || f.n() != 3 {
		t.Errorf("err %v calls %d", err, f.n())
	}
}

func TestNew_noProviderMeansNoGenerationAndNoSocket(t *testing.T) {
	var accepted atomic.Int32
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			_ = c.Close()
		}
	}()
	p, err := New(nil, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Configured() || p.Model() != "" {
		t.Error("nil config must be the disabled provider")
	}
	_, _, err = collect(p, context.Background())
	if !errors.Is(err, ErrNotConfigured) {
		t.Errorf("err = %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if accepted.Load() != 0 {
		t.Error("a socket was opened with no provider configured")
	}
}

func TestNew_refusesAnUnsafeEndpoint(t *testing.T) {
	if _, err := New(&config.Provider{Kind: "local", Model: "m", Endpoint: "http://10.1.2.3:1"}, Options{}); err == nil {
		t.Error("a non-loopback local provider accepted")
	}
	if _, err := New(&config.Provider{Kind: "openai", Model: "m", Endpoint: "ftp://x"}, Options{}); err == nil {
		t.Error("bad scheme accepted")
	}
	if _, err := New(&config.Provider{Kind: "openai", Model: "m", Endpoint: "https://api.example.com"}, Options{}); err != nil {
		t.Errorf("a cloud endpoint must build (config gates it per notebook): %v", err)
	}
}

func TestCost(t *testing.T) {
	p := &config.Provider{InputUSDPerMTok: 3, OutputUSDPerMTok: 15}
	if got := Cost(p, Usage{In: 1_000_000, Out: 2_000_000}); got != 33 {
		t.Errorf("cost = %v", got)
	}
	if Cost(nil, Usage{In: 5}) != 0 {
		t.Error("no provider costs nothing")
	}
}

func TestLoopbackOnlyDialerRefusesAnotherAddress(t *testing.T) {
	if err := loopbackOnly("tcp", "127.0.0.1:80", nil); err != nil {
		t.Error(err)
	}
	if err := loopbackOnly("tcp", "8.8.8.8:80", nil); err == nil {
		t.Error("non-loopback dial allowed")
	}
	if err := loopbackOnly("tcp", "nonsense", nil); err == nil {
		t.Error("bad address allowed")
	}
}
