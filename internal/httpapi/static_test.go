package httpapi

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"noteroot/web"
)

func testStaticFS() fstest.MapFS {
	return fstest.MapFS{
		"index.html": {Data: []byte("<html>" + strings.Repeat("hello ", 200) + "</html>")},
		"app.js":     {Data: []byte("console.log(1);")},
		"lib/a.js":   {Data: []byte("export const a = 1;")},
	}
}

func TestStaticHandlerSetsETagAndRevalidates(t *testing.T) {
	h := StaticHandler(testStaticFS())

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/app.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" || !strings.HasPrefix(etag, `"`) {
		t.Fatalf("ETag = %q, want quoted strong tag", etag)
	}
	if cc := rec.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("Cache-Control = %q, want no-cache", cc)
	}

	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional status = %d, want 304", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("304 carried a body of %d bytes", rec.Body.Len())
	}

	req = httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("If-None-Match", `"stale"`)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.Len() == 0 {
		t.Fatalf("stale validator: status=%d len=%d, want 200 with body", rec.Code, rec.Body.Len())
	}
}

func TestStaticHandlerETagDiffersPerContent(t *testing.T) {
	h := StaticHandler(testStaticFS())
	get := func(p string) string {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		return rec.Header().Get("ETag")
	}
	if get("/app.js") == get("/lib/a.js") {
		t.Fatal("different files share an ETag")
	}
	first := get("/app.js")
	if second := get("/app.js"); first != second {
		t.Fatal("ETag is not stable across requests")
	}
}

func TestStaticHandlerRootServesIndexWithETag(t *testing.T) {
	h := StaticHandler(testStaticFS())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("root has no ETag")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("root conditional = %d, want 304", rec.Code)
	}
}

func TestStaticHandlerMissingFile(t *testing.T) {
	h := StaticHandler(testStaticFS())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/nope.js", nil))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if rec.Header().Get("ETag") != "" {
		t.Fatal("404 must not carry an ETag")
	}
}

func TestStaticHandlerDirectoryHasNoETag(t *testing.T) {
	h := StaticHandler(testStaticFS())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/lib/", nil))
	if rec.Header().Get("ETag") != "" {
		t.Fatal("directory listing must not carry an ETag")
	}
}

func TestStaticHandlerPostPassesThrough(t *testing.T) {
	h := StaticHandler(testStaticFS())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/app.js", nil))
	if rec.Header().Get("ETag") != "" {
		t.Fatal("POST must not get an ETag")
	}
}

func gzipTestHandler(ct string, body string, status int) http.Handler {
	return Gzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", ct)
		w.Header().Set("Content-Length", "999")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
}

func TestGzipCompressesJSON(t *testing.T) {
	body := strings.Repeat(`{"a":1}`, 500)
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip, br")
	rec := httptest.NewRecorder()
	gzipTestHandler("application/json; charset=utf-8", body, 200).ServeHTTP(rec, req)

	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("Content-Encoding = %q", rec.Header().Get("Content-Encoding"))
	}
	if rec.Header().Get("Content-Length") != "" {
		t.Fatal("stale Content-Length kept")
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q", rec.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if string(got) != body {
		t.Fatal("round trip mismatch")
	}
	if rec.Body.Len() >= len(body) {
		t.Fatalf("not smaller: %d >= %d", rec.Body.Len(), len(body))
	}
}

func TestGzipSkips(t *testing.T) {
	cases := []struct {
		name   string
		ct     string
		status int
		hdr    map[string]string
		method string
	}{
		{"no accept-encoding", "application/json", 200, map[string]string{"Accept-Encoding": ""}, "GET"},
		{"image", "image/png", 200, nil, "GET"},
		{"already gzip", "application/gzip", 200, nil, "GET"},
		{"zip", "application/zip", 200, nil, "GET"},
		{"sse", "text/event-stream", 200, nil, "GET"},
		{"range", "text/plain", 206, map[string]string{"Range": "bytes=0-5"}, "GET"},
		{"not modified", "text/plain", 304, nil, "GET"},
		{"no content", "text/plain", 204, nil, "GET"},
		{"head", "text/plain", 200, nil, "HEAD"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, "/x", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			for k, v := range c.hdr {
				if v == "" {
					req.Header.Del(k)
				} else {
					req.Header.Set(k, v)
				}
			}
			rec := httptest.NewRecorder()
			gzipTestHandler(c.ct, strings.Repeat("x", 100), c.status).ServeHTTP(rec, req)
			if rec.Header().Get("Content-Encoding") != "" {
				t.Fatalf("unexpectedly encoded: %q", rec.Header().Get("Content-Encoding"))
			}
		})
	}
}

func TestGzipSkipsAlreadyEncoded(t *testing.T) {
	h := Gzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.Header().Set("Content-Encoding", "br")
		_, _ = io.WriteString(w, "payload")
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "br" || rec.Body.String() != "payload" {
		t.Fatalf("double-encoded: %q %q", rec.Header().Get("Content-Encoding"), rec.Body.String())
	}
}

func TestGzipImplicitHeaderAndFlush(t *testing.T) {
	h := Gzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, strings.Repeat("a", 300))
		w.(http.Flusher).Flush()
		_, _ = io.WriteString(w, "tail")
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	zr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(zr)
	if string(got) != strings.Repeat("a", 300)+"tail" {
		t.Fatalf("body = %q", got)
	}
}

func TestGzipFlushOnPassThroughResponse(t *testing.T) {
	h := Gzip(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
	}))
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if !rec.Flushed || rec.Body.String() != "data: 1\n\n" {
		t.Fatalf("flushed=%v body=%q", rec.Flushed, rec.Body.String())
	}
}

func TestGzipWithStaticHandlerKeepsConditional(t *testing.T) {
	h := Gzip(StaticHandler(testStaticFS()))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("index.html not compressed: %v", rec.Header())
	}
	etag := rec.Header().Get("ETag")
	if !strings.HasPrefix(etag, "W/") {
		t.Fatalf("compressed ETag must be weak, got %q", etag)
	}
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("conditional through gzip = %d, want 304", rec.Code)
	}
}

func TestServerStaticAssetsAreCompressedAndRevalidatable(t *testing.T) {
	s := newTestServer(t, "none", nil)
	req := httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatal("app.js not gzipped by the real server chain")
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("no ETag from real server chain")
	}
	req = httptest.NewRequest(http.MethodGet, "/app.js", nil)
	req.Header.Set("If-None-Match", etag)
	rec = httptest.NewRecorder()
	s.http.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("revalidation = %d, want 304", rec.Code)
	}
}

func TestCompressibleType(t *testing.T) {
	yes := []string{"text/html; charset=utf-8", "application/json", "application/javascript", "text/javascript", "application/wasm", "image/svg+xml", "application/manifest+json", "application/atom+xml"}
	no := []string{"", "image/png", "application/octet-stream", "text/event-stream", "application/zip", "bad/;;"}
	for _, ct := range yes {
		if !compressibleType(ct) {
			t.Errorf("%q should compress", ct)
		}
	}
	for _, ct := range no {
		if compressibleType(ct) {
			t.Errorf("%q should not compress", ct)
		}
	}
}

func TestGzipWriterUnwrap(t *testing.T) {
	rec := httptest.NewRecorder()
	if (&gzipWriter{ResponseWriter: rec}).Unwrap() != http.ResponseWriter(rec) {
		t.Fatal("Unwrap must return the underlying writer")
	}
}

func TestStaticHandlerServesManifestAsWebManifest(t *testing.T) {
	h := StaticHandler(fstest.MapFS{"manifest.json": {Data: []byte(`{"name":"x"}`)}})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/manifest.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/manifest+json" {
		t.Fatalf("Content-Type = %q, want application/manifest+json", ct)
	}
}

func TestStaticHandlerServesEmbeddedIconsWithTypes(t *testing.T) {
	h := StaticHandler(web.FS)
	for path, want := range map[string]string{
		"/icons/icon-192.png":          "image/png",
		"/icons/icon-512.png":          "image/png",
		"/icons/icon-maskable-512.png": "image/png",
		"/icons/apple-touch-icon.png":  "image/png",
		"/icon.svg":                    "image/svg+xml",
		"/manifest.json":               "application/manifest+json",
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Errorf("%s: status = %d, want 200", path, rec.Code)
		}
		if ct := rec.Header().Get("Content-Type"); ct != want {
			t.Errorf("%s: Content-Type = %q, want %q", path, ct, want)
		}
	}
}
