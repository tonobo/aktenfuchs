package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/outbound"
)

const (
	maxBody      = 64 << 10
	maxDocument  = 16 << 10
	maxAddress   = 1000
	maxRedirects = 10
	maxAppName   = 60

	// How long a description is used before it is fetched again.
	minFresh, usualFresh, maxFresh = 5 * time.Minute, time.Hour, 24 * time.Hour

	// Registrations are open to everybody. One sender gets a few, and the owner
	// of many IPv6 networks some more. If many senders come at once, each still
	// gets fewRegistrations, so that nobody can lock out the others.
	registrationWindow     = 15 * time.Minute
	registrationsPerSender = 20
	registrationsPerSite   = 60
	registrationsInAll     = 500
	fewRegistrations       = 2
	senderBits, siteBits   = 64, 48
	// What nobody has allowed makes room for newer ones, first among those of
	// the site with the most.
	maxUnused = 1000

	clientPrefix = "afc_"
)

var (
	errUnknownApp  = &httpx.Error{Status: http.StatusBadRequest, Code: "unknown_app", Message: "This app is not known here. Remove the connection in the app and add it again."}
	errAppAddress  = &httpx.Error{Status: http.StatusBadRequest, Code: "app_unreachable", Message: "The description of this app could not be read."}
	errBadRedirect = &httpx.Error{Status: http.StatusBadRequest, Code: "bad_redirect", Message: "The app wants to be called at an address that does not belong to it."}

	// appSchemes are addresses of programs on the person's device, besides those
	// that contain a dot as RFC 8252 wants. A list, because some schemes run
	// scripts or open files.
	appSchemes = []string{"cursor", "vscode", "vscode-insiders", "vscodium", "windsurf", "claude", "zed", "goose", "raycast"}
)

// client is an app that asks. A stranger chose all of it.
type client struct {
	id        string
	document  bool
	name      string
	redirects []string
}

// target is where the browser goes back to.
type target struct {
	shown  string // host, or scheme of a program
	device bool   // a program on the device of the person
}

// readTarget accepts https, http on this device, and addresses of programs.
func readTarget(address string) (t target, ok bool) {
	if address == "" || len(address) > maxAddress || strings.ContainsFunc(address, func(r rune) bool { return r <= ' ' || r > '~' }) ||
		strings.ContainsAny(address, "#\\\"<>") {
		return t, false
	}
	u, err := url.Parse(address)
	if err != nil || u.User != nil || u.Opaque != "" || !strings.HasPrefix(strings.ToLower(address), u.Scheme+"://") {
		return t, false
	}
	switch {
	case u.Scheme == "https":
		return target{shown: strings.ToLower(u.Hostname())}, u.Hostname() != ""
	case u.Scheme == "http":
		return target{shown: strings.ToLower(u.Hostname()), device: true}, loopback(u.Hostname())
	case strings.Contains(u.Scheme, ".") || slices.Contains(appSchemes, u.Scheme):
		return target{shown: u.Scheme + "://", device: true}, true
	}
	return t, false
}

func loopback(host string) bool {
	return strings.EqualFold(host, "localhost") || host == "127.0.0.1" || host == "::1"
}

// allows compares character by character. Only the port of an address on this
// device is free, because programs take what is available (RFC 8252, 7.3).
func (c client) allows(address string) bool {
	if _, ok := readTarget(address); !ok {
		return false
	}
	return slices.ContainsFunc(c.redirects, func(own string) bool { return own == address || withoutPort(own) == withoutPort(address) })
}

func withoutPort(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Scheme != "http" || !loopback(u.Hostname()) || u.Port() == "" {
		return address
	}
	return strings.Replace(address, "//"+u.Host, "//"+strings.TrimSuffix(u.Host, ":"+u.Port()), 1)
}

// cleanName makes one short line of a name. Characters that cannot be seen, or
// turn the direction of the text, could hide what the page says around it.
func cleanName(name, instead string) string {
	name = strings.Join(strings.FieldsFunc(name, func(r rune) bool { return unicode.IsSpace(r) || !unicode.IsGraphic(r) }), " ")
	if r := []rune(name); len(r) > maxAppName {
		name = strings.TrimSpace(string(r[:maxAppName])) + "…"
	}
	if name == "" {
		return instead
	}
	return name
}

// metadata is what a client says about itself. Other fields do not matter:
// every client is a public one and gets the same.
type metadata struct {
	ClientID     string   `json:"client_id"`
	Name         string   `json:"client_name"`
	RedirectURIs []string `json:"redirect_uris"`
}

func (m metadata) client(id string) (c client, ok bool) {
	if len(m.RedirectURIs) == 0 || len(m.RedirectURIs) > maxRedirects {
		return c, false
	}
	var first target
	for i, address := range m.RedirectURIs {
		t, ok := readTarget(address)
		if !ok {
			return c, false
		}
		if i == 0 {
			first = t
		}
	}
	return client{id: id, name: cleanName(m.Name, first.shown), redirects: m.RedirectURIs}, true
}

