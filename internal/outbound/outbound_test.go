package outbound_test

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/outbound"
)

func TestPublic(t *testing.T) {
	t.Parallel()
	for ip, want := range map[string]bool{
		"8.8.8.8": true, "2a00:1450::1": true, "::ffff:8.8.8.8": true, "64:ff9b::808:808": true,
		"127.0.0.1": false, "127.8.9.1": false, "0.0.0.0": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "198.18.0.1": false, "224.0.0.1": false, "255.255.255.255": false,
		"::1": false, "::": false, "fe80::1": false, "fe80::1%eth0": false, "fd00::1": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "::ffff:0:10.0.0.1": false, "::ffff:0:8.8.8.8": false, "::7f00:1": false, "64:ff9b::7f00:1": false, "64:ff9b::a00:1": false,
		"2002:7f00:1::": false, "2001::1": false, "2001:db8::1": false,
	} {
		if got := outbound.Public(netip.MustParseAddr(ip)); got != want {
			t.Errorf("%s: %v", ip, got)
		}
	}
}

func TestCheckURL(t *testing.T) {
	t.Parallel()
	for url, want := range map[string]error{
		"https://hooks.example.org/x?y=1": nil, "https://example.org:8443": nil,
		"http://example.org": outbound.ErrHTTPS, "https://localhost/": outbound.ErrBlocked, "https://LOCALHOST.": outbound.ErrBlocked,
		"https://10.0.0.1/": outbound.ErrBlocked, "https://[::1]:80/": outbound.ErrBlocked,
		"https://example.org:443/": nil, "https://example.org:22/": outbound.ErrPort, "https://example.org:5432": outbound.ErrPort,
		"": outbound.ErrURL, "example.org": outbound.ErrURL, "file:///etc/passwd": outbound.ErrURL, "https://": outbound.ErrURL,
		"https://user:pass@example.org": outbound.ErrURL, "https://example.org/" + strings.Repeat("x", 3000): outbound.ErrURL,
	} {
		if got := outbound.CheckURL(&config.Config{}, url); !errors.Is(got, want) || (got == nil) != (want == nil) {
			t.Errorf("%.60s: %v, want %v", url, got, want)
		}
	}
	if err := outbound.CheckURL(&config.Config{AllowPrivateHooks: true}, "http://10.0.0.1:8080/"); err != nil {
		t.Error(err)
	}
}

func TestClient(t *testing.T) {
	t.Parallel()
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		http.Redirect(w, r, "/again", http.StatusFound)
	}))
	defer srv.Close()
	// The name is harmless, only the address it resolves to is not.
	byName := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	for _, url := range []string{srv.URL, byName, strings.Replace(srv.URL, "127.0.0.1", "0.0.0.0", 1), strings.Replace(srv.URL, "127.0.0.1", "[::ffff:127.0.0.1]", 1)} {
		if resp, err := outbound.Client(&config.Config{}, time.Second).Get(url); err == nil {
			_ = resp.Body.Close()
			t.Errorf("%s: reached", url)
		} else if !errors.Is(outbound.Reason(err), outbound.ErrBlocked) {
			t.Errorf("%s: %v", url, err)
		}
	}
	if hits != 0 {
		t.Fatalf("%d requests went out", hits)
	}
	outbound.LoopbackForTests.Store(true)
	resp, err := outbound.Client(&config.Config{AllowPrivateHooks: true}, time.Second).Get(byName)
	if err != nil {
		t.Fatal(err)
	}
	outbound.Drain(resp)
	if resp.StatusCode != http.StatusFound || hits != 1 {
		t.Errorf("status %d after %d requests: the redirect was followed", resp.StatusCode, hits)
	}
}

