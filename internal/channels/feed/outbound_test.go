package feed

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"strings"
	"testing"

	"aktenfuchs/internal/config"
)

// Asks the guard without connecting to anything.
//
// Not parallel: other tests need the switch for this machine.
func TestOwnNetwork(t *testing.T) {
	old := LoopbackForTests.Swap(false)
	defer LoopbackForTests.Store(old)
	try := func(c Config, address string) error {
		return c.Dialer().dialer.ControlContext(t.Context(), "tcp", net.JoinHostPort(address, "993"), nil)
	}
	deny := []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16"), netip.MustParsePrefix("203.0.114.0/24")}
	allowed := Config{AllowLocal: true, deny: deny}
	for _, ip := range []string{"10.0.0.1", "192.168.1.5", "100.64.0.1", "fd00::1", "203.0.115.1"} {
		if err := try(allowed, ip); err != nil {
			t.Errorf("%s: %v", ip, err)
		}
	}
	for _, ip := range []string{
		"127.0.0.1", "::1", "::ffff:127.0.0.1", "0.0.0.0", "169.254.169.254", "fe80::1", "100.100.100.200", "fd00:ec2::254", "64:ff9b::a9fe:a9fe",
		"10.1.2.3", "::ffff:10.1.2.3", "::ffff:0:10.1.2.3", "::ffff:0:127.0.0.1", "::ffff:0:169.254.169.254", "::ffff:0:10.0.0.1", "64:ff9b::a01:203", "2002:a01:203::1", "203.0.114.7",
	} {
		if try(allowed, ip) == nil {
			t.Errorf("%s is open", ip)
		}
	}
	if try(Config{deny: deny}, "203.0.114.7") == nil {
		t.Error("a denied public address is open")
	}
	for _, ip := range []string{"10.0.0.1", "172.16.0.1", "192.168.1.5", "100.64.0.1", "fd00::1", "::ffff:10.0.0.1", "::ffff:0:10.0.0.1", "64:ff9b::a00:1", "2002:a00:1::1", "198.18.0.1", "127.0.0.1"} {
		if try(Config{}, ip) == nil {
			t.Errorf("%s is open for everybody", ip)
		}
	}
	// The switch for tests opens this machine, but nothing that is denied.
	LoopbackForTests.Store(true)
	if err := try(allowed, "127.0.0.1"); err != nil {
		t.Error(err)
	}
	if try(Config{}, "127.0.0.1") == nil || try(Config{AllowLocal: true, deny: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}, "127.0.0.1") == nil {
		t.Error("loopback is open")
	}
}

// Not parallel, see above.
func TestAllowedByTheOperator(t *testing.T) {
	old := LoopbackForTests.Swap(false)
	defer LoopbackForTests.Store(old)
	allow := func(net string, port uint16) config.Endpoint {
		return config.Endpoint{Net: netip.MustParsePrefix(net), Port: port}
	}
	c := Config{
		allow: []config.Endpoint{allow("192.168.1.5/32", 443), allow("10.0.0.0/8", 0), allow("fd00::/8", 993), allow("127.0.0.0/8", 0), allow("169.254.0.0/16", 0),
			allow("10.1.0.9/32", 993), allow("10.1.0.8/32", 0), allow("169.254.169.254/32", 80)},
		deny: []netip.Prefix{netip.MustParsePrefix("10.1.0.0/16")},
	}
	for address, open := range map[string]bool{
		"192.168.1.5:443": true, "[::ffff:192.168.1.5]:443": true, "10.0.0.1:80": true, "[fd00::1]:993": true, "203.0.115.1:80": true,
		"192.168.1.5:80": false, "192.168.1.6:443": false, "[fd00::1]:80": false, "172.16.0.1:443": false, "100.64.0.1:443": false,
		"[64:ff9b::a00:1]:80": false,                                              // allowed is the address itself, not a way around
		"10.1.0.9:993":        true, "10.1.0.9:443": false, "10.1.0.8:993": false, // denied, but for one port of one address
		"10.1.2.3:80": false, "127.0.0.1:80": false, "169.254.169.254:80": false, "[fd00:ec2::254]:993": false,
	} {
		if err := c.Dialer().dialer.ControlContext(t.Context(), "tcp", address, nil); (err == nil) != open {
			t.Errorf("%s: %v", address, err)
		}
	}
}

// Otherwise one could ask for the names in our network.
func TestUnknownNamesLookRefused(t *testing.T) {
	t.Parallel()
	text := func(local bool, address string) string {
		d := Config{AllowLocal: local}.Dialer()
		d.dialer.Resolver = &net.Resolver{PreferGo: true, Dial: func(context.Context, string, string) (net.Conn, error) { return nil, errors.New("no server for names") }}
		_, err := d.DialContext(t.Context(), "tcp", address)
		s, _ := Explain(err)
		return s
	}
	if a, b := text(false, "nas.example.org:80"), text(false, "127.0.0.1:1"); a != b || a == "" {
		t.Errorf("%q and %q", a, b)
	}
	if s := text(true, "nas.example.org:80"); !strings.Contains(s, "nas.example.org") {
		t.Errorf("with the flag: %q", s)
	}
}
