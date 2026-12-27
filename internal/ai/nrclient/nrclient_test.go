package nrclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func serve(t *testing.T, h http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	c, err := New(srv.URL, "tok-secret", 2*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func jsonReply(code int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}
}

const treeBody = `{"name":"work","path":"","isDir":true,"encrypted":false,"children":[
 {"name":"a.md","path":"a.md","isDir":false,"size":10,"modTime":111},
 {"name":"sub","path":"sub","isDir":true,"children":[
   {"name":"b.md","path":"sub/b.md","isDir":false,"size":20,"modTime":222},
   {"name":"c.txt","path":"sub/c.txt","isDir":false,"size":5,"modTime":1},
   {"name":"secret.md","path":"sub/secret.md","isDir":false,"locked":true}]},
 {"name":"vault","path":"vault","isDir":true,"locked":true}]}`

func TestTree_parsesNotesFlagAndLockedNodes(t *testing.T) {
	var auth, path, rid string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		auth, path, rid = r.Header.Get("Authorization"), r.URL.Path, r.Header.Get("X-Request-Id")
		jsonReply(200, treeBody)(w, r)
	})
	tr, err := c.Tree(WithRequestID(context.Background(), "req-1"), "work")
	if err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer tok-secret" || path != "/api/v1/n/work/tree" || rid != "req-1" {
		t.Errorf("request: auth=%q path=%q rid=%q", auth, path, rid)
	}
	if tr.Encrypted == nil || *tr.Encrypted {
		t.Errorf("encrypted = %v", tr.Encrypted)
	}
	var got []string
	for _, n := range tr.Notes {
		got = append(got, n.Path)
	}
	if strings.Join(got, ",") != "a.md,sub/b.md,sub/c.txt" {
		t.Errorf("notes = %v", got)
	}
	if tr.Notes[1].Size != 20 || tr.Notes[1].MTime != 222 {
		t.Errorf("note = %+v", tr.Notes[1])
	}
	if strings.Join(tr.Locked, ",") != "sub/secret.md,vault" || tr.RootLocked {
		t.Errorf("locked = %v root=%v", tr.Locked, tr.RootLocked)
	}
}

func TestTree_encryptedFlagIsTriState(t *testing.T) {
	cases := map[string]struct {
		body   string
		header string
		want   string // "true", "false" or "unknown"
	}{
		"false":           {`{"isDir":true,"encrypted":false}`, "false", "false"},
		"true":            {`{"isDir":true,"encrypted":true}`, "true", "true"},
		"absent":          {`{"isDir":true}`, "", "unknown"},
		"null":            {`{"isDir":true,"encrypted":null}`, "", "unknown"},
		"string":          {`{"isDir":true,"encrypted":"false"}`, "", "unknown"},
		"number":          {`{"isDir":true,"encrypted":0}`, "", "unknown"},
		"header disagree": {`{"isDir":true,"encrypted":false}`, "true", "unknown"},
		"header junk":     {`{"isDir":true,"encrypted":false}`, "maybe", "unknown"},
		"no header":       {`{"isDir":true,"encrypted":false}`, "", "false"},
	}
	for name, tc := range cases {
		c := serve(t, func(w http.ResponseWriter, r *http.Request) {
			if tc.header != "" {
				w.Header().Set("X-Noteroot-Encrypted", tc.header)
			}
			jsonReply(200, tc.body)(w, r)
		})
		tr, err := c.Tree(context.Background(), "work")
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := "unknown"
		if tr.Encrypted != nil {
			got = map[bool]string{true: "true", false: "false"}[*tr.Encrypted]
		}
		if got != tc.want {
			t.Errorf("%s: flag = %s, want %s", name, got, tc.want)
		}
	}
}

