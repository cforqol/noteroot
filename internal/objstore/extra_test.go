package objstore_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"noteroot/internal/objstore"
	"noteroot/internal/objstore/objstoretest"
)

func TestFSConstructionAndEdges(t *testing.T) {
	if _, err := objstore.NewFS(""); err == nil {
		t.Fatal("empty root accepted")
	}
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := objstore.NewFS(filepath.Join(blocker, "sub")); err == nil {
		t.Fatal("root under a file accepted")
	}
	s, _ := objstore.NewFS(t.TempDir())
	ctx := context.Background()
	if err := s.Put(ctx, "dir/leaf", bytes.NewReader([]byte("x")), 1); err != nil {
		t.Fatal(err)
	}
	// A key that is a directory of other keys is not an object.
	if _, err := s.Get(ctx, "dir"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("get dir: %v", err)
	}
	if _, err := s.Head(ctx, "dir"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("head dir: %v", err)
	}
	// A key below an existing object cannot be created.
	if err := s.Put(ctx, "dir/leaf/deeper", bytes.NewReader([]byte("x")), 1); err == nil {
		t.Fatal("put below an object succeeded")
	}
	if err := s.Put(ctx, "neg", bytes.NewReader(nil), -1); err == nil {
		t.Fatal("negative size accepted")
	}
}

func TestMemNegativeSize(t *testing.T) {
	if err := objstore.NewMem().Put(context.Background(), "k", bytes.NewReader(nil), -1); err == nil {
		t.Fatal("accepted")
	}
}

func TestS3MoreMappings(t *testing.T) {
	f := objstoretest.NewFakeS3("bkt")
	defer f.Close()
	s := newS3(t, f)
	ctx := context.Background()

	f.Inject = func(*http.Request) int { return http.StatusBadRequest }
	if err := s.Delete(ctx, "k"); err == nil || errors.Is(err, objstore.ErrUnavailable) || errors.Is(err, objstore.ErrAccessDenied) {
		t.Fatalf("400: %v", err)
	}
	f.Inject = func(*http.Request) int { return http.StatusNotFound }
	if _, err := s.List(ctx, "", "", 0); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("404 on list: %v", err)
	}
	f.Inject = nil

	if err := s.Put(ctx, "k", bytes.NewReader(nil), -1); err == nil {
		t.Fatal("negative size accepted")
	}
	if err := s.Put(ctx, "a/../k", bytes.NewReader(nil), 0); !errors.Is(err, objstore.ErrBadKey) {
		t.Fatalf("%v", err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := s.Head(cctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
}

func TestS3ListDecodeError(t *testing.T) {
	bad := objstoretest.NewGarbageListServer("bkt")
	defer bad.Close()
	sb := newS3(t, bad)
	if _, err := sb.List(context.Background(), "", "", 0); err == nil {
		t.Fatal("garbage list decoded")
	}
}
