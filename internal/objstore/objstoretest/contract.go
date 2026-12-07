// Package objstoretest holds the contract every objstore.Store must pass.
package objstoretest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"testing"
	"time"

	"noteroot/internal/objstore"
)

func put(t *testing.T, s objstore.Store, key, body string) {
	t.Helper()
	if err := s.Put(context.Background(), key, bytes.NewReader([]byte(body)), int64(len(body))); err != nil {
		t.Fatalf("put %s: %v", key, err)
	}
}

func get(t *testing.T, s objstore.Store, key string) string {
	t.Helper()
	rc, err := s.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("get %s: %v", key, err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Contract runs the shared suite against stores made by mk (one fresh,
// empty store per subtest).
func Contract(t *testing.T, mk func(*testing.T) objstore.Store) {
	ctx := context.Background()

	t.Run("roundtrip and head", func(t *testing.T) {
		s := mk(t)
		put(t, s, "a/b/one", "hello")
		if got := get(t, s, "a/b/one"); got != "hello" {
			t.Fatalf("got %q", got)
		}
		info, err := s.Head(ctx, "a/b/one")
		if err != nil || info.Size != 5 || info.Key != "a/b/one" {
			t.Fatalf("head %+v %v", info, err)
		}
		if info.ModTime.IsZero() || time.Since(info.ModTime) > time.Hour {
			t.Fatalf("modtime %v", info.ModTime)
		}
	})

	t.Run("empty object", func(t *testing.T) {
		s := mk(t)
		put(t, s, "e", "")
		if got := get(t, s, "e"); got != "" {
			t.Fatalf("got %q", got)
		}
		if info, err := s.Head(ctx, "e"); err != nil || info.Size != 0 {
			t.Fatalf("%+v %v", info, err)
		}
	})

	t.Run("missing key", func(t *testing.T) {
		s := mk(t)
		if _, err := s.Get(ctx, "nope"); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("get: %v", err)
		}
		if _, err := s.Head(ctx, "nope"); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("head: %v", err)
		}
		if err := s.Delete(ctx, "nope"); err != nil {
			t.Fatalf("delete missing must not fail: %v", err)
		}
	})

	t.Run("overwrite", func(t *testing.T) {
		s := mk(t)
		put(t, s, "k", "first-longer")
		put(t, s, "k", "second")
		if got := get(t, s, "k"); got != "second" {
			t.Fatalf("got %q", got)
		}
		if info, _ := s.Head(ctx, "k"); info.Size != 6 {
			t.Fatalf("size %d", info.Size)
		}
	})

	t.Run("delete", func(t *testing.T) {
		s := mk(t)
		put(t, s, "d", "x")
		if err := s.Delete(ctx, "d"); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Head(ctx, "d"); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("after delete: %v", err)
		}
	})

	t.Run("list prefix and pagination", func(t *testing.T) {
		s := mk(t)
		for i := range 7 {
			put(t, s, fmt.Sprintf("p/%02d", i), "x")
		}
		put(t, s, "p2/other", "x")
		put(t, s, "q/zzz", "x")

		var keys []string
		token := ""
		pages := 0
		for {
			pg, err := s.List(ctx, "p/", token, 3)
			if err != nil {
				t.Fatal(err)
			}
			if len(pg.Items) > 3 {
				t.Fatalf("page over limit: %d", len(pg.Items))
			}
			for _, it := range pg.Items {
				keys = append(keys, it.Key)
				if it.Size != 1 {
					t.Fatalf("size %d", it.Size)
				}
			}
			pages++
			if pg.Next == "" {
				break
			}
			token = pg.Next
			if pages > 10 {
				t.Fatal("pagination does not terminate")
			}
		}
		if len(keys) != 7 || pages < 3 {
			t.Fatalf("keys %v pages %d", keys, pages)
		}
		for i, k := range keys {
			if k != fmt.Sprintf("p/%02d", i) {
				t.Fatalf("order: %v", keys)
			}
		}
	})

	t.Run("list empty prefix result", func(t *testing.T) {
		s := mk(t)
		pg, err := s.List(ctx, "none/", "", 10)
		if err != nil || len(pg.Items) != 0 || pg.Next != "" {
			t.Fatalf("%+v %v", pg, err)
		}
	})

	t.Run("bad keys", func(t *testing.T) {
		s := mk(t)
		for _, k := range []string{"", "/abs", "a/../b", "a//b", "a/./b", "trailing/"} {
			if err := s.Put(ctx, k, bytes.NewReader(nil), 0); !errors.Is(err, objstore.ErrBadKey) {
				t.Errorf("put %q: %v", k, err)
			}
			if _, err := s.Get(ctx, k); !errors.Is(err, objstore.ErrBadKey) {
				t.Errorf("get %q: %v", k, err)
			}
			if _, err := s.Head(ctx, k); !errors.Is(err, objstore.ErrBadKey) {
				t.Errorf("head %q: %v", k, err)
			}
			if err := s.Delete(ctx, k); !errors.Is(err, objstore.ErrBadKey) {
				t.Errorf("delete %q: %v", k, err)
			}
		}
		for _, p := range []string{"/lead", "a/../b", "a//b"} {
			if _, err := s.List(ctx, p, "", 0); !errors.Is(err, objstore.ErrBadKey) {
				t.Errorf("list %q: %v", p, err)
			}
		}
	})

	t.Run("size mismatch is rejected", func(t *testing.T) {
		s := mk(t)
		err := s.Put(ctx, "m", bytes.NewReader([]byte("abc")), 10)
		if err == nil {
			t.Fatal("short body accepted")
		}
		if _, herr := s.Head(ctx, "m"); !errors.Is(herr, objstore.ErrNotFound) {
			t.Fatalf("partial object visible: %v", herr)
		}
	})

	t.Run("cancelled context", func(t *testing.T) {
		s := mk(t)
		put(t, s, "c", "x")
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		if _, err := s.Get(cctx, "c"); err == nil {
			t.Fatal("cancelled get succeeded")
		}
		if _, err := s.Head(cctx, "c"); err == nil {
			t.Fatal("cancelled head succeeded")
		}
		if err := s.Put(cctx, "c2", bytes.NewReader([]byte("x")), 1); err == nil {
			t.Fatal("cancelled put succeeded")
		}
		if err := s.Delete(cctx, "c"); err == nil {
			t.Fatal("cancelled delete succeeded")
		}
		if _, err := s.List(cctx, "", "", 0); err == nil {
			t.Fatal("cancelled list succeeded")
		}
		if _, err := s.Head(ctx, "c2"); !errors.Is(err, objstore.ErrNotFound) {
			t.Fatalf("cancelled put left an object: %v", err)
		}
	})
}
