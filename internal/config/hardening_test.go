package config

import (
	"strings"
	"testing"
)

func TestWarnings_forwardWithoutTrustedProxies(t *testing.T) {
	unsetenv(t, "NOTEROOT_TRUSTED_PROXIES")
	setenv(t, "NOTEROOT_AUTH_MODE", "forward")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Warnings()
	if len(w) != 1 || !strings.Contains(w[0], "NOTEROOT_TRUSTED_PROXIES") {
		t.Fatalf("Warnings() = %q, want one NOTEROOT_TRUSTED_PROXIES warning", w)
	}

	setenv(t, "NOTEROOT_TRUSTED_PROXIES", "10.0.0.0/8")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if w := cfg.Warnings(); len(w) != 0 {
		t.Errorf("restricted proxies still warned: %q", w)
	}
}

func TestWarnings_otherModesQuiet(t *testing.T) {
	unsetenv(t, "NOTEROOT_TRUSTED_PROXIES")
	unsetenv(t, "NOTEROOT_PUBLIC_ORIGIN")
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range cfg.Warnings() {
		if strings.Contains(w, "NOTEROOT_TRUSTED_PROXIES") {
			t.Errorf("none mode warned about proxies: %q", w)
		}
	}
}

func TestWarnings_hostGuardNamesTheOneSetting(t *testing.T) {
	unsetenv(t, "NOTEROOT_PUBLIC_ORIGIN")
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Warnings()
	if len(w) != 1 || !strings.Contains(w[0], "421") ||
		strings.Contains(w[0], "NOTEROOT_ALLOWED_HOSTS") || !strings.Contains(w[0], "NOTEROOT_PUBLIC_ORIGIN") {
		t.Fatalf("Warnings() = %q, want one host guard warning", w)
	}

	setenv(t, "NOTEROOT_PUBLIC_ORIGIN", "https://notes.example.com")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if w := cfg.Warnings(); len(w) != 1 || !strings.Contains(w[0], "421") {
		t.Errorf("guard stays on with an origin, want the host guard warning: %q", w)
	}
}

func TestWarnings_loginWithoutTrustedProxies(t *testing.T) {
	unsetenv(t, "NOTEROOT_TRUSTED_PROXIES")
	cfg := Config{AuthMode: AuthLogin}
	w := cfg.Warnings()
	if len(w) != 1 || !strings.Contains(w[0], "share one login throttle") ||
		!strings.Contains(w[0], "NOTEROOT_TRUSTED_PROXIES") {
		t.Fatalf("Warnings() = %q, want one login throttle warning", w)
	}
	tp, err := ParseProxyTrust("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	cfg.TrustedProxies = tp
	if w := cfg.Warnings(); len(w) != 0 {
		t.Errorf("restricted proxies still warned: %q", w)
	}
}

func TestLoad_hostCheck(t *testing.T) {
	unsetenv(t, "NOTEROOT_PUBLIC_ORIGIN")
	unsetenv(t, "NOTEROOT_ALLOWED_HOSTS")
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HostCheck {
		t.Error("none mode without a public origin must enable the host check")
	}

	setenv(t, "NOTEROOT_ALLOWED_HOSTS", " notes.lan, Other.example ,")
	setenv(t, "NOTEROOT_PUBLIC_ORIGIN", "https://notes.example.com")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.HostCheck {
		t.Error("a configured public origin must keep the host check on in none mode")
	}
	if len(cfg.AllowedHosts) != 2 || cfg.AllowedHosts[0] != "notes.lan" {
		t.Errorf("AllowedHosts = %q", cfg.AllowedHosts)
	}

	unsetenv(t, "NOTEROOT_PUBLIC_ORIGIN")
	setenv(t, "NOTEROOT_AUTH_MODE", "forward")
	cfg, err = Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.HostCheck {
		t.Error("forward mode must not enable the host check")
	}
}

func TestParsePublicOrigins(t *testing.T) {
	ok := []struct {
		name, in string
		want     []string
	}{
		{"empty", "", nil},
		{"blank entries only", " , ,", nil},
		{"single", "https://notes.example.com", []string{"https://notes.example.com"}},
		{"trailing slash", "https://notes.example.com/", []string{"https://notes.example.com"}},
		{"list with whitespace", " https://notes.example.com , https://notes.vpn:8443/ ,", []string{"https://notes.example.com", "https://notes.vpn:8443"}},
		{"http and ipv6", "http://[::1]:8080,http://nas.lan", []string{"http://[::1]:8080", "http://nas.lan"}},
	}
	for _, c := range ok {
		got, err := ParsePublicOrigins(c.in)
		if err != nil || strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%s: ParsePublicOrigins(%q) = %q, %v; want %q", c.name, c.in, got, err, c.want)
		}
	}
	bad := []struct{ name, in, entry string }{
		{"no scheme", "notes.example.com", "notes.example.com"},
		{"bad scheme", "https://a.example,ftp://b.example", "ftp://b.example"},
		{"path", "https://a.example/notes", "https://a.example/notes"},
		{"query", "https://a.example?x=1", "https://a.example?x=1"},
		{"userinfo", "https://u:p@a.example", "a.example"},
		{"userinfo unparsable", "https://u:SECRET@host:abc", "host:abc"},
		{"userinfo bad scheme", "user:SECRET@host", "host"},
		{"no host", "https://", "https://"},
		{"junk in list", "https://a.example,%zz", "%zz"},
	}
	for _, c := range bad {
		_, err := ParsePublicOrigins(c.in)
		if err == nil || !strings.Contains(err.Error(), "NOTEROOT_PUBLIC_ORIGIN") || !strings.Contains(err.Error(), c.entry) {
			t.Errorf("%s: err = %v, want a message naming NOTEROOT_PUBLIC_ORIGIN and %q", c.name, err, c.entry)
		}
		if err != nil && (strings.Contains(err.Error(), "p@") || strings.Contains(err.Error(), "SECRET")) {
			t.Errorf("%s: error leaks credentials: %v", c.name, err)
		}
	}
}

