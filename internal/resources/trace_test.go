package resources

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func traceLog(t *testing.T, level slog.Level) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	SetLogger(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: level})))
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
