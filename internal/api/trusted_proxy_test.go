package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// #1067: the access log's remote_ip is part of the internal-endpoint audit
// trail. Echo's default extractor trusts every RFC1918/loopback peer, so any
// pod could forge X-Forwarded-For and choose the address recorded for its
// request. With no configured proxy the header must be ignored entirely.
func TestTrustedProxyExtractor_NoProxiesIgnoresForwardedFor(t *testing.T) {
	extractor, err := trustedProxyIPExtractor("")
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/api/cost-management/v1/internal/tags/sync", nil)
	req.RemoteAddr = "10.129.0.7:41234"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	assert.Equal(t, "10.129.0.7", extractor(req),
		"an in-cluster peer must not be able to rewrite its logged address")
}

// A configured proxy hop is trusted; the chain is then resolved from the
// right, ignoring everything the client wrote before it.
func TestTrustedProxyExtractor_ConfiguredProxyHonoursForwardedFor(t *testing.T) {
	extractor, err := trustedProxyIPExtractor("10.128.0.0/14, 192.0.2.10")
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "10.129.0.7:41234" // inside 10.128.0.0/14
	req.Header.Set("X-Forwarded-For", "198.51.100.4, 203.0.113.9")

	assert.Equal(t, "203.0.113.9", extractor(req),
		"the rightmost hop outside the trusted ranges is the client")
}

// A peer outside the configured ranges is untrusted even when it is on a
// private network: only the operator's proxy list conveys trust.
func TestTrustedProxyExtractor_PrivatePeerNotTrustedByDefault(t *testing.T) {
	extractor, err := trustedProxyIPExtractor("192.0.2.10")
	require.NoError(t, err)

	req := httptest.NewRequest(http.MethodPost, "/", nil)
	req.RemoteAddr = "10.129.0.7:41234"
	req.Header.Set("X-Forwarded-For", "203.0.113.9")

	assert.Equal(t, "10.129.0.7", extractor(req),
		"RFC1918 alone must not imply trust once a proxy list is configured")
}

func TestTrustedProxyExtractor_RejectsInvalidEntry(t *testing.T) {
	_, err := trustedProxyIPExtractor("10.0.0.0/8,not-an-ip")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not-an-ip", "the refusal must name the bad entry")
}
