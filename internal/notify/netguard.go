package notify

import (
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// cgnat is the carrier-grade NAT range (RFC 6598), often internal in clouds.
var cgnat = netip.MustParsePrefix("100.64.0.0/10")

// thisNetwork is 0.0.0.0/8, which some stacks route to the local host.
var thisNetwork = netip.MustParsePrefix("0.0.0.0/8")

// Other non-public IPv4 ranges: IETF protocol assignments, benchmarking,
// reserved (240/4, includes broadcast).
var reservedV4 = []netip.Prefix{
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
}

// IPv6 ranges that embed an IPv4 address the host may route to.
var (
	nat64    = netip.MustParsePrefix("64:ff9b::/96")
	sixTo4   = netip.MustParsePrefix("2002::/16")
	v4compat = netip.MustParsePrefix("::/96")
)

// embeddedV4 returns the IPv4 address carried inside NAT64, 6to4 and
// IPv4-compatible IPv6 addresses, so it can be checked too.
func embeddedV4(ip netip.Addr) (netip.Addr, bool) {
	b := ip.As16()
	switch {
	case nat64.Contains(ip), v4compat.Contains(ip) && !ip.IsUnspecified() && !ip.IsLoopback():
		return netip.AddrFrom4([4]byte{b[12], b[13], b[14], b[15]}), true
	case sixTo4.Contains(ip):
		return netip.AddrFrom4([4]byte{b[2], b[3], b[4], b[5]}), true
	}
	return netip.Addr{}, false
}

// blockedReason says why ip must not be dialled from the http channel, or "".
func blockedReason(ip netip.Addr) string {
	ip = ip.Unmap()
	if v4, ok := embeddedV4(ip); ok {
		if why := blockedReason(v4); why != "" {
			return why + " (embedded in an IPv6 address)"
		}
	}
	for _, p := range reservedV4 {
		if p.Contains(ip) {
			return "reserved"
		}
	}
	switch {
	case ip.IsLoopback():
		return "loopback"
	case ip.IsUnspecified() || thisNetwork.Contains(ip):
		return "unspecified"
	case ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast():
		return "link-local (includes cloud metadata 169.254.169.254)"
	case ip.IsPrivate():
		return "private"
	case cgnat.Contains(ip):
		return "carrier-grade NAT"
	case ip.IsMulticast() || ip.IsInterfaceLocalMulticast():
		return "multicast"
	}
	return ""
}

// guardControl runs after DNS resolution, right before connect(2), so the
// check applies to the address actually dialled: a DNS answer that changes
// between check and use (rebinding) cannot slip through.
func guardControl(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("refusing to connect: bad address")
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("refusing to connect: %q is not an IP", host)
	}
	if why := blockedReason(ip); why != "" {
		return fmt.Errorf("refusing to connect to %s address %s (set allow_private_network: true to allow)", why, ip.Unmap())
	}
	return nil
}

// guardedClient builds the http channel's own client: TLS verification on,
// no proxy (a proxy would hide the real destination from the guard), no
// redirects (they could leave the pinned host), and the private-address
// guard unless allowPrivate.
func guardedClient(timeout time.Duration, allowPrivate bool) *http.Client {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	if !allowPrivate {
		dialer.Control = guardControl
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		ForceAttemptHTTP2:     true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          4,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{
		Transport: transport,
		Timeout:   timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}
