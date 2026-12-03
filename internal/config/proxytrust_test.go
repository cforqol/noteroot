package config

import (
	"net/netip"
	"testing"
)

func TestParseProxyTrust(t *testing.T) {
	for _, tc := range []struct {
		name, in   string
		restricted bool
		trusted    []string
		untrusted  []string
	}{
		{"unset trusts every peer", "", false, []string{"203.0.113.9", "::1"}, nil},
		{"none trusts no peer", "none", true, nil, []string{"127.0.0.1", "10.0.0.1"}},
		{"none is case-insensitive", " None ", true, nil, []string{"127.0.0.1"}},
		{"bare ipv4", "10.0.0.5", true, []string{"10.0.0.5"}, []string{"10.0.0.6"}},
		{"bare ipv6", "fd00::5", true, []string{"fd00::5"}, []string{"fd00::6"}},
		{"cidr list with spaces", "10.0.0.0/8, 192.168.1.0/24 ,fd00::/8", true,
			[]string{"10.1.2.3", "192.168.1.77", "fd00::1"}, []string{"192.168.2.1", "172.16.0.1", "fe80::1"}},
		{"ipv4-mapped peer matches ipv4 prefix", "10.0.0.0/8", true, []string{"::ffff:10.1.1.1"}, []string{"::ffff:11.1.1.1"}},
		{"trailing comma tolerated", "10.0.0.0/8,", true, []string{"10.0.0.1"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := ParseProxyTrust(tc.in)
			if err != nil {
				t.Fatalf("ParseProxyTrust(%q): %v", tc.in, err)
			}
			if p.Restricted() != tc.restricted {
				t.Errorf("Restricted = %v, want %v", p.Restricted(), tc.restricted)
			}
			for _, a := range tc.trusted {
				if !p.Trusts(netip.MustParseAddr(a)) {
					t.Errorf("%s should be trusted", a)
				}
			}
			for _, a := range tc.untrusted {
				if p.Trusts(netip.MustParseAddr(a)) {
					t.Errorf("%s should not be trusted", a)
				}
			}
		})
	}
}

func TestParseProxyTrust_malformed(t *testing.T) {
	for _, in := range []string{"10.0.0.0/33", "not-an-ip", "10.0.0.0/8,bogus", "10.0.0.1/", "fd00::/129", "none,10.0.0.1", ","} {
		if _, err := ParseProxyTrust(in); err == nil {
			t.Errorf("ParseProxyTrust(%q) accepted a malformed value", in)
		}
	}
}

func TestProxyTrust_zeroValueTrustsEveryone(t *testing.T) {
	var p ProxyTrust
	if p.Restricted() || !p.Trusts(netip.MustParseAddr("203.0.113.1")) {
		t.Error("zero ProxyTrust must keep the legacy trust-everyone behaviour")
	}
}

func TestLoad_trustedProxies(t *testing.T) {
	t.Setenv("NOTEROOT_DATA_DIR", "/tmp/x")
	t.Setenv("NOTEROOT_TRUSTED_PROXIES", "10.0.0.0/8")
	c, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if !c.TrustedProxies.Restricted() || !c.TrustedProxies.Trusts(netip.MustParseAddr("10.9.9.9")) {
		t.Errorf("TrustedProxies not loaded: %+v", c.TrustedProxies)
	}
	t.Setenv("NOTEROOT_TRUSTED_PROXIES", "garbage")
	if _, err := Load(); err == nil {
		t.Error("Load accepted a malformed NOTEROOT_TRUSTED_PROXIES")
	}
	t.Setenv("NOTEROOT_TRUSTED_PROXIES", "")
	if c, err = Load(); err != nil || c.TrustedProxies.Restricted() {
		t.Errorf("unset must trust everyone: %v %+v", err, c.TrustedProxies)
	}
}

func TestProxyTrust_string(t *testing.T) {
	for in, want := range map[string]string{"": "any", "none": "none", "10.0.0.5, fd00::/8": "10.0.0.5/32,fd00::/8"} {
		p, err := ParseProxyTrust(in)
		if err != nil || p.String() != want {
			t.Errorf("%q -> %q (%v), want %q", in, p.String(), err, want)
		}
	}
}
