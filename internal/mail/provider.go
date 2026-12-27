package mail

import (
	"context"
	"net"
	"net/mail"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
	"aktenfuchs/internal/config"
)

// Providers that the pages have a guide for.
const (
	Gmail     = "gmail"
	Outlook   = "outlook"
	ICloud    = "icloud"
	GMX       = "gmx"
	WebDE     = "webde"
	TOnline   = "tonline"
	Yahoo     = "yahoo"
	MailboxDE = "mailboxorg"
	Posteo    = "posteo"
	Fastmail  = "fastmail"
	Other     = "other"
)

const (
	findTimeout = 4 * time.Second
	appPassword = 16 // letters of an app password from Google
)

// provider is a mail service. Hosts and domains are from the help pages of the
// providers, read on 2026-12-26; docs/mailboxes.md names them.
type provider struct {
	name    string
	host    string
	auth    string   // sign-in, package signin
	domains []string // of its addresses; ".*" at the end stands for the countries in tlds
	mx      []string // where the mail for other domains goes
}

var (
	providers = []provider{
		{name: Gmail, host: "imap.gmail.com", auth: signin.Google, domains: []string{"gmail.com", "googlemail.com"},
			mx: []string{"google.com", "googlemail.com"}},
		{name: Outlook, host: "outlook.office365.com", auth: signin.Microsoft, domains: []string{"outlook.*", "hotmail.*", "live.*", "msn.com"},
			mx: []string{"protection.outlook.com", "mx.microsoft"}},
		{name: ICloud, host: "imap.mail.me.com", domains: []string{"icloud.com", "me.com", "mac.com"}, mx: []string{"mail.icloud.com"}},
		{name: GMX, host: "imap.gmx.net", domains: []string{"gmx.de", "gmx.net", "gmx.at", "gmx.ch", "gmx.eu", "gmx.org", "gmx.info", "gmx.biz", "gmx.li"}},
		{name: GMX, host: "imap.gmx.com", domains: []string{"gmx.com", "gmx.us", "gmx.co.uk"}},
		{name: WebDE, host: "imap.web.de", domains: []string{"web.de"}},
		{name: TOnline, host: "secureimap.t-online.de", domains: []string{"t-online.de", "magenta.de"}},
		{name: Yahoo, host: "imap.mail.yahoo.com", domains: []string{"yahoo.*", "ymail.com", "rocketmail.com", "myyahoo.com"}},
		{name: MailboxDE, host: "imap.mailbox.org", domains: []string{"mailbox.org"}, mx: []string{"mailbox.org"}},
		{name: Posteo, host: "posteo.de", domains: []string{"posteo.de", "posteo.net", "posteo.org", "posteo.at", "posteo.ch", "posteo.eu"}},
		{name: Fastmail, host: "imap.fastmail.com", domains: []string{"fastmail.com", "fastmail.fm", "fastmail.de"}, mx: []string{"messagingengine.com"}},
	}
	tlds = []string{"com", "de", "at", "ch", "fr", "it", "es", "nl", "be", "dk", "pl", "co.uk", "ie", "com.tr"}
)

// Resolver looks up names, by default with the resolver of the server. Nobody
// else is asked about the domain of a user.
type Resolver interface {
	LookupMX(ctx context.Context, name string) ([]*net.MX, error)
	LookupSRV(ctx context.Context, service, proto, name string) (string, []*net.SRV, error)
	LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error)
}

// Found is where the mailbox of an address is.
type Found struct {
	Provider string `json:"provider"` // Other: Host is known, but no guide; empty: nothing is known
	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitzero"`
	// Own: the address has a domain of its own, so the rules of a company may
	// apply.
	Own bool `json:"own"`
}

func (p provider) owns(domain string) bool {
	return slices.ContainsFunc(p.domains, func(d string) bool {
		name, wild := strings.CutSuffix(d, "*")
		if !wild {
			return d == domain
		}
		tld, ok := strings.CutPrefix(domain, name)
		return ok && slices.Contains(tlds, tld)
	})
}

