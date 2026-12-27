// Package outbound makes requests to addresses that users have entered:
// webhooks, Firefly III, push services, mail servers and scanners. It keeps them
// away from the network the server stands in. The address is checked after the
// name was resolved, for every connection, so a name cannot change its mind in
// between.
package outbound

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/httpx"
)

const (
	maxURL         = 2048
	connectTimeout = 5 * time.Second
	maxHeader      = 64 << 10
)

// Errors of CheckURL and of requests. Check with errors.Is.
var (
	ErrBlocked = errors.New("the address is in a private or reserved network")
	ErrURL     = errors.New("not a usable address")
	ErrHTTPS   = errors.New("the address must start with https://")
	ErrPort    = errors.New("the port is not allowed")
)

// ports are open for web requests. Others lead to services that are no websites.
var ports = []string{"443", "8443"}

// Networks that netip does not call private but that are not the internet.
var reserved = prefixes("0.0.0.0/8", "100.64.0.0/10", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4",
	"::/96", "::ffff:0:0:0/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20", "5f00::/16", "fec0::/10")

// Never open for web requests, not even with ALLOW_PRIVATE_HOOKS: these lead to
// this machine, to its neighbours on the wire without a router, or to the
// metadata of a cloud provider.
var closed = prefixes("0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "224.0.0.0/4", "240.0.0.0/4", "100.100.100.200/32", "168.63.129.16/32",
	"::/127", "::ffff:0:0:0/96", "64:ff9b:1::/48", "fe80::/10", "fec0::/10", "ff00::/8", "fd00:ec2::/32", "fd20:ce::254/128")

// LoopbackForTests lets ALLOW_PRIVATE_HOOKS reach this machine, where the
// stand-ins of tests run. Package dbtest sets it, nothing else may.
var LoopbackForTests atomic.Bool

// Networks whose addresses carry an IPv4 address, and where it starts.
var carriers = []struct {
	net netip.Prefix
	at  int
}{
	{netip.MustParsePrefix("64:ff9b::/96"), 12},   // NAT64
	{netip.MustParsePrefix("64:ff9b:1::/48"), 12}, // NAT64 for local use, in its usual form
	{netip.MustParsePrefix("::/96"), 12},
	{netip.MustParsePrefix("::ffff:0:0:0/96"), 12}, // SIIT, not the mapped form ::ffff:0:0/96
	{netip.MustParsePrefix("2002::/16"), 2},        // 6to4
}

func prefixes(s ...string) (p []netip.Prefix) {
	for _, v := range s {
		p = append(p, netip.MustParsePrefix(v))
	}
	return p
}

// carried returns the IPv4 address that a translator or tunnel would send to.
func carried(ip netip.Addr) (netip.Addr, bool) {
	if !ip.Is6() {
		return ip, false
	}
	b := ip.As16()
	for _, c := range carriers {
		if c.net.Contains(ip) {
			return netip.AddrFrom4([4]byte(b[c.at : c.at+4])), true
		}
	}
	return ip, false
}

// Denied reports whether ip, or the IPv4 address it carries, is in one of the
// networks.
func Denied(ip netip.Addr, deny []netip.Prefix) bool {
	ip = ip.Unmap().WithZone("")
	v4, ok := carried(ip)
	return slices.ContainsFunc(deny, func(p netip.Prefix) bool { return p.Contains(ip) || ok && p.Contains(v4) })
}

