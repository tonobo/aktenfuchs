// Package signin lets people sign in to their mailbox at Google, at Microsoft or
// at a mail server that offers it, instead of typing a password here. It keeps
// the tokens fresh. The addresses of the two are fixed; a token of a mail server
// goes to that server only.
package signin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/outbound"
)

// Who signs people in, the values of feed.Config.Auth.
const (
	Google    = "google"
	Microsoft = "microsoft"
	// MailServer is the mail server itself, see server.go.
	MailServer = "server"
)

const (
	// CallbackPath is registered at both providers. Microsoft allows no query.
	CallbackPath = "/api/v1/mailboxes/callback"

	timeout = 20 * time.Second
	// An access token must live as long as a fetch takes to sign in.
	early = 2 * time.Minute
)

// over are the errors after which only a new sign-in helps.
var over = []string{"invalid_grant", "interaction_required", "consent_required", "login_required"}

// Errors of Exchange that people can do something about.
var (
	ErrScope    = errors.New("the user did not allow access to the mails")
	ErrOperator = errors.New("the provider does not accept this instance")
)

type provider struct {
	client   config.OAuthClient
	name     string // for people
	endpoint oauth2.Endpoint
	scope    string // the one that opens the mailbox
	scopes   []string
	options  []oauth2.AuthCodeOption
	server   feed.Config // host and port
}

func find(cfg *config.Config, auth string) (p provider, ok bool) {
	switch auth {
	case Google:
		p = provider{
			client: cfg.Google, name: "Google", scope: "https://mail.google.com/",
			endpoint: oauth2.Endpoint{AuthURL: "https://accounts.google.com/o/oauth2/v2/auth", TokenURL: "https://oauth2.googleapis.com/token"},
			// Without consent Google hands out a refresh token the first time only.
			options: []oauth2.AuthCodeOption{oauth2.AccessTypeOffline, oauth2.SetAuthURLParam("prompt", "consent")},
			server:  feed.Config{Host: "imap.gmail.com", Port: 993},
		}
		p.scopes = []string{p.scope}
	case Microsoft:
		p = provider{
			client: cfg.Microsoft, name: "Microsoft", scope: "https://outlook.office.com/IMAP.AccessAsUser.All",
			endpoint: oauth2.Endpoint{AuthURL: "https://login.microsoftonline.com/common/oauth2/v2.0/authorize",
				TokenURL: "https://login.microsoftonline.com/common/oauth2/v2.0/token"},
			options: []oauth2.AuthCodeOption{oauth2.SetAuthURLParam("response_mode", "query"), oauth2.SetAuthURLParam("prompt", "select_account")},
			server:  feed.Config{Host: "outlook.office365.com", Port: 993},
		}
		p.scopes = []string{p.scope, "offline_access"}
	default:
		return p, false
	}
	if t := p.client.ForTests; t != nil {
		p.endpoint.AuthURL, p.endpoint.TokenURL = t.AuthURL, t.TokenURL
		p.server = feed.Config{Host: t.Host, Port: t.Port, CertSHA256: t.Pin, AllowLocal: true}
	}
	p.endpoint.AuthStyle = oauth2.AuthStyleInParams
	return p, p.client.Configured()
}

// Available reports whether the operator has registered this instance.
func Available(cfg *config.Config, auth string) bool {
	_, ok := find(cfg, auth)
	return ok
}

// Server is the only mail server that gets the tokens.
func Server(cfg *config.Config, auth string) feed.Config {
	p, _ := find(cfg, auth)
	p.server.Auth = auth
	return p.server
}

func (p provider) config(cfg *config.Config) *oauth2.Config {
	return &oauth2.Config{ClientID: p.client.ID, ClientSecret: p.client.Secret, Endpoint: p.endpoint, RedirectURL: cfg.BaseURL + CallbackPath, Scopes: p.scopes}
}

// URL is where the browser goes to sign in. address chooses the account there.
func URL(cfg *config.Config, auth, state, verifier, address string) (string, error) {
	p, ok := find(cfg, auth)
	if !ok {
		return "", ErrOperator
	}
	return p.config(cfg).AuthCodeURL(state, append(p.options, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("login_hint", address))...), nil
}

