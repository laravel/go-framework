package httpclient

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"syscall"
	"time"
)

// ErrBlockedAddress is returned when a request refused to connect to a private
// or otherwise non-public address because [Client.DenyPrivateNetworks] is set.
var ErrBlockedAddress = errors.New("httpclient: refusing to connect to a private network address")

// guardedTransport clones pool and makes its dialer refuse non-public addresses.
// The hook runs at connect time, so the address checked is the one actually
// dialled: it covers literal IP URLs, DNS answers (a second lookup can't swap
// the address), and every redirect hop.
func guardedTransport(pool *http.Transport) *http.Transport {
	transport := pool.Clone()
	// A proxy dials the proxy rather than the target, so the hook would never
	// see the target's address. Disable proxies so every dial is checked.
	transport.Proxy = nil
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		timeout, _ := ctx.Value(connectTimeoutKey{}).(time.Duration)
		dialer := net.Dialer{Timeout: timeout, KeepAlive: 30 * time.Second, Control: denyPrivateControl}

		return dialer.DialContext(ctx, network, address)
	}

	return transport
}

// denyPrivateControl refuses a dial whose resolved address isn't public.
func denyPrivateControl(_, address string, _ syscall.RawConn) error {
	addrPort, err := netip.ParseAddrPort(address)
	if err != nil {
		return fmt.Errorf("%w: %q isn't an IP address", ErrBlockedAddress, address)
	}
	if isBlockedAddr(addrPort.Addr()) {
		return fmt.Errorf("%w: %s", ErrBlockedAddress, addrPort.Addr())
	}

	return nil
}

// isBlockedAddr reports whether addr is loopback, private, link-local,
// multicast, unspecified, or in a special-use, transition, or otherwise
// non-global range.
func isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() || addr.Zone() != "" {
		return true
	}
	addr = addr.Unmap()
	if addr.IsLoopback() || addr.IsPrivate() || addr.IsUnspecified() ||
		addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
		addr.IsInterfaceLocalMulticast() || addr.IsMulticast() {
		return true
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}

	return false
}

// Special-use, transition, and non-global ranges that must never be reachable
// from a user-supplied URL: IPv4 "this network", CGNAT, IETF protocol
// assignments, TEST-NET-1/2/3, 6to4 relay, benchmarking, reserved/broadcast;
// IPv6 IPv4-compatible, NAT64, discard, Teredo, documentation, 6to4, ULA,
// link-local, and deprecated site-local.
var blockedPrefixes = mustPrefixes(
	"0.0.0.0/8",
	"100.64.0.0/10",
	"192.0.0.0/24",
	"192.0.2.0/24",
	"192.88.99.0/24",
	"198.18.0.0/15",
	"198.51.100.0/24",
	"203.0.113.0/24",
	"240.0.0.0/4",
	"::/96",
	"64:ff9b::/96",
	"64:ff9b:1::/48",
	"100::/64",
	"2001::/32",
	"2001:db8::/32",
	"2002::/16",
	"fc00::/7",
	"fe80::/10",
	"fec0::/10",
)

func mustPrefixes(raw ...string) []netip.Prefix {
	prefixes := make([]netip.Prefix, 0, len(raw))
	for _, entry := range raw {
		prefixes = append(prefixes, netip.MustParsePrefix(entry))
	}

	return prefixes
}
