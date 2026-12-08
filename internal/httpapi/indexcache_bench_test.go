package httpapi

import (
	"context"
	"fmt"
	"testing"
)

// benchRefresh measures the per-request index refresh cost on a 3000-note
// vault: refreshForce is the pre-#137 behaviour (rescan every request),
// refreshThrottled is the cached path.
func benchRefresh(b *testing.B, mode refreshMode) {
	files := map[string]string{}
	for i := 0; i < 3000; i++ {
		files[fmt.Sprintf("d%d/n%d.md", i%30, i)] = fmt.Sprintf("---\ntags: [t%d]\n---\nnote %d [[n%d]]\n", i%50, i, (i+1)%3000)
	}
	f, v := newCacheFixtureTB(b, files)
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, err := f.c.open(ctx, nb)
	if err != nil {
		b.Fatal(err)
	}
	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := h.Refresh(ctx, v, mode); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkIndexRefresh_noteOpen is the hot note-open path of #221: the
// throttled refresh plus the opened note's own stat and row check.
func BenchmarkIndexRefresh_noteOpen(b *testing.B) {
	files := map[string]string{}
	for i := 0; i < 3000; i++ {
		files[fmt.Sprintf("d%d/n%d.md", i%30, i)] = fmt.Sprintf("---\ntags: [t%d]\n---\nnote %d [[n%d]]\n", i%50, i, (i+1)%3000)
	}
	f, v := newCacheFixtureTB(b, files)
	nb, _ := f.srv.reg.Get("work")
	ctx := context.Background()
	h, err := f.c.open(ctx, nb)
	if err != nil {
		b.Fatal(err)
	}
	if err := h.Refresh(ctx, v, refreshForce); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if err := h.RefreshNote(ctx, v, "d0/n0.md"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkIndexRefresh_rescanEveryRequest(b *testing.B) { benchRefresh(b, refreshForce) }
func BenchmarkIndexRefresh_throttled(b *testing.B)          { benchRefresh(b, refreshThrottled) }