// Exchange turns the code from the redirect into tokens.
func Exchange(ctx context.Context, cfg *config.Config, auth, code, verifier string) (feed.Token, error) {
	p, ok := find(cfg, auth)
	if !ok {
		return feed.Token{}, ErrOperator
	}
	ctx, done := p.context(ctx, cfg)
	defer done()
	t, err := p.config(cfg).Exchange(ctx, code, oauth2.VerifierOption(verifier))
	if err != nil {
		if operatorsFault(err) {
			return feed.Token{}, fmt.Errorf("%w: %w", ErrOperator, reason(err))
		}
		return feed.Token{}, reason(err)
	}
	// People can leave out single rights at Google.
	if granted, _ := t.Extra("scope").(string); granted != "" && !slices.ContainsFunc(strings.Fields(granted), func(s string) bool { return strings.EqualFold(s, p.scope) }) {
		return feed.Token{}, ErrScope
	}
	if t.RefreshToken == "" {
		return feed.Token{}, errors.New("the provider sent no refresh token")
	}
	return feed.Token{Access: t.AccessToken, Refresh: t.RefreshToken, Expires: t.Expiry}, nil
}

// Access returns a token for the mail server. It gets a new one if the old one
// is about to end, or in any case with renew; fresh says that it did. Errors
// about the sign-in are feed.Problems.
func Access(ctx context.Context, a *app.App, c feed.Channel, renew bool) (token string, fresh bool, err error) {
	if c.Config.Auth == MailServer {
		return serverAccess(ctx, a, c, renew)
	}
	p, ok := find(a.Config, c.Config.Auth)
	if !ok {
		return "", false, feed.Coded{Code: feed.CodeOperator, Text: "Signing in at " + feed.Problem(p.name) + " is not set up on this server any more."}
	}
	if c.Config.Host != p.server.Host || c.Config.Port != p.server.Port {
		return "", false, feed.Problem("This sign-in is not for this mail server.")
	}
	ended := feed.Coded{Code: feed.CodeLoginExpired, Text: "The sign-in at " + feed.Problem(p.name) + " has ended. Sign in again."}
	if c.Token.Ended || c.Token.Access == "" && c.Token.Refresh == "" { // see app_check_mailboxes for the second
		return "", false, ended
	}
	if c.Trial || !renew && time.Until(c.Token.Expires) > early {
		return c.Token.Access, false, nil
	}
	hctx, done := p.context(ctx, a.Config)
	defer done()
	t, err := p.config(a.Config).TokenSource(hctx, &oauth2.Token{RefreshToken: c.Token.Refresh}).Token()
	refreshed := func(result string) { a.Metrics.TokenRefreshes.WithLabelValues(c.Config.Auth, result).Inc() }
	var refused *oauth2.RetrieveError
	switch {
	case err == nil:
		refreshed(metrics.OK)
	case operatorsFault(err):
		refreshed("operator")
		a.Log.Error("refresh sign-in: the provider refuses this instance", "provider", p.name, "err", reason(err))
		return "", false, feed.Coded{Code: feed.CodeOperator, Text: feed.Problem(p.name) + " no longer accepts this server. Its administrator has to renew the registration there."}
	case errors.As(err, &refused) && slices.Contains(over, refused.ErrorCode):
		refreshed("ended")
		a.Log.Warn("a sign-in has ended", "channel", c.ID, "provider", p.name, "err", reason(err))
		last := c.Token
		last.Access, last.Ended = "", true
		if err := c.SaveToken(ctx, a, last); err != nil {
			return "", false, err
		}
		return "", false, ended
	default:
		if ctx.Err() != nil {
			return "", false, ctx.Err()
		}
		refreshed(metrics.Error)
		a.Log.Warn("refresh sign-in", "channel", c.ID, "provider", p.name, "err", reason(err))
		return "", false, feed.Problem(p.name + " does not answer right now. We try again.")
	}
	next := feed.Token{Access: t.AccessToken, Refresh: t.RefreshToken, Expires: t.Expiry}
	return next.Access, true, c.SaveToken(ctx, a, next)
}

func (p provider) context(ctx context.Context, cfg *config.Config) (context.Context, func()) {
	client := outbound.Client(cfg, timeout)
	if p.client.ForTests != nil {
		client = &http.Client{Timeout: timeout, Transport: &http.Transport{}}
	}
	return context.WithValue(ctx, oauth2.HTTPClient, client), client.CloseIdleConnections
}

// operatorsFault: the registration or its secret has ended or is wrong.
func operatorsFault(err error) bool {
	var e *oauth2.RetrieveError
	return errors.As(err, &e) && slices.Contains([]string{"invalid_client", "unauthorized_client", "redirect_uri_mismatch", "invalid_scope"}, e.ErrorCode)
}

// reason leaves out the body of the answer, which may hold tokens.
func reason(err error) error {
	var e *oauth2.RetrieveError
	if errors.As(err, &e) {
		status := 0
		if e.Response != nil {
			status = e.Response.StatusCode
		}
		// Microsoft puts a number in front, what follows may name the user.
		about, _, _ := strings.Cut(e.ErrorDescription, ":")
		return fmt.Errorf("status %d, %q: %s", status, feed.Clean(e.ErrorCode), feed.Clean(about))
	}
	return outbound.Reason(err)
}