// Public reports whether ip belongs to the public internet.
func Public(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if carriers[0].net.Contains(ip) {
		v4, _ := carried(ip)
		return Public(v4)
	}
	if !ip.IsGlobalUnicast() || ip.IsPrivate() { // also no loopback, link-local, multicast, broadcast
		return false
	}
	for _, p := range reserved {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// Control checks the address of every connection of a net.Dialer, as its
// ControlContext. Without private only the public internet is open; the networks
// in deny are closed in any case. A refusal is ErrBlocked.
func Control(private bool, deny []netip.Prefix) func(ctx context.Context, network, address string, c syscall.RawConn) error {
	return func(_ context.Context, _, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || Denied(ap.Addr(), deny) || !private && !Public(ap.Addr()) {
			return ErrBlocked
		}
		return nil
	}
}

// isClosed reports whether ip leads to this machine or to metadata.
func isClosed(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	if ip.IsLoopback() && LoopbackForTests.Load() {
		return false
	}
	return Denied(ip, closed) || isOwn(ip)
}

// isOwn finds the other addresses of this machine; they reach the same services
// as the loopback.
func isOwn(ip netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	return err != nil || slices.ContainsFunc(addrs, func(a net.Addr) bool {
		p, err := netip.ParsePrefix(a.String())
		return err == nil && p.Addr().Unmap().WithZone("") == ip
	})
}

// CheckURL checks an address when it is entered. With ALLOW_PRIVATE_HOOKS plain
// http, private addresses and all ports are fine, but not this machine. A name
// is resolved later.
func CheckURL(c *config.Config, s string) error {
	u, err := url.Parse(s)
	if err != nil || len(s) > maxURL || u.Hostname() == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "https" && u.Scheme != "http") {
		return ErrURL
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	ip, err := netip.ParseAddr(host)
	local := host == "localhost" || strings.HasSuffix(host, ".localhost")
	if err == nil && (Denied(ip, c.OutboundDeny) || isClosed(ip)) || local && !LoopbackForTests.Load() {
		return ErrBlocked
	}
	if c.AllowPrivateHooks {
		return nil
	}
	if u.Scheme != "https" {
		return ErrHTTPS
	}
	if err == nil && !Public(ip) || local {
		return ErrBlocked
	}
	if p := u.Port(); p != "" && !slices.Contains(ports, p) {
		return ErrPort
	}
	return nil
}

// FieldError tells the client what CheckURL found wrong with a field.
func FieldError(field string, err error) error {
	switch {
	case errors.Is(err, ErrHTTPS):
		return httpx.Invalid(field, "https_required").With("The address must start with https://.")
	case errors.Is(err, ErrBlocked):
		return httpx.Invalid(field, "private_address").With("The address is in a private or closed network.")
	case errors.Is(err, ErrPort):
		return httpx.Invalid(field, "port_not_allowed").With("Only the ports 443 and 8443 are allowed.")
	default:
		return httpx.Invalid(field, "invalid")
	}
}

// control is Control for web requests, which also stay away from this machine and
// on the usual ports.
func control(c *config.Config) func(ctx context.Context, network, address string, rc syscall.RawConn) error {
	check := Control(c.AllowPrivateHooks, c.OutboundDeny)
	return func(ctx context.Context, network, address string, rc syscall.RawConn) error {
		if err := check(ctx, network, address, rc); err != nil {
			return err
		}
		if ap, err := netip.ParseAddrPort(address); err != nil || isClosed(ap.Addr()) {
			return ErrBlocked
		}
		if _, port, err := net.SplitHostPort(address); !c.AllowPrivateHooks && (err != nil || !slices.Contains(ports, port)) {
			return ErrPort
		}
		return nil
	}
}

// Client returns a client that follows no redirects, uses no proxy and connects
// only where CheckURL permits it.
func Client(c *config.Config, timeout time.Duration) *http.Client {
	d := &net.Dialer{Timeout: connectTimeout, ControlContext: control(c)}
	return &http.Client{
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{
			Proxy: nil, DialContext: d.DialContext, ForceAttemptHTTP2: true, TLSHandshakeTimeout: connectTimeout,
			MaxResponseHeaderBytes: maxHeader, MaxIdleConns: 10, IdleConnTimeout: 30 * time.Second,
		},
	}
}

// Drain reads a little of the answer, so that the connection can be used again,
// and closes it.
func Drain(r *http.Response) {
	_, _ = io.CopyN(io.Discard, r.Body, 4<<10)
	_ = r.Body.Close()
}

// Refused reports whether a request was stopped here. Trying again is no use.
func Refused(err error) bool { return errors.Is(err, ErrBlocked) || errors.Is(err, ErrPort) }

// Reason describes a failed request without the address, which may contain a
// secret.
func Reason(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	for _, e := range []error{ErrBlocked, ErrPort} {
		if errors.Is(err, e) {
			return e
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errors.New("no answer in time")
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return errors.New("the name of the server cannot be resolved")
	}
	return fmt.Errorf("no connection: %w", err)
}
