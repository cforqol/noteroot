package httpapi

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"noteroot/internal/config"
)

func getRes(t *testing.T, srv *Server, target string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	srv.http.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func uploadSha(t *testing.T, srv *Server, name, mime string, body []byte) string {
	t.Helper()
	up := postResource(t, srv, "work", name, mime, body)
	if up.Code != http.StatusCreated {
		t.Fatalf("upload %s (%s) = %d %s", name, mime, up.Code, up.Body)
	}
	var raw map[string]any
	decodeJSON(t, up, &raw)
	return raw["sha"].(string)
}

// An SVG with a Content-Type parameter must not be accepted as an
// attachment: the exact-match guard used to let it through.
func TestUpload_svgWithCharsetRefused(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	for _, m := range []string{"image/svg+xml;charset=utf-8", "image/svg+xml; charset=UTF-8", "IMAGE/SVG+XML ;x=1"} {
		rec := postResource(t, srv, "work", "evil.svg", m, []byte("<svg onload=alert(1)/>"))
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("upload %q = %d, want 415", m, rec.Code)
		}
	}
}

// Whatever MIME is stored, the resource route may only render passive
// types inline; active content is a download, and the response is
// always nosniff + sandboxed.
func TestGetResource_activeContentIsDownloadOnly(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	for _, m := range []string{"text/html", "text/html; charset=utf-8", "application/xhtml+xml", "text/xml", "application/javascript"} {
		sha := uploadSha(t, srv, "x.bin", m, []byte("<script>alert(1)</script>"+m))
		rec := getRes(t, srv, "/n/work/resources/"+sha)
		if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Errorf("%s: Content-Type = %q, want application/octet-stream", m, ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(cd, "attachment") {
			t.Errorf("%s: Content-Disposition = %q, want attachment", m, cd)
		}
		if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing nosniff", m)
		}
		if rec.Header().Get("Content-Security-Policy") != "sandbox" {
			t.Errorf("%s: CSP = %q, want sandbox", m, rec.Header().Get("Content-Security-Policy"))
		}
	}
}

func TestGetResource_passiveTypesStayInline(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	sha := uploadSha(t, srv, "p.png", "image/png; foo=bar", []byte("\x89PNG-inline"))
	rec := getRes(t, srv, "/n/work/resources/"+sha)
	if ct := rec.Header().Get("Content-Type"); ct != "image/png" {
		t.Errorf("Content-Type = %q, want image/png", ct)
	}
	if cd := rec.Header().Get("Content-Disposition"); cd != "" {
		t.Errorf("Content-Disposition = %q, want none for an inline image", cd)
	}
	if rec.Header().Get("Content-Security-Policy") != "sandbox" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("image must still carry sandbox CSP and nosniff: %v", rec.Header())
	}
}

func TestGetResource_cacheControl(t *testing.T) {
	t.Run("plain notebook stays immutable", func(t *testing.T) {
		srv := newTestServer(t, config.AuthNone, resourceFixture(t))
		sha := uploadSha(t, srv, "p.png", "image/png", []byte("\x89PNG-plain"))
		cc := getRes(t, srv, "/n/work/resources/"+sha).Header().Get("Cache-Control")
		if !strings.Contains(cc, "immutable") {
			t.Errorf("Cache-Control = %q, want immutable", cc)
		}
	})
	t.Run("encrypted notebook is no-store", func(t *testing.T) {
		srv := encServer(t, map[string]string{"a.md": "x"})
		sha := uploadSha(t, srv, "p.png", "image/png", []byte("\x89PNG-enc"))
		enableEnc(t, srv)
		rec := getRes(t, srv, "/n/work/resources/"+sha)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cc)
		}
	})
	t.Run("locked notebook is no-store", func(t *testing.T) {
		c := newLockClient(t, map[string]string{"a.md": "x"})
		sha := uploadSha(t, c.srv, "p.png", "image/png", []byte("\x89PNG-lock"))
		if rec := c.setLock("", "notebook", "hunter2hunter2"); rec.Code >= 300 {
			t.Fatalf("setLock = %d %s", rec.Code, rec.Body)
		}
		if rec := c.unlock("", "hunter2hunter2"); rec.Code >= 300 {
			t.Fatalf("unlock = %d %s", rec.Code, rec.Body)
		}
		rec := c.do(http.MethodGet, "/n/work/resources/"+sha, "", nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d", rec.Code)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", cc)
		}
	})
}

// Chromium's PDF viewer refuses a sandboxed document, so a PDF is served
// without the sandbox CSP (nosniff stays).
func TestGetResource_pdfOmitsSandboxCSP(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	sha := uploadSha(t, srv, "doc.pdf", "application/pdf", []byte("%PDF-1.4 pdf body"))
	rec := getRes(t, srv, "/n/work/resources/"+sha)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); strings.Contains(csp, "sandbox") {
		t.Errorf("pdf CSP = %q, must not sandbox", csp)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("pdf lost nosniff")
	}
}

// A download is named after the original upload, not the sha.
func TestGetResource_downloadUsesOriginalFilename(t *testing.T) {
	srv := newTestServer(t, config.AuthNone, resourceFixture(t))
	sha := uploadSha(t, srv, "my%20report%20%C3%A9.html", "text/html", []byte("<b>named</b>"))
	cd := getRes(t, srv, "/n/work/resources/"+sha).Header().Get("Content-Disposition")
	if !strings.HasPrefix(cd, `attachment; filename="my report _.html"`) || strings.Contains(cd, sha) {
		t.Errorf("Content-Disposition = %q", cd)
	}
	if !strings.Contains(cd, "filename*=UTF-8''my%20report%20%C3%A9.html") {
		t.Errorf("no UTF-8 filename* in %q", cd)
	}
}

func TestContentDispositionAttachment(t *testing.T) {
	if got := contentDispositionAttachment("", "abc123"); got != `attachment; filename="abc123"` {
		t.Errorf("sha fallback = %q", got)
	}
	got := contentDispositionAttachment("a\"b\\c\r\nd.bin", "x")
	quoted := strings.SplitN(got, "; filename*", 2)[0]
	if strings.ContainsAny(quoted, "\r\n\\") || strings.Count(quoted, `"`) != 2 {
		t.Errorf("unsafe quoted string: %q", got)
	}
	if got := contentDispositionAttachment("../../etc/passwd", "x"); strings.Contains(got, "/") {
		t.Errorf("path kept: %q", got)
	}
}
