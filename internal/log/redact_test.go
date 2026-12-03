package log

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"testing"
)

func TestRedactURLs(t *testing.T) {
	inner := errors.New("dial tcp: connection refused")
	ue := &url.Error{Op: "Post", URL: "https://user:pw@hooks.example.com:8443/services/T0/B0/SECRETKEY?token=abc", Err: inner}

	got := RedactURLs(ue)
	s := got.Error()
	for _, leak := range []string{"SECRETKEY", "token=abc", "user:pw", "/services"} {
		if strings.Contains(s, leak) {
			t.Errorf("leaked %q in %q", leak, s)
		}
	}
	if !strings.Contains(s, "https://hooks.example.com:8443") || !strings.Contains(s, "connection refused") {
		t.Errorf("lost host or cause: %q", s)
	}
	if !errors.Is(got, inner) {
		t.Error("redacted error must still unwrap to the cause")
	}

	wrapped := fmt.Errorf("deliver: %w", ue)
	if s := RedactURLs(wrapped).Error(); strings.Contains(s, "SECRETKEY") || !strings.HasPrefix(s, "deliver: ") {
		t.Errorf("wrapped: %q", s)
	}
}

func TestRedactURLs_passThrough(t *testing.T) {
	if RedactURLs(nil) != nil {
		t.Error("nil must stay nil")
	}
	plain := errors.New("plain")
	if RedactURLs(plain) != plain {
		t.Error("non-URL errors must be returned unchanged")
	}
	bad := &url.Error{Op: "Get", URL: "://not a url\x7f", Err: errors.New("x")}
	if s := RedactURLs(bad).Error(); strings.Contains(s, "not a url") || !strings.Contains(s, "[redacted url]") {
		t.Errorf("unparseable URL not redacted: %q", s)
	}
	noHost := &url.Error{Op: "Get", URL: "/just/a/path?k=v", Err: errors.New("x")}
	if s := RedactURLs(noHost).Error(); strings.Contains(s, "k=v") {
		t.Errorf("host-less URL not redacted: %q", s)
	}
}
