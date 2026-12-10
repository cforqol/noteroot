package httpapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"noteroot/internal/config"
)

// BenchmarkListTags measures GET /tags on a 3000-note vault (#138).
func BenchmarkListTags(b *testing.B) {
	files := map[string]string{}
	for i := 0; i < 3000; i++ {
		files[fmt.Sprintf("d%d/n%d.md", i%30, i)] = fmt.Sprintf("---\ntags: [t%d, shared]\n---\nnote %d\n", i%50, i)
	}
	srv := newTestServer(b, config.AuthNone, notesFixture(b, files))
	do := func() {
		rec := httptest.NewRecorder()
		srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/n/work/tags", nil))
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d", rec.Code)
		}
	}
	do()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		do()
	}
}
