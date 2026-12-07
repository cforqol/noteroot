package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

func TestScopedRefusesForeignKeys(t *testing.T) {
	ctx := context.Background()
	mem := NewMem()
	a, _ := NewKeyspace("s", "nb")
	b, _ := NewKeyspace("s", "nb2")
	sa := Scoped(mem, a)

	if err := sa.Put(ctx, a.Blob(sha64), bytes.NewReader([]byte("x")), 1); err != nil {
		t.Fatal(err)
	}
	foreign := b.Blob(sha64)
	if err := sa.Put(ctx, foreign, bytes.NewReader([]byte("x")), 1); !errors.Is(err, ErrBadKey) {
		t.Fatalf("put foreign: %v", err)
	}
	if _, err := sa.Get(ctx, foreign); !errors.Is(err, ErrBadKey) {
		t.Fatalf("get foreign: %v", err)
	}
	if _, err := sa.Head(ctx, foreign); !errors.Is(err, ErrBadKey) {
		t.Fatalf("head foreign: %v", err)
	}
	if err := sa.Delete(ctx, foreign); !errors.Is(err, ErrBadKey) {
		t.Fatalf("delete foreign: %v", err)
	}
	// Listing is confined to the notebook: a foreign or empty prefix is refused.
	for _, p := range []string{b.Prefix(), "", "s/"} {
		if _, err := sa.List(ctx, p, "", 0); !errors.Is(err, ErrBadKey) {
			t.Fatalf("list %q: %v", p, err)
		}
	}
	// nb2 data is never visible through nb's scope.
	_ = mem.Put(ctx, foreign, bytes.NewReader([]byte("y")), 1)
	pg, err := sa.List(ctx, a.Prefix(), "", 0)
	if err != nil || len(pg.Items) != 1 {
		t.Fatalf("%+v %v", pg, err)
	}
}

func TestBlobsReadFallbackToLegacyKey(t *testing.T) {
	ctx := context.Background()
	mem := NewMem()
	ks, _ := NewKeyspace("s", "nb")
	bl := NewBlobs(mem, ks)

	// An old deployment stored the bare sha.
	_ = mem.Put(ctx, LegacyBlobKey(sha64), bytes.NewReader([]byte("old")), 3)

	rc, err := bl.Get(ctx, sha64)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "old" {
		t.Fatalf("got %q", b)
	}
	if info, err := bl.Head(ctx, sha64); err != nil || info.Size != 3 {
		t.Fatalf("%+v %v", info, err)
	}

	// New writes go to the scoped key and never touch or delete the legacy one.
	if err := bl.Put(ctx, sha64, bytes.NewReader([]byte("new!")), 4); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.Head(ctx, ks.Blob(sha64)); err != nil {
		t.Fatalf("scoped key missing: %v", err)
	}
	if info, _ := mem.Head(ctx, LegacyBlobKey(sha64)); info.Size != 3 {
		t.Fatal("legacy object was changed")
	}
	// Scoped wins when both exist.
	rc, _ = bl.Get(ctx, sha64)
	b, _ = io.ReadAll(rc)
	_ = rc.Close()
	if string(b) != "new!" {
		t.Fatalf("got %q", b)
	}
	// Delete removes the scoped copy only.
	if err := bl.Delete(ctx, sha64); err != nil {
		t.Fatal(err)
	}
	if _, err := mem.Head(ctx, ks.Blob(sha64)); !errors.Is(err, ErrNotFound) {
		t.Fatal("scoped copy still there")
	}
	if _, err := mem.Head(ctx, LegacyBlobKey(sha64)); err != nil {
		t.Fatal("legacy copy deleted")
	}
}

func TestBlobsMissingAndBadSHA(t *testing.T) {
	ctx := context.Background()
	ks, _ := NewKeyspace("s", "nb")
	bl := NewBlobs(NewMem(), ks)
	if _, err := bl.Get(ctx, sha64); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := bl.Head(ctx, sha64); !errors.Is(err, ErrNotFound) {
		t.Fatalf("%v", err)
	}
	if _, err := bl.Get(ctx, "nope"); !errors.Is(err, ErrBadKey) {
		t.Fatalf("%v", err)
	}
	if err := bl.Put(ctx, "nope", bytes.NewReader(nil), 0); !errors.Is(err, ErrBadKey) {
		t.Fatalf("%v", err)
	}
}

func TestBlobsLegacyErrorOtherThanNotFoundIsKept(t *testing.T) {
	ctx := context.Background()
	ks, _ := NewKeyspace("s", "nb")
	bl := NewBlobs(failing{err: ErrUnavailable}, ks)
	if _, err := bl.Get(ctx, sha64); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("%v", err)
	}
}

type failing struct{ err error }

func (f failing) Put(context.Context, string, io.Reader, int64) error { return f.err }
func (f failing) Get(context.Context, string) (io.ReadCloser, error)  { return nil, f.err }
func (f failing) Head(context.Context, string) (Info, error)          { return Info{}, f.err }
func (f failing) Delete(context.Context, string) error                { return f.err }
func (f failing) List(context.Context, string, string, int) (Page, error) {
	return Page{}, f.err
}
