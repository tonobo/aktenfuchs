package feed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/outbound"
)

const (
	dialTimeout      = 15 * time.Second
	handshakeTimeout = 15 * time.Second
	headerTimeout    = 2 * time.Minute
	maxHeaderBytes   = 64 << 10
)

var (
	errNotPublic = Problem("This address is not allowed, or there is no public server with this name. " +
		"If the device or server is in your own network, ask the administrator of the instance.")
	errPin = errors.New("certificate differs from the accepted one")

	// Never open, not even with AllowLocal: these lead to this machine or to the
	// provider's metadata.
	blockedNets = prefixes("0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "192.0.0.0/24", "224.0.0.0/4", "240.0.0.0/4",
		"100.100.100.200/32", "168.63.129.16/32",
		"::/127", "::ffff:0:0:0/96", "64:ff9b:1::/48", "fe80::/10", "fec0::/10", "ff00::/8", "fd00:ec2::/32", "fd20:ce::254/128")
	// IPv6 addresses that end in an IPv4 address.
	ending4 = prefixes("64:ff9b::/96", "::/96")
	sixTo4  = netip.MustParsePrefix("2002::/16")
)

// LoopbackForTests lets AllowLocal and CHANNEL_ALLOW reach this machine, where the stand-ins of
// tests run. Package feedtest sets it, nothing else may.
var LoopbackForTests atomic.Bool

// Dialer connects to what a channel names. The check happens on the address
// that is really used, after the name was looked up.
//
// Without AllowLocal only the public internet can be reached: everybody
// manages the channels of their own documents, and the server often stands in a
// network with things they must not see. With it, devices and servers in our
// own network can be reached too, but never this machine or the metadata of a
// cloud provider. The operator opens single addresses for the channels of
// everybody with CHANNEL_ALLOW, which works like AllowLocal for them.
// OUTBOUND_DENY wins over both, except where CHANNEL_ALLOW names one port of one
// address, such as the mail server that runs on a denied node.
type Dialer struct {
	config Config
	dialer net.Dialer
}

// Dialer returns the way out for this channel.
func (c Config) Dialer() *Dialer {
	d := &Dialer{config: c, dialer: net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}}
	d.dialer.ControlContext = func(ctx context.Context, _, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil {
			return outbound.ErrBlocked
		}
		return c.Permits(ctx, ap)
	}
	return d
}

// Guard tells the connections what the operator has closed and opened.
func (c *Config) Guard(cfg *config.Config) { c.deny, c.allow = cfg.OutboundDeny, cfg.ChannelAllow }

// Permits reports whether the channel may connect to ap, otherwise with
// outbound.ErrBlocked.
func (c Config) Permits(ctx context.Context, ap netip.AddrPort) error {
	local := c.AllowLocal || slices.ContainsFunc(c.allow, func(e config.Endpoint) bool { return e.Contains(ap) })
	deny := c.deny
	if slices.ContainsFunc(c.allow, func(e config.Endpoint) bool { return e.Single() && e.Contains(ap) }) {
		deny = nil
	}
	if err := outbound.Control(local, deny)(ctx, "tcp", ap.String(), nil); err != nil {
		return err
	}
	ip := ap.Addr()
	if local && ip.Unmap().IsLoopback() && LoopbackForTests.Load() {
		return nil
	}
	if blocked(ip) || isOwn(ip) {
		return outbound.ErrBlocked
	}
	return nil
}

// DialContext connects to host:port.
func (d *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := d.dialer.DialContext(ctx, network, address)
	if err == nil {
		return conn, nil
	}
	// A name inside our network that is refused and one that does not exist
	// must look the same, or one could ask for names.
	var dns *net.DNSError
	if !d.config.AllowLocal && (errors.Is(err, outbound.ErrBlocked) || errors.As(err, &dns)) {
		return nil, errNotPublic
	}
	return nil, err
}

func blocked(ip netip.Addr) bool {
	ip = ip.Unmap().WithZone("")
	for _, p := range blockedNets {
		if p.Contains(ip) {
			return true
		}
	}
	if !ip.Is6() {
		return false
	}
	b := ip.As16()
	for _, p := range ending4 {
		if p.Contains(ip) {
			return blocked(netip.AddrFrom4([4]byte(b[12:16])))
		}
	}
	return sixTo4.Contains(ip) && blocked(netip.AddrFrom4([4]byte(b[2:6])))
}

// isOwn finds the other addresses of this machine; they reach the same
// services as the loopback.
func isOwn(ip netip.Addr) bool {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return true
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			if own, ok := netip.AddrFromSlice(n.IP); ok && own.Unmap() == ip.Unmap().WithZone("") {
				return true
			}
		}
	}
	return false
}

// TLS returns the client settings for a server name. With an accepted
// certificate, that one and no other is good.
func (c Config) TLS(serverName string) *tls.Config {
	t := &tls.Config{ServerName: serverName, MinVersion: tls.VersionTLS12}
	if c.CertSHA256 == "" {
		return t
	}
	pin, _ := hex.DecodeString(c.CertSHA256) // checked by ParseConfig
	t.InsecureSkipVerify = true              // VerifyConnection does it
	t.VerifyConnection = func(s tls.ConnectionState) error {
		if len(s.PeerCertificates) == 0 {
			return errPin
		}
		if sum := sha256.Sum256(s.PeerCertificates[0].Raw); !bytes.Equal(sum[:], pin) {
			return &tls.CertificateVerificationError{UnverifiedCertificates: s.PeerCertificates, Err: errPin}
		}
		return nil
	}
	return t
}

// DialTLS connects and speaks TLS from the first byte.
func (c Config) DialTLS(ctx context.Context, address string) (net.Conn, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	raw, err := c.Dialer().DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	conn := tls.Client(raw, c.TLS(host))
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	if err := conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, fmt.Errorf("tls: %w", err)
	}
	return conn, nil
}

// HTTP returns a client that follows no redirects and uses no proxy: both
// would lead past the check of the address. Close its idle connections at the
// end.
func (c Config) HTTP() *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: c.Dialer().DialContext, TLSClientConfig: c.TLS(""), TLSHandshakeTimeout: handshakeTimeout,
			ResponseHeaderTimeout: headerTimeout, MaxResponseHeaderBytes: maxHeaderBytes, IdleConnTimeout: time.Minute,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func prefixes(list ...string) (p []netip.Prefix) {
	for _, s := range list {
		p = append(p, netip.MustParsePrefix(s))
	}
	return p
}
