package httpapi

// ssrf.go guards the one outbound request in this server whose target
// is not an admin-configured value: fetchResource (#107) dials a URL
// taken from note content a user imported. Every other outbound
// client here (Karakeep, Slink, S3, webhooks) trusts its target
// because an operator typed it into config; this one cannot.

import (
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// guardedFetchClient builds an http.Client whose Dialer.Control runs
// after DNS resolution but before the connect(2) syscall, so it
// inspects the actual IP the dial is about to use — the standard
// defense against a hostname that resolves to a public address during
// an earlier check and a private one by the time the connection is
// actually made (DNS rebinding). Redirects are never followed: a 30x
// to an internal address would otherwise walk straight around the
// guard, since Go only re-runs DialContext, not an app-level recheck,
// unless the caller follows the redirect itself.
func guardedFetchClient(timeout time.Duration) *http.Client {
	dialer := &net.Dialer{
		Timeout: timeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			return checkDialAddress(address)
		},
	}
	return &http.Client{
		Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Transport: &http.Transport{
			DialContext: dialer.DialContext,
		},
	}
}

// checkDialAddress rejects a "host:port" dial target whose host is not
// a publicly routable IP literal. By the time Control runs, address is
// always an IP literal (the resolver already ran), never a hostname.
func checkDialAddress(address string) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("invalid dial address %q", address)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("invalid dial address %q", host)
	}
	if !isPubliclyRoutable(addr) {
		return fmt.Errorf("refusing to connect to %s: not a public address", host)
	}
	return nil
}

// isPubliclyRoutable rejects every address range a note's attachment
// URL should never be able to reach: loopback (127.0.0.1, ::1),
// RFC1918/ULA private ranges, link-local (including the
// 169.254.169.254 cloud metadata address every provider uses),
// unspecified (0.0.0.0, ::) and multicast.
func isPubliclyRoutable(addr netip.Addr) bool {
	addr = addr.Unmap()
	if !addr.IsValid() {
		return false
	}
	switch {
	case addr.IsLoopback(),
		addr.IsPrivate(),
		addr.IsLinkLocalUnicast(),
		addr.IsLinkLocalMulticast(),
		addr.IsInterfaceLocalMulticast(),
		addr.IsMulticast(),
		addr.IsUnspecified():
		return false
	}
	for _, p := range reservedPrefixes {
		if p.Contains(addr) {
			return false
		}
	}
	return true
}

// reservedPrefixes are special-purpose ranges netip's predicates do not
// cover: never a legitimate public attachment host.
var reservedPrefixes = func() []netip.Prefix {
	var out []netip.Prefix
	for _, c := range []string{
		"0.0.0.0/8",       // "this network"
		"100.64.0.0/10",   // carrier-grade NAT
		"192.0.0.0/24",    // IETF protocol assignments
		"192.0.2.0/24",    // TEST-NET-1
		"198.18.0.0/15",   // benchmarking
		"198.51.100.0/24", // TEST-NET-2
		"203.0.113.0/24",  // TEST-NET-3
		"240.0.0.0/4",     // reserved + broadcast
		"64:ff9b::/96",    // NAT64
		"64:ff9b:1::/48",  // local-use NAT64
		"100::/64",        // discard-only
		"2001:db8::/32",   // documentation
		"2002::/16",       // 6to4 (embeds arbitrary v4)
	} {
		out = append(out, netip.MustParsePrefix(c))
	}
	return out
}()
