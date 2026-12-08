package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/objstore/s3"
	"noteroot/internal/resources"
)

func newS3(t *testing.T, f *objstoretest.FakeS3) *s3.Store {
	t.Helper()
	st, err := resources.NewS3Store(resources.S3Config{
		Endpoint: f.URL, Bucket: f.Bucket, Region: "us-east-1",
		AccessKey: "AKIDEXAMPLE", SecretKey: "secret-do-not-leak", PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s3.New(st)
}

func TestS3Contract(t *testing.T) {
	objstoretest.Contract(t, func(t *testing.T) objstore.Store {
		f := objstoretest.NewFakeS3("bkt")
		t.Cleanup(f.Close)
		return newS3(t, f)
	})
}

func TestS3TypedErrorsAndNoLeak(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	ctx := context.Background()
	put := func() error { return s.Put(ctx, "k", bytes.NewReader([]byte("x")), 1) }

	cases := []struct {
		status int
		want   error
	}{
		{http.StatusForbidden, objstore.ErrAccessDenied},
		{http.StatusUnauthorized, objstore.ErrAccessDenied},
		{http.StatusServiceUnavailable, objstore.ErrUnavailable},
		{http.StatusInternalServerError, objstore.ErrUnavailable},
		{http.StatusTooManyRequests, objstore.ErrUnavailable},
		{http.StatusGatewayTimeout, objstore.ErrTimeout},
		{http.StatusRequestTimeout, objstore.ErrTimeout},
	}
	for _, c := range cases {
		f.Inject = func(*http.Request) int { return c.status }
		for name, err := range map[string]error{
			"put":  put(),
			"get":  func() error { _, e := s.Get(ctx, "k"); return e }(),
			"head": func() error { _, e := s.Head(ctx, "k"); return e }(),
			"del":  s.Delete(ctx, "k"),
			"list": func() error { _, e := s.List(ctx, "", "", 0); return e }(),
		} {
			if !errors.Is(err, c.want) {
				t.Errorf("%d %s: got %v want %v", c.status, name, err, c.want)
			}
			if err != nil {
				for _, bad := range []string{"X-Amz-Signature", "AKIDEXAMPLE", "secret-do-not-leak", f.URL} {
					if strings.Contains(err.Error(), bad) {
						t.Errorf("%d %s: error leaks %q: %v", c.status, name, bad, err)
					}
				}
			}
		}
	}
}

func TestS3ClientTimeoutIsTimeout(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	f.Inject = func(*http.Request) int { time.Sleep(300 * time.Millisecond); return 0 }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err := s.Get(ctx, "k")
	if !errors.Is(err, objstore.ErrTimeout) {
		t.Fatalf("got %v", err)
	}
}

func TestS3ConnectionRefusedIsUnavailable(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	s := newS3(t, f)
	f.Close()
	_, err := s.Head(context.Background(), "k")
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(err.Error(), "X-Amz-Signature") {
		t.Fatalf("leak: %v", err)
	}
}

func TestS3PutMidwayFailureLeavesNothing(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	f.Inject = func(r *http.Request) int {
		if r.Method == http.MethodPut {
			return http.StatusServiceUnavailable
		}
		return 0
	}
	err := s.Put(context.Background(), "a/b", bytes.NewReader([]byte("data")), 4)
	if !errors.Is(err, objstore.ErrUnavailable) {
		t.Fatalf("got %v", err)
	}
	if len(f.Keys()) != 0 {
		t.Fatalf("object visible after failed put: %v", f.Keys())
	}
}
