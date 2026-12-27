package mail

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
	"aktenfuchs/internal/config"
)

const (
	discoverTimeout = 8 * time.Second
	maxAccounts     = 200
)

// Account is a mailbox that a sign-in at a mail server opens.
type Account struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Main bool   `json:"main"` // of the person who signed in
}

type jmapAccount struct {
	Name         string                     `json:"name"`
	Capabilities map[string]json.RawMessage `json:"accountCapabilities"`
}

func (a jmapAccount) mail() bool { return a.Capabilities[jmapMail] != nil }

// Accounts lists the mailboxes that a sign-in opens, the main one first. user is
// who signed in, in the words of the server.
func Accounts(ctx context.Context, a *app.App, c feed.Channel) (user string, list []Account, err error) {
	err = visit(ctx, a, c, func(*imapBox) error { return errors.New("mail: accounts of an imap mailbox") }, func(_ context.Context, j *jmapClient) error {
		user = feed.Clean(j.session.Username)
		for id, x := range j.session.Accounts {
			if x.mail() && feed.Clean(id) == id {
				list = append(list, Account{ID: id, Name: cmp.Or(strings.TrimSpace(feed.Clean(x.Name)), id), Main: id == j.session.PrimaryAccounts[jmapMail]})
			}
		}
		return nil
	})
	slices.SortFunc(list, func(x, y Account) int {
		if x.Main != y.Main {
			if x.Main {
				return -1
			}
			return 1
		}
		return cmp.Or(cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name)), cmp.Compare(x.ID, y.ID))
	})
	return user, list[:min(len(list), maxAccounts)], err
}

// SignInServer finds a mail server that lets people sign in: the named host, or
// for an address where its domain says that the mailboxes are, and otherwise at
// the usual names. c says how to connect. Empty: there is none.
func SignInServer(ctx context.Context, r Resolver, cfg *config.Config, c feed.Config, address, host string) string {
	ctx, cancel := context.WithTimeout(ctx, discoverTimeout)
	defer cancel()
	hosts := []string{host}
	if strings.TrimSpace(host) == "" {
		f, ok := Find(ctx, r, cfg, address)
		if !ok || f.Provider != Other && f.Provider != "" {
			return ""
		}
		domain := strings.TrimSpace(address[strings.LastIndexByte(address, '@')+1:])
		hosts = usualHosts(ctx, r, f.Host, domain)
	}
	var origins []string
	for _, h := range hosts {
		if o, ok := signin.Origin(h); ok && !slices.Contains(origins, o) {
			origins = append(origins, o)
		}
	}
	good := make([]bool, len(origins))
	var wg sync.WaitGroup
	for i, o := range origins {
		wg.Go(func() {
			at := c
			at.URL = o
			_, err := signin.Discover(ctx, at)
			good[i] = err == nil
		})
	}
	wg.Wait()
	if i := slices.Index(good, true); i >= 0 {
		return origins[i]
	}
	return ""
}

// usualHosts lists where the sign-in for a domain may be, the most likely first.
// known is the mail server found so far, if any.
func usualHosts(ctx context.Context, r Resolver, known, domain string) (hosts []string) {
	ctx, cancel := context.WithTimeout(ctx, findTimeout)
	defer cancel()
	_, srv, _ := r.LookupSRV(ctx, "jmap", "tcp", domain+".")
	for _, x := range srv[:min(len(srv), 2)] {
		if name := strings.TrimSuffix(x.Target, "."); name != "" {
			hosts = append(hosts, net.JoinHostPort(name, strconv.Itoa(int(x.Port))))
		}
	}
	hosts = append(hosts, known, domain, "mail."+domain)
	// The server may belong to another domain, and what takes its mail may be a
	// machine of its own: mx1.example.org next to mail.example.org.
	list, _ := r.LookupMX(ctx, domain+".")
	for _, mx := range list[:min(len(list), 2)] {
		name := strings.ToLower(strings.TrimSuffix(mx.Host, "."))
		hosts = append(hosts, name)
		if own, err := publicsuffix.EffectiveTLDPlusOne(name); err == nil {
			hosts = append(hosts, "mail."+own)
		}
	}
	return hosts
}