func TestTree_rootLockedAndBadBodies(t *testing.T) {
	c := serve(t, jsonReply(200, `{"isDir":true,"locked":true,"encrypted":false}`))
	tr, err := c.Tree(context.Background(), "work")
	if err != nil || !tr.RootLocked {
		t.Fatalf("root locked = %+v %v", tr, err)
	}
	for _, body := range []string{`<html>`, `[]`, ``} {
		c := serve(t, jsonReply(200, body))
		if _, err := c.Tree(context.Background(), "work"); !errors.Is(err, ErrBadResponse) {
			t.Errorf("body %q: %v", body, err)
		}
	}
	// A tree nested past the limit is refused, not recursed into.
	deep := strings.Repeat(`{"isDir":true,"children":[`, 200) + strings.Repeat(`]}`, 200)
	if _, err := serve(t, jsonReply(200, deep)).Tree(context.Background(), "work"); !errors.Is(err, ErrBadResponse) {
		t.Errorf("deep tree: %v", err)
	}
}

func TestRaw_okNotModifiedAndHeaders(t *testing.T) {
	body := "---\nid: x\n---\n# Hi\n"
	sum := sha256.Sum256([]byte(body))
	etag := hex.EncodeToString(sum[:])
	var gotPath, gotINM string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotINM = r.URL.RequestURI(), r.Header.Get("If-None-Match")
		if gotINM == `"`+etag+`"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"`+etag+`"`)
		_, _ = w.Write([]byte(body))
	})
	r, err := c.Raw(context.Background(), "work", "dir/a b.md", "", 1<<20)
	if err != nil || string(r.Body) != body || r.ETag != etag || r.NotModified {
		t.Fatalf("raw = %+v %v", r, err)
	}
	if gotPath != "/api/v1/n/work/raw?path=dir%2Fa+b.md" || gotINM != "" {
		t.Errorf("request = %q inm=%q", gotPath, gotINM)
	}
	r, err = c.Raw(context.Background(), "work", "a.md", etag, 1<<20)
	if err != nil || !r.NotModified || r.ETag != etag || r.Body != nil {
		t.Errorf("304 = %+v %v", r, err)
	}
	// A weak validator is unwrapped, a missing one is computed from the bytes.
	c = serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `W/"abc"`)
		_, _ = w.Write([]byte("x"))
	})
	if r, _ := c.Raw(context.Background(), "work", "a.md", "", 10); r.ETag != "abc" {
		t.Errorf("weak etag = %q", r.ETag)
	}
	c = serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
	if r, _ := c.Raw(context.Background(), "work", "a.md", "", 1<<20); r.ETag != etag {
		t.Errorf("computed etag = %q", r.ETag)
	}
}

func TestRaw_sizeCap(t *testing.T) {
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(strings.Repeat("x", 100))) })
	if _, err := c.Raw(context.Background(), "work", "a.md", "", 50); !errors.Is(err, ErrTooLarge) {
		t.Errorf("chunked over cap: %v", err)
	}
	if _, err := c.Raw(context.Background(), "work", "a.md", "", 100); err != nil {
		t.Errorf("exactly at cap: %v", err)
	}
	c = serve(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100000")
		_, _ = w.Write([]byte("x"))
	})
	if _, err := c.Raw(context.Background(), "work", "a.md", "", 50); !errors.Is(err, ErrTooLarge) {
		t.Errorf("declared over cap: %v", err)
	}
}

