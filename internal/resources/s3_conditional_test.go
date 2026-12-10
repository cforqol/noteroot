package resources

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// PutObjectIfAbsent signs and sends If-None-Match: * and surfaces a 412 as
// a StatusError the caller can map.
func TestPutObjectIfAbsentSendsTheSignedCondition(t *testing.T) {
	var gotCond, gotAuth string
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotCond, gotAuth = r.Header.Get("If-None-Match"), r.Header.Get("Authorization")
		w.WriteHeader(status)
	}))
	defer srv.Close()
	st, err := NewS3Store(S3Config{Endpoint: srv.URL, Bucket: "b", Region: "us-east-1", AccessKey: "AK", SecretKey: "SK", PathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutObjectIfAbsent(context.Background(), "k", strings.NewReader("x"), 1, "text/plain"); err != nil {
		t.Fatal(err)
	}
	if gotCond != "*" || !strings.Contains(gotAuth, "if-none-match") {
		t.Fatalf("condition %q not sent and signed (auth signs: %q)", gotCond, gotAuth)
	}
	status = http.StatusPreconditionFailed
	err = st.PutObjectIfAbsent(context.Background(), "k", strings.NewReader("x"), 1, "text/plain")
	var se *StatusError
	if !errors.As(err, &se) || se.Status != http.StatusPreconditionFailed {
		t.Fatalf("err = %v", err)
	}
}
