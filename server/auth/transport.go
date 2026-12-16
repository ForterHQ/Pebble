package auth

import (
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
)

// TLS-terminating proxies are trusted only by explicit peer CIDR and a fixed
// public authority. Forwarded headers from arbitrary clients are never trusted.
func secureTransport(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	public, err := url.Parse(os.Getenv("PEBBLE_PUBLIC_URL"))
	if err != nil || public.Scheme != "https" || public.Host == "" || !strings.EqualFold(public.Host, r.Host) || r.Header.Get("X-Forwarded-Proto") != "https" {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	for _, cidr := range strings.Split(os.Getenv("PEBBLE_TRUSTED_PROXY_CIDRS"), ",") {
		prefix, err := netip.ParsePrefix(strings.TrimSpace(cidr))
		if err == nil && prefix.Contains(peer) {
			return true
		}
	}
	return false
}
