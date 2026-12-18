package config

import (
	"reflect"
	"testing"
)

func TestImageSources(t *testing.T) {
	got, err := ImageSources([]string{"img.example.com", "https://cdn.example.org", "*.photos.example", "host:8443", "*"})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"https://img.example.com", "https://cdn.example.org", "https://*.photos.example", "https://host:8443", "https:"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	if got, err := ImageSources(nil); err != nil || len(got) != 0 {
		t.Fatalf("empty = %v, %v", got, err)
	}
}

func TestImageSources_refusesAnythingThatIsNotAHost(t *testing.T) {
	for _, bad := range []string{
		"http://example.com", "ftp://x.org", "example.com/path", "a b.com", "x.com;script-src *",
		"'self'", "data:", "*.", "*example.com", "-bad.com", "bad-.com", "exa mple", "https://", "ex\"ample.com", "x.com:99999999",
	} {
		if got, err := ImageSources([]string{bad}); err == nil {
			t.Errorf("%q accepted as %v", bad, got)
		}
	}
}

func TestLoad_imageHostsFromTheEnvironment(t *testing.T) {
	t.Setenv("NOTEROOT_IMAGE_HOSTS", "img.example.com, *.cdn.example.org/")
	t.Setenv("NOTEROOT_AUTH_MODE", "none")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c.ImageHosts, []string{"img.example.com", "*.cdn.example.org"}) {
		t.Fatalf("ImageHosts = %v", c.ImageHosts)
	}
	t.Setenv("NOTEROOT_IMAGE_HOSTS", "evil.com;script-src *")
	if _, err := Load(); err == nil {
		t.Fatal("an entry that could add a CSP directive must stop the start")
	}
}
