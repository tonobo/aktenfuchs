package mail

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"testing"
)

type mxOnly map[string][]*net.MX

func (m mxOnly) LookupMX(_ context.Context, name string) ([]*net.MX, error) { return m[name], nil }

func (mxOnly) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, &net.DNSError{IsNotFound: true}
}

func (mxOnly) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, &net.DNSError{IsNotFound: true}
}

func TestUsualHostsFollowTheMail(t *testing.T) {
	t.Parallel()
	r := mxOnly{
		"post.haus.example.": {{Host: "MX01.provider.example."}, {Host: "mx02.provider.example."}},
		"laden.example.":     {{Host: "co.uk."}},
	}
	for domain, want := range map[string][]string{
		"post.haus.example": {"", "post.haus.example", "mail.post.haus.example", "mx01.provider.example", "mail.provider.example", "mx02.provider.example", "mail.provider.example"},
		"laden.example":     {"", "laden.example", "mail.laden.example", "co.uk"}, // never mail.co.uk
		"leer.example":      {"", "leer.example", "mail.leer.example"},
	} {
		if got := usualHosts(t.Context(), r, "", domain); !slices.Equal(got, want) {
			t.Errorf("%s: %q", domain, got)
		}
	}
}
