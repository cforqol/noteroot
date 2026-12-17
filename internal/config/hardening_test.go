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
	setenv(t, "NOTEROOT_AUTH_MODE", "none")
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if w := cfg.Warnings(); len(w) != 0 {
		t.Errorf("none mode warned about proxies: %q", w)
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
	if cfg.HostCheck {
		t.Error("a configured public origin turns the host check off")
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
