package mail

import (
	"net"
	"net/netip"
)

// peer names the other side of a connection: the address, for IPv6 the
// network, because one customer has all of it.
func peer(addr net.Addr) string {
	ap, err := netip.ParseAddrPort(addr.String())
	if err != nil {
		return addr.String()
	}
	ip := ap.Addr().Unmap().WithZone("")
	if ip.Is6() {
		p, _ := ip.Prefix(64)
		return p.String()
	}
	return ip.String()
}