func TestStatusMapping(t *testing.T) {
	cases := []struct {
		code int
		body string
		want error
	}{
		{401, `{"error":"token expired"}`, ErrTokenRejected},
		{401, `{"error":"unauthorized"}`, ErrTokenRejected},
		{403, `{"code":"ai_encrypted_refused","error":"x"}`, ErrEncryptedRefused},
		{403, `{"error":"forbidden"}`, ErrForbidden},
		{404, `{"error":"not found"}`, ErrNotFound},
		{423, `{"error":"notebook is locked","code":"encryption_locked"}`, ErrEncryptionLocked},
		{423, `{"error":"locked","path":"a.md"}`, ErrLocked},
		{423, `not json`, ErrLocked},
		{429, ``, ErrUnavailable},
		{500, `{"error":"x"}`, ErrUnavailable},
		{503, `{"error":"lock_state_unavailable"}`, ErrUnavailable},
		{400, `{"error":"bad"}`, ErrRequest},
		{302, ``, ErrRequest},
		{412, ``, ErrRequest},
	}
	for _, tc := range cases {
		c := serve(t, jsonReply(tc.code, tc.body))
		_, err := c.Raw(context.Background(), "work", "a.md", "", 100)
		if !errors.Is(err, tc.want) {
			t.Errorf("%d %q: %v, want %v", tc.code, tc.body, err, tc.want)
		}
		var e *Error
		if !errors.As(err, &e) || e.Status != tc.code {
			t.Errorf("%d: no *Error with the status: %v", tc.code, err)
		}
		if _, err := c.Tree(context.Background(), "work"); !errors.Is(err, tc.want) {
			t.Errorf("tree %d: %v", tc.code, err)
		}
	}
	if !IsLock(ErrLocked) || !IsLock(&Error{kind: ErrEncryptionLocked}) || IsLock(ErrNotFound) || IsLock(nil) {
		t.Error("IsLock classification")
	}
}

func TestErrors_neverCarryBodiesOrTheToken(t *testing.T) {
	c := serve(t, jsonReply(400, `{"error":"echo tok-secret and NOTE TEXT"}`))
	_, err := c.Raw(context.Background(), "work", "a.md", "", 100)
	if err == nil || strings.Contains(err.Error(), "tok-secret") || strings.Contains(err.Error(), "NOTE TEXT") {
		t.Errorf("err = %v", err)
	}
}

func TestTransportFailuresAreUnavailable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	c, _ := New(srv.URL, "t", time.Second)
	srv.Close()
	if _, err := c.Tree(context.Background(), "work"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("refused: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	live := serve(t, jsonReply(200, `{}`))
	if _, err := live.Raw(ctx, "work", "a.md", "", 1); !errors.Is(err, context.Canceled) || errors.Is(err, ErrUnavailable) {
		t.Errorf("cancelled: %v", err)
	}
	slow := serve(t, func(w http.ResponseWriter, r *http.Request) { time.Sleep(300 * time.Millisecond) })
	slow.hc.Timeout = 50 * time.Millisecond
	if _, err := slow.Tree(context.Background(), "work"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("timeout: %v", err)
	}
}

func TestRedirectIsNotFollowedAndTokenStaysHome(t *testing.T) {
	var leaked string
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("Authorization")
	}))
	defer other.Close()
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) })
	if _, err := c.Raw(context.Background(), "work", "a.md", "", 10); !errors.Is(err, ErrRequest) {
		t.Errorf("redirect: %v", err)
	}
	if leaked != "" {
		t.Errorf("token sent to another origin: %q", leaked)
	}
}

func TestNew_validation(t *testing.T) {
	for _, u := range []string{"", "ftp://x", "http://", "http://u:p@h", "://bad"} {
		if _, err := New(u, "t", time.Second); err == nil {
			t.Errorf("%q accepted", u)
		}
	}
	if _, err := New("http://127.0.0.1:1", "", time.Second); err == nil {
		t.Error("empty token accepted")
	}
	c, err := New("http://127.0.0.1:1/prefix/", "t", 0)
	if err != nil || c.base != "http://127.0.0.1:1/prefix" {
		t.Errorf("base = %v %v", c, err)
	}
}

func TestSlugAndPathAreEscaped(t *testing.T) {
	var got string
	c := serve(t, func(w http.ResponseWriter, r *http.Request) { got = r.URL.EscapedPath(); jsonReply(200, `{}`)(w, r) })
	if _, err := c.Tree(context.Background(), "a/../b"); err == nil {
		t.Error("slug with a slash accepted")
	}
	_, _ = c.Tree(context.Background(), "work")
	if got != "/api/v1/n/work/tree" {
		t.Errorf("path = %q", got)
	}
	if ctx := WithRequestID(context.Background(), "bad id\n"); requestID(ctx) != "" {
		t.Error("unsafe request id kept")
	}
}