func (s *Server) register(w http.ResponseWriter, r *http.Request) error {
	count := func(result string) { s.metrics().OAuthRegistrations.WithLabelValues(result).Inc() }
	var m metadata
	if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
		count(metrics.Refused)
		if e := httpx.FromError(err); e.Status == http.StatusRequestEntityTooLarge {
			return fail(w, e.Status, "invalid_client_metadata", "The body is too large.")
		}
		return fail(w, http.StatusBadRequest, "invalid_client_metadata", "The body is not valid.")
	}
	id, _ := auth.NewToken()
	c, ok := m.client(clientPrefix + id)
	if !ok {
		count(metrics.Refused)
		return fail(w, http.StatusBadRequest, "invalid_redirect_uri", "Between 1 and 10 addresses are needed, with https://, on this device, or of an app.")
	}
	ip := s.app.Auth.ClientIP(r)
	network := httpx.Network(ip, siteBits)
	sender, site, all := "oauth:"+httpx.Network(ip, senderBits), "oauth site:"+network, "oauth"
	limited := false
	err := s.tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('oauth_clients', 1))`); err != nil {
			return err
		}
		var ofSender, ofSite, inAll, unused int
		if err := tx.QueryRow(ctx, `select count(*) filter (where key = $1), count(*) filter (where key = $2), count(*) filter (where key = $3),
			(select count(*) from oauth_clients where used_at is null)
			from login_attempts where key in ($1, $2, $3) and attempted_at > now() - make_interval(secs => $4)`,
			sender, site, all, registrationWindow.Seconds()).Scan(&ofSender, &ofSite, &inAll, &unused); err != nil {
			return err
		}
		if limited = ofSender >= registrationsPerSender || ofSite >= registrationsPerSite || inAll >= registrationsInAll && ofSite >= fewRegistrations; limited {
			return nil
		}
		if unused >= maxUnused {
			if _, err := tx.Exec(ctx, `delete from oauth_clients where client_id in (select client_id from (
				select client_id, created_at, count(*) over (partition by network) as n from oauth_clients where used_at is null) x
				order by n desc, created_at limit $1)`, unused-maxUnused+1); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `insert into login_attempts (key) values ($1), ($2), ($3)`, sender, site, all); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into oauth_clients (client_id, document, name, redirect_uris, network) values ($1, false, $2, $3, $4)`, c.id, c.name, c.redirects, network)
		return err
	})
	if err != nil {
		return err
	}
	if limited {
		count(metrics.Limited)
		w.Header().Set("Retry-After", strconv.Itoa(int(registrationWindow.Seconds())))
		return fail(w, http.StatusTooManyRequests, "temporarily_unavailable", "Too many registrations. Please wait.")
	}
	count(metrics.OK)
	return httpx.JSON(w, http.StatusCreated, object{
		"client_id":                  c.id,
		"client_id_issued_at":        time.Now().Unix(),
		"client_name":                c.name,
		"redirect_uris":              c.redirects,
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": "none",
		"scope":                      scopeRead,
	})
}

// client finds the app with this id. An id that is an address belongs to an app
// that describes itself there.
func (s *Server) client(ctx context.Context, id string) (c client, err error) {
	document := strings.HasPrefix(id, "https://")
	if !document && !strings.HasPrefix(id, clientPrefix) || len(id) > maxAddress || strings.ContainsFunc(id, func(r rune) bool { return r <= ' ' || r > '~' }) {
		return c, errUnknownApp
	}
	err = s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select client_id, document, name, redirect_uris from oauth_clients
			where client_id = $1 and (not document or fresh_until > now())`, id).Scan(&c.id, &c.document, &c.name, &c.redirects)
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		return c, err
	}
	if !document {
		return c, errUnknownApp
	}
	if !s.fetches.Allow(string(person(ctx).UserID)) {
		return c, httpx.ErrRateLimited
	}
	c, fresh, err := s.read(ctx, id)
	if err != nil {
		s.app.Log.WarnContext(ctx, "description of an app cannot be used", "client", id, "err", err)
		return c, errAppAddress
	}
	return c, s.tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into oauth_clients (client_id, document, name, redirect_uris, fresh_until)
			values ($1, true, $2, $3, now() + make_interval(secs => $4))
			on conflict (client_id) do update set name = excluded.name, redirect_uris = excluded.redirect_uris, fresh_until = excluded.fresh_until`,
			c.id, c.name, c.redirects, fresh.Seconds())
		return err
	})
}

// read fetches a client ID metadata document. Only people who are signed in
// can make us do so, and only from public addresses.
func (s *Server) read(ctx context.Context, id string) (c client, fresh time.Duration, err error) {
	u, err := url.Parse(id)
	if err != nil || u.Scheme != "https" || u.Path == "" || u.Path == "/" || path.Clean(u.Path) != strings.TrimSuffix(u.Path, "/") {
		return c, 0, outbound.ErrURL
	}
	if _, ok := readTarget(id); !ok {
		return c, 0, outbound.ErrURL
	}
	if err := outbound.CheckURL(s.app.Config, id); err != nil {
		return c, 0, err
	}
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, id, nil)
	if err != nil {
		return c, 0, err
	}
	r.Header.Set("Accept", "application/json")
	resp, err := s.fetch.Do(r)
	if err != nil {
		return c, 0, outbound.Reason(err)
	}
	defer outbound.Drain(resp)
	kind, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if resp.StatusCode != http.StatusOK || kind != "application/json" && !strings.HasSuffix(kind, "+json") {
		return c, 0, errors.New("the answer is no description: " + resp.Status + " " + kind)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxDocument+1))
	if err != nil {
		return c, 0, err
	}
	var m metadata
	if len(b) > maxDocument || json.Unmarshal(b, &m) != nil || m.ClientID != id {
		return c, 0, errors.New("the description is too large, not JSON, or of another app")
	}
	c, ok := m.client(id)
	if !ok {
		return c, 0, errors.New("the description has no usable addresses")
	}
	c.document = true
	return c, lifetime(resp.Header.Get("Cache-Control")), nil
}

func lifetime(control string) time.Duration {
	d := usualFresh
	for part := range strings.SplitSeq(strings.ToLower(control), ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(part), "=")
		switch name {
		case "no-store", "no-cache":
			return minFresh
		case "max-age":
			if n, err := strconv.Atoi(strings.Trim(value, `"`)); err == nil {
				d = time.Duration(min(n, int(maxFresh.Seconds()))) * time.Second
			}
		}
	}
	return max(d, minFresh)
}