// ALLOW_PRIVATE_HOOKS opens the home network to everybody who has an account,
// but not the server and its metadata. Not parallel: others open the loopback.
func TestThisMachineStaysClosed(t *testing.T) {
	c := &config.Config{AllowPrivateHooks: true}
	ips := []string{"127.0.0.1", "127.8.9.1", "0.0.0.0", "169.254.169.254", "100.100.100.200", "168.63.129.16", "224.0.0.1", "[::1]", "[::]", "[fe80::1]", "[fd00:ec2::254]",
		"[::ffff:127.0.0.1]", "[64:ff9b::7f00:1]", "[2002:7f00:1::]"}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if p := netip.MustParsePrefix(a.String()); p.Addr().Is4() {
			ips = append(ips, p.Addr().String())
		}
	}
	for _, ip := range ips {
		if err := outbound.CheckURL(c, "http://"+ip+":9090/"); !errors.Is(err, outbound.ErrBlocked) {
			t.Errorf("CheckURL %s: %v", ip, err)
		}
		if err := outbound.ClientControl(c)(t.Context(), "tcp", ip+":9090", nil); !errors.Is(err, outbound.ErrBlocked) {
			t.Errorf("connection to %s: %v", ip, err)
		}
	}
	for _, name := range []string{"localhost", "LOCALHOST.", "db.localhost"} {
		if err := outbound.CheckURL(c, "http://"+name+":5432/"); !errors.Is(err, outbound.ErrBlocked) {
			t.Errorf("CheckURL %s: %v", name, err)
		}
	}
	if err := outbound.ClientControl(c)(t.Context(), "tcp", "198.18.7.7:8080", nil); err != nil {
		t.Errorf("a private address: %v", err)
	}
}

// Clusters whose nodes and services have public addresses name them.
func TestDenied(t *testing.T) {
	t.Parallel()
	deny := []netip.Prefix{netip.MustParsePrefix("8.8.8.0/24"), netip.MustParsePrefix("2a00:1450::/32"), netip.MustParsePrefix("10.1.0.0/16")}
	for _, private := range []bool{false, true} {
		check := outbound.Control(private, deny)
		for ip, want := range map[string]bool{
			"8.8.8.8": false, "::ffff:8.8.8.8": false, "64:ff9b::808:808": false, "64:ff9b:1::808:808": false, "::808:808": false, "2002:808:808::1": false, "::ffff:0:8.8.8.8": false,
			"2a00:1450::1": false, "2a00:1450::1%eth0": false, "10.1.2.3": false,
			"8.8.4.4": true, "64:ff9b::808:404": true, "2a00:1451::1": true, "10.2.0.1": private, "192.168.1.1": private, "127.0.0.1": private,
		} {
			err := check(t.Context(), "tcp", netip.AddrPortFrom(netip.MustParseAddr(ip), 443).String(), nil)
			if (err == nil) != want || err != nil && !errors.Is(err, outbound.ErrBlocked) {
				t.Errorf("private %v, %s: %v", private, ip, err)
			}
		}
		c := &config.Config{AllowPrivateHooks: private, OutboundDeny: deny}
		for _, url := range []string{"https://8.8.8.8/", "https://[64:ff9b::808:808]/", "https://[2002:808:808::1]/"} {
			if err := outbound.CheckURL(c, url); !errors.Is(err, outbound.ErrBlocked) {
				t.Errorf("private %v, %s: %v", private, url, err)
			}
		}
	}
}

// The deny list holds for real connections, with private addresses allowed too.
func TestDeniedClient(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("reached") }))
	defer srv.Close()
	c := &config.Config{AllowPrivateHooks: true, OutboundDeny: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}}
	resp, err := outbound.Client(c, time.Second).Get(strings.Replace(srv.URL, "127.0.0.1", "[::ffff:127.0.0.1]", 1))
	if err == nil {
		_ = resp.Body.Close()
	}
	if !errors.Is(outbound.Reason(err), outbound.ErrBlocked) {
		t.Error(err)
	}
}

// Also for addresses that were stored before.
func TestPorts(t *testing.T) {
	t.Parallel()
	for address, want := range map[string]error{"8.8.8.8:443": nil, "[2a00:1450::1]:8443": nil, "8.8.8.8:22": outbound.ErrPort, "8.8.8.8:80": outbound.ErrPort, "10.0.0.1:22": outbound.ErrBlocked} {
		if err := outbound.ClientControl(&config.Config{})(t.Context(), "tcp", address, nil); !errors.Is(err, want) || (err == nil) != (want == nil) {
			t.Errorf("%s: %v", address, err)
		}
		if err := outbound.ClientControl(&config.Config{AllowPrivateHooks: true})(t.Context(), "tcp", address, nil); err != nil {
			t.Errorf("%s with private addresses: %v", address, err)
		}
	}
}
