package push

import (
	"context"
	"crypto/ecdh"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/outbound"
)

const maxUserAgent = 300

// subscription is what PushSubscription.toJSON gives in the browser.
type subscription struct {
	Endpoint       string   `json:"endpoint"`
	ExpirationTime *float64 `json:"expirationTime"`
	Keys           struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
}

// known reports whether an address belongs to a push service. Otherwise people
// could have messages sent to any server.
func (s *Service) known(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil {
		return false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	return slices.ContainsFunc(s.services, func(name string) bool {
		return host == name || strings.HasPrefix(name, ".") && strings.HasSuffix(host, name)
	})
}

// deviceKeys reads the keys of a subscription.
func deviceKeys(p256dh, auth string) (*ecdh.PublicKey, []byte, error) {
	b, err := b64.DecodeString(strings.TrimRight(p256dh, "="))
	if err != nil {
		return nil, nil, httpx.Invalid("keys.p256dh", "invalid")
	}
	key, err := ecdh.P256().NewPublicKey(b)
	if err != nil {
		return nil, nil, httpx.Invalid("keys.p256dh", "invalid")
	}
	secret, err := b64.DecodeString(strings.TrimRight(auth, "="))
	if err != nil || len(secret) != authLen {
		return nil, nil, httpx.Invalid("keys.auth", "invalid")
	}
	return key, secret, nil
}

// subscriptions lists the devices of the caller. On a shared device the web app
// finds out here whose messages the browser gets.
func (s *Service) subscriptions(w http.ResponseWriter, r *http.Request) error {
	type item struct {
		Endpoint string `json:"endpoint"`
	}
	var out struct {
		Items []item `json:"items"`
	}
	err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select endpoint from push_subscriptions where user_id = app_user() order by created_at, id`)
		if err != nil {
			return err
		}
		out.Items, err = pgx.CollectRows(rows, pgx.RowToStructByPos[item])
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *Service) subscribe(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[subscription](r)
	if err != nil {
		return err
	}
	if outbound.CheckURL(s.config, in.Endpoint) != nil || !s.known(in.Endpoint) {
		return httpx.Invalid("endpoint", "invalid")
	}
	if _, _, err := deviceKeys(in.Keys.P256dh, in.Keys.Auth); err != nil {
		return err
	}
	agent := strings.ToValidUTF8(r.UserAgent()[:min(len(r.UserAgent()), maxUserAgent)], "")
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_register_push($1, $2, $3, $4)`, in.Endpoint, in.Keys.P256dh, in.Keys.Auth, agent)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

func (s *Service) unsubscribe(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[subscription](r)
	if err != nil {
		return err
	}
	err = s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from push_subscriptions where endpoint = $1 and user_id = app_user()`, in.Endpoint)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