func TestLoad_publicOriginList(t *testing.T) {
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	setenv(t, "NOTEROOT_PUBLIC_ORIGIN", "https://notes.example.com/, https://notes.vpn:8443")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.PublicOrigins) != 2 || cfg.PublicOrigins[1] != "https://notes.vpn:8443" {
		t.Errorf("PublicOrigins = %q", cfg.PublicOrigins)
	}
	if cfg.PublicOrigin != "https://notes.example.com" {
		t.Errorf("PublicOrigin (first entry) = %q", cfg.PublicOrigin)
	}
	if !cfg.HostCheck {
		t.Error("a public origin keeps the host guard on in none mode")
	}

	setenv(t, "NOTEROOT_PUBLIC_ORIGIN", "https://ok.example,notes.vpn")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), `"notes.vpn"`) {
		t.Errorf("Load with a bad entry: %v, want boot failure naming it", err)
	}

	unsetenv(t, "NOTEROOT_PUBLIC_ORIGIN")
	cfg, err = Load()
	if err != nil || len(cfg.PublicOrigins) != 0 || cfg.PublicOrigin != "" {
		t.Errorf("unset: %q %q %v", cfg.PublicOrigins, cfg.PublicOrigin, err)
	}
}

func TestWarnings_allowedHostsIsDeprecated(t *testing.T) {
	unsetenv(t, "NOTEROOT_PUBLIC_ORIGIN")
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	setenv(t, "NOTEROOT_ALLOWED_HOSTS", "notes.lan")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	var found string
	for _, w := range cfg.Warnings() {
		if strings.Contains(w, "NOTEROOT_ALLOWED_HOSTS") && strings.Contains(w, "deprecated") {
			found = w
		}
	}
	if found == "" || !strings.Contains(found, "https://notes.lan") || !strings.Contains(found, "NOTEROOT_PUBLIC_ORIGIN") {
		t.Fatalf("Warnings() = %q, want a deprecation warning suggesting https://notes.lan", cfg.Warnings())
	}
	unsetenv(t, "NOTEROOT_ALLOWED_HOSTS")
	cfg, _ = Load()
	for _, w := range cfg.Warnings() {
		if strings.Contains(w, "deprecated") {
			t.Errorf("deprecation warning without the alias set: %q", w)
		}
	}
}
