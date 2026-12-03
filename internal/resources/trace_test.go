package resources

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	rlog "noteroot/internal/log"
)

func traceLog(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	SetLogger(slog.New(rlog.WithRequestIDs(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level}))))
	t.Cleanup(func() { SetLogger(nil) })
	return &buf
}

func traceLines(t *testing.T, buf *bytes.Buffer, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(bytes.NewReader(buf.Bytes()))
	for sc.Scan() {
		m := map[string]any{}
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("bad log line %q: %v", sc.Text(), err)
		}
		if m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

func TestS3_requestsAreTracedAtDebug(t *testing.T) {
	f := newFakeS3(t)
	s := newS3StoreFor(t, f)
	buf := traceLog(t, slog.LevelDebug)

	sha, _, _, err := s.Put(strings.NewReader("traced"))
	if err != nil {
		t.Fatal(err)
	}
	if !s.Has(sha) {
		t.Fatal("object should exist")
	}

	lines := traceLines(t, buf, "s3 request")
	if len(lines) < 2 {
		t.Fatalf("want a line per request, got %d: %s", len(lines), buf)
	}
	put := lines[0]
	if put["level"] != "DEBUG" || put["method"] != http.MethodPut || put["status"] != float64(http.StatusOK) ||
		put["host"] != strings.TrimPrefix(f.srv.URL, "http://") || !strings.HasSuffix(put["key"].(string), sha) {
		t.Errorf("put line = %v", put)
	}
	if _, ok := put["dur_ms"].(float64); !ok {
		t.Errorf("no duration: %v", put)
	}
	if last := lines[len(lines)-1]; last["method"] != http.MethodHead {
		t.Errorf("last line = %v", last)
	}
	for _, secret := range []string{"X-Amz-Signature", "X-Amz-Credential", "AKIDEXAMPLE", "SECRETKEY", "Authorization"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("trace leaks %q: %s", secret, buf)
		}
	}
}

func TestS3_failedRequestIsTracedWithoutTheSignedURL(t *testing.T) {
	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	origin := dead.URL
	dead.Close()
	s, err := NewS3Store(S3Config{Endpoint: origin, Bucket: "testbucket", Region: "us-east-1",
		AccessKey: "AKIDEXAMPLE", SecretKey: "SECRETKEY", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	s.hc.Timeout = 2 * time.Second
	buf := traceLog(t, slog.LevelDebug)

	if err := s.Delete(mustSHA(t, "gone")); err == nil {
		t.Fatal("expected an error from an unreachable store")
	}
	lines := traceLines(t, buf, "s3 request")
	if len(lines) != 1 {
		t.Fatalf("lines = %s", buf)
	}
	if _, has := lines[0]["status"]; has || lines[0]["err"] == nil || lines[0]["method"] != http.MethodDelete {
		t.Errorf("line = %v", lines[0])
	}
	for _, secret := range []string{"X-Amz-Signature", "X-Amz-Credential", "AKIDEXAMPLE"} {
		if strings.Contains(buf.String(), secret) {
			t.Errorf("trace leaks %q: %s", secret, buf)
		}
	}
}

// Above Debug, and without a logger, a request costs nothing extra.
func TestS3_traceIsDebugOnly(t *testing.T) {
	f := newFakeS3(t)
	s := newS3StoreFor(t, f)
	buf := traceLog(t, slog.LevelInfo)
	if _, _, _, err := s.Put(strings.NewReader("quiet")); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != 0 {
		t.Errorf("logged above debug: %s", buf)
	}
	SetLogger(nil)
	if _, _, _, err := s.Put(strings.NewReader("silent")); err != nil {
		t.Fatal(err)
	}
}

// #135: a store bound to a request's context puts that request's id on
// every trace line, whether the call takes a context itself (Ping) or not.
func TestS3_boundStoreTracesCarryTheRequestID(t *testing.T) {
	f := newFakeS3(t)
	base := newS3StoreFor(t, f)
	buf := traceLog(t, slog.LevelDebug)
	ctx := rlog.WithRequestID(context.Background(), "req-1")
	bound := BindRequest(base, ctx)

	sha, _, _, err := bound.Put(strings.NewReader("with id"))
	if err != nil {
		t.Fatal(err)
	}
	if !bound.Has(sha) {
		t.Fatal("object should exist")
	}
	if err := bound.(*S3Store).Ping(ctx); err != nil {
		t.Fatal(err)
	}
	lines := traceLines(t, buf, "s3 request")
	if len(lines) < 3 {
		t.Fatalf("lines = %s", buf)
	}
	for _, l := range lines {
		if l["request_id"] != "req-1" {
			t.Errorf("line lacks the request id: %v", l)
		}
	}

	// The unbound store, and a local store, are unaffected.
	buf.Reset()
	if !base.Has(sha) {
		t.Fatal("object should exist")
	}
	for _, l := range traceLines(t, buf, "s3 request") {
		if _, has := l["request_id"]; has {
			t.Errorf("unbound store invented a request id: %v", l)
		}
	}
	local, _ := NewLocalStore(t.TempDir())
	if BindRequest(local, ctx) != Store(local) {
		t.Error("a local store must come back as is")
	}
}