// ProviderOf names the provider of a mail server.
func ProviderOf(host string) string {
	for _, p := range providers {
		if p.host == host {
			return p.name
		}
	}
	return Other
}

// AuthOf names who signs people in to the mailboxes of a provider, if a password
// is not the only way.
func AuthOf(name string) string {
	for _, p := range providers {
		if p.name == name {
			return p.auth
		}
	}
	return ""
}

// ServerOf returns the mail server of a provider for an address.
func ServerOf(name, address string) (host string, ok bool) {
	_, domain, _ := strings.Cut(strings.ToLower(address), "@")
	for _, p := range providers {
		if p.name == name && (host == "" || p.owns(domain)) {
			host = p.host
		}
	}
	return host, host != ""
}

// Find recognizes the provider of a mail address: from the table above, or for
// other domains by where their mail goes, or by what they publish for mail
// programs (RFC 6186). ok is false if this is no address. Whether a lookup
// failed or found nothing is not told.
func Find(ctx context.Context, r Resolver, cfg *config.Config, address string) (f Found, ok bool) {
	address = strings.TrimSpace(address)
	i := strings.LastIndexByte(address, '@')
	domain, err := idna.Lookup.ToASCII(strings.ToLower(strings.TrimSuffix(address[i+1:], ".")))
	if _, perr := mail.ParseAddress(address[:i+1] + domain); i < 1 || err != nil || perr != nil || !strings.Contains(domain, ".") {
		return f, false
	}
	if _, err := netip.ParseAddr(domain); err == nil {
		return f, false
	}
	for _, p := range providers {
		if p.owns(domain) {
			return Found{Provider: p.name, Host: p.host, Port: 993}, true
		}
	}
	ctx, cancel := context.WithTimeout(ctx, findTimeout)
	defer cancel()
	list, _ := r.LookupMX(ctx, domain+".")
	for _, mx := range list {
		host := "." + strings.ToLower(strings.TrimSuffix(mx.Host, "."))
		for _, p := range providers {
			if slices.ContainsFunc(p.mx, func(s string) bool { return strings.HasSuffix(host, "."+s) }) {
				return Found{Provider: p.name, Host: p.host, Port: 993, Own: true}, true
			}
		}
	}
	for _, s := range []struct {
		service string
		port    uint16 // 0: any
	}{{"imaps", 0}, {"imap", imapStartTLSPort}} {
		_, srv, _ := r.LookupSRV(ctx, s.service, "tcp", domain+".")
		for _, x := range srv {
			host := strings.ToLower(strings.TrimSuffix(x.Target, "."))
			if host == "" || s.port != 0 && x.Port != s.port || !reachable(ctx, r, cfg, host, x.Port) {
				continue // "." means that there is none
			}
			return Found{Provider: ProviderOf(host), Host: host, Port: int(x.Port), Own: true}, true
		}
	}
	return Found{Own: true}, true
}

// reachable reports whether a channel could connect there. Names inside our
// network are not told to anybody.
func reachable(ctx context.Context, r Resolver, cfg *config.Config, host string, port uint16) bool {
	var c feed.Config
	c.Guard(cfg)
	ips, err := r.LookupNetIP(ctx, "ip", host+".")
	if err != nil || len(ips) == 0 {
		return false
	}
	return !slices.ContainsFunc(ips, func(ip netip.Addr) bool { return c.Permits(ctx, netip.AddrPortFrom(ip.Unmap(), port)) != nil })
}

// CleanPassword removes the gaps in which Google shows an app password.
func CleanPassword(provider, password string) string {
	if provider != Gmail {
		return password
	}
	short := strings.ReplaceAll(strings.ReplaceAll(password, " ", ""), "\u00a0", "")
	if len(short) == appPassword && strings.Trim(short, "abcdefghijklmnopqrstuvwxyz") == "" {
		return short
	}
	return password
}
