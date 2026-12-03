package config

import (
	"fmt"
	"net/netip"
	"strings"
)

// ProxyTrust is NOTEROOT_TRUSTED_PROXIES: which connecting peers may
// vouch for a request's client address (X-Forwarded-For, X-Real-IP) and
// identity (X-Auth-User). The zero value trusts every peer, which is how
// noteroot behaved before the setting existed, so an unset variable
// changes nothing; any configured value restricts trust to its list.
type ProxyTrust struct {
	restricted bool
	prefixes   []netip.Prefix
}

// ParseProxyTrust parses a comma-separated list of IPs and CIDRs, or the
// word "none" (trust no peer). The empty string is the unrestricted zero
// value.
func ParseProxyTrust(s string) (ProxyTrust, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return ProxyTrust{}, nil
	}
	if strings.EqualFold(s, "none") {
		return ProxyTrust{restricted: true}, nil
	}
	p := ProxyTrust{restricted: true}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if strings.Contains(part, "/") {
			pre, err := netip.ParsePrefix(part)
			if err != nil {
				return ProxyTrust{}, fmt.Errorf("bad NOTEROOT_TRUSTED_PROXIES entry %q: %w", part, err)
			}
			p.prefixes = append(p.prefixes, pre.Masked())
			continue
		}
		addr, err := netip.ParseAddr(part)
		if err != nil {
			return ProxyTrust{}, fmt.Errorf("bad NOTEROOT_TRUSTED_PROXIES entry %q: %w", part, err)
		}
		addr = addr.Unmap()
		p.prefixes = append(p.prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	if len(p.prefixes) == 0 {
		return ProxyTrust{}, fmt.Errorf("NOTEROOT_TRUSTED_PROXIES %q lists no address (use \"none\" to trust no proxy)", s)
	}
	return p, nil
}

// Restricted reports whether a list (or "none") was configured.
func (p ProxyTrust) Restricted() bool { return p.restricted }

// Trusts reports whether addr is a proxy whose forwarding headers count.
func (p ProxyTrust) Trusts(addr netip.Addr) bool {
	if !p.restricted {
		return true
	}
	addr = addr.Unmap()
	for _, pre := range p.prefixes {
		if pre.Contains(addr) {
			return true
		}
	}
	return false
}

// String renders the setting for the startup log: "any", "none" or the list.
func (p ProxyTrust) String() string {
	switch {
	case !p.restricted:
		return "any"
	case len(p.prefixes) == 0:
		return "none"
	}
	parts := make([]string, len(p.prefixes))
	for i, pre := range p.prefixes {
		parts[i] = pre.String()
	}
	return strings.Join(parts, ",")
}
