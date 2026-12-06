package api

import (
	"fmt"
	"net"
	"strings"

	"github.com/labstack/echo/v4"
)

// trustedProxyIPExtractor builds the client-address extractor for access logs
// and Echo's RealIP.
//
// The default Echo extractor trusts loopback, link-local and RFC1918 peers, so
// on a cluster network ANY pod could forge X-Forwarded-For and choose the
// remote_ip recorded for its request — the tag-sync audit trail included
// (#1067). Here a proxy is trusted only when ROS_TRUSTED_PROXIES names it:
//
//   - empty (default): ExtractIPDirect, i.e. the peer address, headers ignored;
//   - otherwise: X-Forwarded-For is honoured only for hops inside the listed
//     ranges, with Echo's implicit loopback/link-local/private trust cleared.
func trustedProxyIPExtractor(trustedProxies string) (echo.IPExtractor, error) {
	entries := splitProxyEntries(trustedProxies)
	if len(entries) == 0 {
		return echo.ExtractIPDirect(), nil
	}

	options := []echo.TrustOption{
		echo.TrustLoopback(false),
		echo.TrustLinkLocal(false),
		echo.TrustPrivateNet(false),
	}
	for _, entry := range entries {
		if ip := net.ParseIP(entry); ip != nil {
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			options = append(options, echo.TrustIPRange(&net.IPNet{IP: ip, Mask: net.CIDRMask(bits, bits)}))
			continue
		}
		_, network, err := net.ParseCIDR(entry)
		if err != nil {
			return nil, fmt.Errorf("entry %q is neither an IP nor a CIDR", entry)
		}
		options = append(options, echo.TrustIPRange(network))
	}
	return echo.ExtractIPFromXFFHeader(options...), nil
}

func splitProxyEntries(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	out := make([]string, 0, strings.Count(raw, ",")+1)
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
