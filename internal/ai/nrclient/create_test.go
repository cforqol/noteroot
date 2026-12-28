package nrclient_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"noteroot/internal/ai/nrclient"
	"noteroot/internal/ai/nrstub"
)

func newPair(t *testing.T) (*nrclient.Client, *nrstub.Stub) {
	t.Helper()
	nrclient.SetSleepForTest(func(context.Context, time.Duration) {})
	t.Cleanup(nrclient.ResetSleepForTest)
	st := nrstub.New(t, "work", "tok")
	c, err := nrclient.New(st.URL(), "tok", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c, st
}

func TestCreate_ok(t *testing.T) {
	c, st := newPair(t)
	created, sha, err := c.Create(context.Background(), "work", "ai/a.md", []byte("hello"))
	if err != nil || !created || sha != "" {
		t.Fatalf("created=%v sha=%q err=%v", created, sha, err)
	}
	if st.Calls("put") != 1 {
		t.Errorf("put calls = %d", st.Calls("put"))
	}
}

func TestCreate_headersAndBody(t *testing.T) {
	var got http.Header
	var q, method, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, q, method = r.Header, r.URL.RawQuery, r.Method
		b, _ := io.ReadAll(r.Body)
		body = string(b)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	c, _ := nrclient.New(srv.URL, "tok", time.Second)
	ctx := nrclient.WithRequestID(context.Background(), "rid-1")
	if _, _, err := c.Create(ctx, "work", "ai/a b.md", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if method != "PUT" || q != "path=ai%2Fa+b.md" || body != "x" ||
		got.Get("If-None-Match") != "*" || got.Get("Authorization") != "Bearer tok" ||
		got.Get("X-Request-Id") != "rid-1" || got.Get("Content-Type") != "text/markdown; charset=utf-8" {
		t.Errorf("method=%s q=%s body=%q hdr=%v", method, q, body, got)
	}
}

func TestCreate_existsReturnsSha(t *testing.T) {
	c, st := newPair(t)
	st.Put("ai/a.md", "old")
	created, sha, err := c.Create(context.Background(), "work", "ai/a.md", []byte("new"))
	if err != nil || created || sha != nrstub.ETag("old") {
		t.Fatalf("created=%v sha=%q err=%v", created, sha, err)
	}
}

func TestCreate_forbiddenOutsideScope(t *testing.T) {
	c, st := newPair(t)
	_, _, err := c.Create(context.Background(), "work", "private/a.md", []byte("x"))
	if !errors.Is(err, nrclient.ErrForbidden) {
		t.Fatalf("err = %v", err)
	}
	if st.Calls("put") != 1 {
		t.Errorf("a 403 must not be retried: %d", st.Calls("put"))
	}
}

func TestCreate_retries5xxThenOK(t *testing.T) {
	c, st := newPair(t)
	st.FailNextPuts(2, 503)
	created, _, err := c.Create(context.Background(), "work", "ai/a.md", []byte("x"))
	if err != nil || !created || st.Calls("put") != 3 {
		t.Fatalf("created=%v err=%v calls=%d", created, err, st.Calls("put"))
	}
}

func TestCreate_retries429(t *testing.T) {
	c, st := newPair(t)
	st.FailNextPuts(1, 429)
	created, _, err := c.Create(context.Background(), "work", "ai/a.md", []byte("x"))
	if err != nil || !created || st.Calls("put") != 2 {
		t.Fatalf("created=%v err=%v calls=%d", created, err, st.Calls("put"))
	}
}

func TestCreate_exhaustedIsUnavailable(t *testing.T) {
	c, st := newPair(t)
	st.FailNextPuts(10, 500)
	_, _, err := c.Create(context.Background(), "work", "ai/a.md", []byte("x"))
	if !errors.Is(err, nrclient.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
	if st.Calls("put") != 3 {
		t.Errorf("attempts = %d, want 3", st.Calls("put"))
	}
}

func TestCreate_412OnLaterAttemptIsReturned(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n.Add(1) == 1 {
			w.WriteHeader(502)
			return
		}
		w.WriteHeader(412)
		_, _ = w.Write([]byte(`{"error":"already exists","currentSha":"abc"}`))
	}))
	defer srv.Close()
	nrclient.SetSleepForTest(func(context.Context, time.Duration) {})
	defer nrclient.ResetSleepForTest()
	c, _ := nrclient.New(srv.URL, "tok", time.Second)
	created, sha, err := c.Create(context.Background(), "work", "ai/a.md", []byte("x"))
	if err != nil || created || sha != "abc" {
		t.Fatalf("created=%v sha=%q err=%v", created, sha, err)
	}
}

func TestCreate_transportErrorRetriedThenUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()
	nrclient.SetSleepForTest(func(context.Context, time.Duration) {})
	defer nrclient.ResetSleepForTest()
	c, _ := nrclient.New(url, "tok", time.Second)
	_, _, err := c.Create(context.Background(), "work", "ai/a.md", []byte("x"))
	if !errors.Is(err, nrclient.ErrUnavailable) {
		t.Fatalf("err = %v", err)
	}
}

func TestCreate_ctxCancelStopsRetries(t *testing.T) {
	c, st := newPair(t)
	st.FailNextPuts(10, 503)
	ctx, cancel := context.WithCancel(context.Background())
	nrclient.SetSleepForTest(func(context.Context, time.Duration) { cancel() })
	_, _, err := c.Create(ctx, "work", "ai/a.md", []byte("x"))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	if st.Calls("put") != 1 {
		t.Errorf("attempts = %d", st.Calls("put"))
	}
}

func TestCreate_oversizedNoRequest(t *testing.T) {
	c, st := newPair(t)
	_, _, err := c.Create(context.Background(), "work", "ai/a.md", []byte(strings.Repeat("a", 1<<20+1)))
	if !errors.Is(err, nrclient.ErrTooLarge) || st.Calls("put") != 0 {
		t.Fatalf("err=%v calls=%d", err, st.Calls("put"))
	}
	// exactly 1 MiB is allowed
	if ok, _, err := c.Create(context.Background(), "work", "ai/b.md", []byte(strings.Repeat("a", 1<<20))); err != nil || !ok {
		t.Fatalf("1 MiB: ok=%v err=%v", ok, err)
	}
}

func TestCreate_invalidSlugNoRequest(t *testing.T) {
	c, st := newPair(t)
	_, _, err := c.Create(context.Background(), "../x", "ai/a.md", []byte("x"))
	if !errors.Is(err, nrclient.ErrRequest) || st.Calls("put") != 0 {
		t.Fatalf("err=%v calls=%d", err, st.Calls("put"))
	}
}

func TestCreate_statusClassification(t *testing.T) {
	for code, want := range map[int]error{413: nrclient.ErrTooLarge, 409: nrclient.ErrRequest, 422: nrclient.ErrRequest, 401: nrclient.ErrTokenRejected} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
		c, _ := nrclient.New(srv.URL, "tok", time.Second)
		_, _, err := c.Create(context.Background(), "work", "ai/a.md", []byte("x"))
		srv.Close()
		if !errors.Is(err, want) {
			t.Errorf("%d: err = %v, want %v", code, err, want)
		}
	}
}
