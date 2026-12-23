package objstore_test

import (
	"context"
	"io"
	"os"
	"strings"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
	"noteroot/internal/objstore/s3"
	"noteroot/internal/resources"
)

// Integration tests against a real S3 endpoint (MinIO is the tested
// backend, ADR 0007). They are skipped unless NOTEROOT_S3_TEST_ENDPOINT is
// set; scripts/minio-test.sh (make test-minio) starts a pinned MinIO
// container with throwaway credentials and runs them. Credentials come only
// from the environment and are never logged.

func realS3(t *testing.T) *s3.Store {
	t.Helper()
	ep := os.Getenv("NOTEROOT_S3_TEST_ENDPOINT")
	if ep == "" {
		t.Skip("NOTEROOT_S3_TEST_ENDPOINT not set; run make test-minio")
	}
	st, err := resources.NewS3Store(resources.S3Config{
		Endpoint:  ep,
		Bucket:    os.Getenv("NOTEROOT_S3_TEST_BUCKET"),
		Region:    "us-east-1",
		AccessKey: os.Getenv("NOTEROOT_S3_TEST_ACCESS_KEY"),
		SecretKey: os.Getenv("NOTEROOT_S3_TEST_SECRET_KEY"),
		PathStyle: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s3.New(st)
}

// prefixed confines a store to a unique run prefix so subtests start empty
// and a shared bucket is left clean.
type prefixed struct {
	objstore.Store
	p string
}

func (s prefixed) Put(ctx context.Context, k string, r io.Reader, n int64) error {
	return s.Store.Put(ctx, s.p+k, r, n)
}
func (s prefixed) Get(ctx context.Context, k string) (io.ReadCloser, error) {
	return s.Store.Get(ctx, s.p+k)
}
func (s prefixed) Head(ctx context.Context, k string) (objstore.Info, error) {
	i, err := s.Store.Head(ctx, s.p+k)
	i.Key = strings.TrimPrefix(i.Key, s.p)
	return i, err
}
func (s prefixed) Delete(ctx context.Context, k string) error { return s.Store.Delete(ctx, s.p+k) }
func (s prefixed) List(ctx context.Context, prefix, tok string, n int) (objstore.Page, error) {
	if tok != "" {
		tok = s.p + tok
	}
	pg, err := s.Store.List(ctx, s.p+prefix, tok, n)
	for i := range pg.Items {
		pg.Items[i].Key = strings.TrimPrefix(pg.Items[i].Key, s.p)
	}
	if pg.Next != "" {
		pg.Next = strings.TrimPrefix(pg.Next, s.p)
	}
	return pg, err
}

func TestMinIOContract(t *testing.T) { contractOn(t, realS3(t)) }

func TestMinIOProbe(t *testing.T) { probeOn(t, realS3(t)) }

// TestMinIONames: a real server decodes the URL path once, so keys with
// spaces, unicode, "%", "+", "#" and "?" must come back under their exact
// names (#370).
func TestMinIONames(t *testing.T) { namesOn(t, realS3(t)) }

// The same bodies against the in-process fake keep the harness itself
// (prefix wrapper, sweep, leftovers check) tested without docker.
func TestIntegrationHarnessAgainstFakeS3(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	f.IfNoneMatch = "honor"
	base := newS3(t, f)
	contractOn(t, base)
	probeOn(t, base)
	namesOn(t, base)
	if k := f.Keys(); len(k) != 0 {
		t.Fatalf("harness left objects behind: %v", k)
	}
}

func contractOn(t *testing.T, base objstore.Store) {
	objstoretest.Contract(t, func(t *testing.T) objstore.Store {
		p := "itest/" + strings.ReplaceAll(t.Name(), "/", "_") + "/"
		s := prefixed{Store: base, p: p}
		t.Cleanup(func() { sweep(t, base, p) })
		return s
	})
}

func probeOn(t *testing.T, base objstore.Store) {
	res := objstore.Probe(context.Background(), base, objstore.ProbeOptions{Addressing: "path", Prefix: "itest-probe"})
	for _, c := range []objstore.Capability{objstore.CapPut, objstore.CapGet, objstore.CapHead, objstore.CapDelete, objstore.CapListV2} {
		if !res.Has(c) {
			t.Errorf("%s: %+v", c, res.Caps[c])
		}
	}
	// Recorded, not asserted: whether conditional writes work depends on the
	// MinIO release. The compatibility doc keeps the observed answer.
	t.Logf("probe: %s", res)
	pg, err := base.List(context.Background(), "itest-probe/", "", 10)
	if err != nil || len(pg.Items) != 0 {
		t.Fatalf("probe left objects behind: %v %v", pg.Items, err)
	}
}

func sweep(t *testing.T, s objstore.Store, prefix string) {
	t.Helper()
	ctx := context.Background()
	tok := ""
	for {
		pg, err := s.List(ctx, prefix, tok, 1000)
		if err != nil {
			t.Logf("sweep list: %v", err)
			return
		}
		for _, it := range pg.Items {
			_ = s.Delete(ctx, it.Key)
		}
		if pg.Next == "" {
			return
		}
		tok = pg.Next
	}
}

func namesOn(t *testing.T, base objstore.Store) {
	t.Helper()
	ctx := context.Background()
	p := "itest-names/"
	t.Cleanup(func() { sweep(t, base, p) })
	keys := []string{p + "sub%20dir/my%20note.md", p + "ünï/é 100%.md", p + "a+b#c?d.md", p + "a b.md"}
	for _, k := range keys {
		putS(t, base, k, "body "+k)
	}
	pg, err := base.List(ctx, p, "", 0)
	if err != nil || len(pg.Items) != len(keys) {
		t.Fatalf("list %+v %v", pg.Items, err)
	}
	listed := map[string]bool{}
	for _, it := range pg.Items {
		listed[it.Key] = true
	}
	for _, k := range keys {
		if !listed[k] {
			t.Errorf("%q not listed under its exact name: %v", k, listed)
		}
		if b, err := getS(t, base, k); err != nil || b != "body "+k {
			t.Errorf("get %q: %q %v", k, b, err)
		}
		if info, err := base.Head(ctx, k); err != nil || info.Key != k {
			t.Errorf("head %q: %+v %v", k, info, err)
		}
		if err := base.Delete(ctx, k); err != nil {
			t.Errorf("delete %q: %v", k, err)
		}
	}
}
