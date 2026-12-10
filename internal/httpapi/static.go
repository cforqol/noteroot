package httpapi

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"strings"
	"sync"
)

// StaticHandler serves the embedded web UI with content-hash ETags.
//
// embed.FS reports a zero modtime, so http.FileServerFS never emits
// Last-Modified or an ETag and a revalidation can never answer 304:
// the service worker's refresh of every cached asset (app.js, the
// 881 KB vim.wasm, ...) became a full re-download on every page load.
// The tag is computed once per file (the embedded content is immutable
// for the life of the process) and `no-cache` makes the browser
// revalidate, so a new deploy is picked up immediately while an
// unchanged file costs only a 304.
func StaticHandler(fsys fs.FS) http.Handler {
	files := http.FileServerFS(fsys)
	var etags sync.Map // name -> quoted ETag
	etagFor := func(name string) (string, bool) {
		if v, ok := etags.Load(name); ok {
			return v.(string), true
		}
		f, err := fsys.Open(name)
		if err != nil {
			return "", false
		}
		defer func() { _ = f.Close() }() // read-only embedded file
		if st, err := f.Stat(); err != nil || st.IsDir() {
			return "", false
		}
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return "", false
		}
		tag := `"` + hex.EncodeToString(h.Sum(nil))[:32] + `"`
		etags.Store(name, tag)
		return tag, true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			files.ServeHTTP(w, r)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		// FileServer redirects /index.html to ./, so tagging it would
		// only decorate a 301.
		if strings.HasSuffix(r.URL.Path, "/index.html") || strings.HasSuffix(name, "/") || !fs.ValidPath(name) {
			files.ServeHTTP(w, r)
			return
		}
		tag, ok := etagFor(name)
		if !ok {
			files.ServeHTTP(w, r)
			return
		}
		w.Header().Set("ETag", tag)
		w.Header().Set("Cache-Control", "no-cache")
		if name == "manifest.json" {
			w.Header().Set("Content-Type", "application/manifest+json")
		}
		if etagMatches(r.Header.Get("If-None-Match"), tag) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		files.ServeHTTP(w, r)
	})
}

// etagMatches implements the weak comparison used by If-None-Match:
// a "W/" prefix on either side is ignored, so a tag weakened by the
// Gzip middleware still validates against the stored strong one.
func etagMatches(header, tag string) bool {
	if header == "" {
		return false
	}
	want := strings.TrimPrefix(tag, "W/")
	for _, c := range strings.Split(header, ",") {
		c = strings.TrimSpace(c)
		if c == "*" || strings.TrimPrefix(c, "W/") == want {
			return true
		}
	}
	return false
}

var gzipPool = sync.Pool{New: func() any { return gzip.NewWriter(io.Discard) }}

func compressibleType(ct string) bool {
	mt, _, err := mime.ParseMediaType(ct)
	if err != nil {
		return false
	}
	switch {
	case strings.HasPrefix(mt, "text/") && mt != "text/event-stream":
		return true
	case strings.HasSuffix(mt, "+json"), strings.HasSuffix(mt, "+xml"):
		return true
	}
	switch mt {
	case "application/json", "application/javascript", "application/xml", "application/wasm", "image/svg+xml":
		return true
	}
	return false
}

// Gzip compresses text-like responses (the UI's JS/CSS/HTML/wasm and
// every JSON API reply) for clients that accept it. Already-compressed
// or binary types, event streams, range requests and bodyless statuses
// pass through untouched.
func Gzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Accept-Encoding")
		if r.Method == http.MethodHead || r.Header.Get("Range") != "" ||
			!strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipWriter{ResponseWriter: w}
		defer gw.close()
		next.ServeHTTP(gw, r)
	})
}

type gzipWriter struct {
	http.ResponseWriter
	zw      *gzip.Writer
	decided bool
}

func (g *gzipWriter) decide(status int) {
	if g.decided {
		return
	}
	g.decided = true
	h := g.Header()
	if status < 200 || status == http.StatusNoContent || status == http.StatusNotModified ||
		status == http.StatusPartialContent || h.Get("Content-Encoding") != "" ||
		!compressibleType(h.Get("Content-Type")) {
		return
	}
	h.Set("Content-Encoding", "gzip")
	h.Del("Content-Length")
	if tag := h.Get("ETag"); tag != "" && !strings.HasPrefix(tag, "W/") {
		h.Set("ETag", "W/"+tag)
	}
	g.zw = gzipPool.Get().(*gzip.Writer)
	g.zw.Reset(g.ResponseWriter)
}

func (g *gzipWriter) WriteHeader(status int) {
	g.decide(status)
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipWriter) Write(p []byte) (int, error) {
	g.decide(http.StatusOK)
	if g.zw != nil {
		return g.zw.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipWriter) Flush() {
	if g.zw != nil {
		_ = g.zw.Flush()
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (g *gzipWriter) Unwrap() http.ResponseWriter { return g.ResponseWriter }

func (g *gzipWriter) close() {
	if g.zw != nil {
		_ = g.zw.Close()
		g.zw.Reset(io.Discard)
		gzipPool.Put(g.zw)
		g.zw = nil
	}
}
