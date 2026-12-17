package httpapi

import "testing"

func TestIsPubliclyRoutable_reservedRanges(t *testing.T) {
	for _, a := range []string{
		"100.64.0.1", "100.127.255.254", // CGNAT
		"0.1.2.3",                      // 0.0.0.0/8
		"192.0.0.8",                    // IETF protocol assignments
		"198.18.0.1", "198.19.255.254", // benchmarking
		"240.0.0.1", "255.255.255.255", // reserved, broadcast
		"64:ff9b::808:808", // NAT64 of 8.8.8.8
		"2001:db8::1",
		"::ffff:100.64.0.1", // mapped CGNAT
	} {
		if isPubliclyRoutable(mustParseAddr(t, a)) {
			t.Errorf("isPubliclyRoutable(%s) = true, want false", a)
		}
	}
	for _, a := range []string{"100.63.255.255", "100.128.0.1", "198.20.0.1", "223.255.255.1", "8.8.4.4"} {
		if !isPubliclyRoutable(mustParseAddr(t, a)) {
			t.Errorf("isPubliclyRoutable(%s) = false, want true", a)
		}
	}
}
