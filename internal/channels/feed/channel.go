// Package feed is what the ways in have in common: the channel with its
// settings, polling with a lease, the hand-over to the Ingestor, reports of
// health, and connections that do not reach the inside of the server.
package feed

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const columns = `id, tenant_id, kind, name, coalesce(address, ''), enabled, config, secret, token, state, created_at, coalesce(connected_by::text, ''), coalesce(signin_id::text, '')`

// ErrNoChannel means that the channel is gone or switched off.
var ErrNoChannel = errors.New("the channel does not exist or is switched off")

// Channel is a way in, as the workers see it.
type Channel struct {
	ID        model.ID
	Tenant    model.ID
	Kind      model.ChannelKind
	Name      string
	Address   string // kind smtp, lower case
	Enabled   bool
	Config    Config
	Password  string `json:"-"`
	Token     Token  `json:"-"` // with Config.Auth, instead of a password
	Locked    bool   // there is a password or token, but it cannot be decrypted
	Trial     bool   // a login that is no channel yet; its tokens are new and not renewed
	State     []byte // JSON, belongs to the kind
	CreatedAt time.Time
	Owner     model.ID // of a mailbox: who signed in
	SignIn    model.ID // at the mail server; it has the tokens, not Token, see package signin
}

// SecretContext binds a sealed password to its channel, see config.Seal.
func SecretContext(id model.ID) string { return "channel:" + string(id) }

// TokenContext is SecretContext for the tokens.
func TokenContext(id model.ID) string { return "channel-token:" + string(id) }

// Client is what a mail server has registered this instance as.
type Client struct {
	Issuer string `json:"issuer"`
	ID     string `json:"id"`
	Secret string `json:"secret,omitempty"`
	Basic  bool   `json:"basic,omitempty"` // the secret goes into the header
}

// Token is what a sign-in gave us.
type Token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh"`
	Expires time.Time `json:"expires"` // of Access
	// Ended: the provider no longer accepts Refresh. Only a new sign-in helps, so
	// nobody asks again.
	Ended bool `json:"ended,omitzero"`
	// Of a sign-in at the mail server itself: whom the tokens are for, and the
	// name of who signed in there.
	Client Client `json:"client,omitzero"`
	Login  string `json:"login,omitempty"`
}

// Seal encrypts the tokens for a channel.
func (t Token) Seal(a *app.App, context string) ([]byte, error) {
	b, err := json.Marshal(t)
	if err != nil {
		return nil, err
	}
	return a.Config.Seal(context, b)
}

// OpenToken decrypts what Seal returned.
func OpenToken(a *app.App, context string, sealed []byte) (t Token, err error) {
	b, err := a.Config.Open(context, sealed)
	if err != nil {
		return t, err
	}
	return t, json.Unmarshal(b, &t)
}

// Load reads a channel for a worker that has no tenant yet.
func Load(ctx context.Context, a *app.App, id model.ID) (Channel, error) {
	return load(ctx, a, `select `+columns+` from channels where id = $1 and enabled`, id)
}

// ByAddress finds the switched on smtp channel of a recipient.
func ByAddress(ctx context.Context, a *app.App, address string) (Channel, error) {
	return load(ctx, a, `select `+columns+` from channels where address = $1 and kind = 'smtp' and enabled`, address)
}

func load(ctx context.Context, a *app.App, sql string, arg any) (c Channel, err error) {
	err = a.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		c, err = scan(a, tx.QueryRow(ctx, sql, arg))
		return err
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNoChannel
	}
	return c, err
}

// Get reads a channel with the rights of the actor in ctx.
func Get(ctx context.Context, a *app.App, tx pgx.Tx, id model.ID) (Channel, error) {
	return scan(a, tx.QueryRow(ctx, `select `+columns+` from channels where id = $1`, id))
}

func scan(a *app.App, row pgx.Row) (c Channel, err error) {
	var secret, token []byte
	if err := row.Scan(&c.ID, &c.Tenant, &c.Kind, &c.Name, &c.Address, &c.Enabled, &c.Config, &secret, &token, &c.State, &c.CreatedAt, &c.Owner, &c.SignIn); err != nil {
		return c, err
	}
	c.Config.Address = c.Address
	c.Config.Guard(a.Config)
	if len(token) > 0 {
		if c.Token, err = OpenToken(a, TokenContext(c.ID), token); err != nil {
			c.Locked = true
			return c, Coded{CodeLoginExpired, "The stored sign-in cannot be read, probably because AKTENFUCHS_SECRET_KEY was changed. Sign in again."}
		}
	}
	if len(secret) > 0 {
		plain, err := a.Config.Open(SecretContext(c.ID), secret)
		if err != nil {
			c.Locked = true
			return c, Coded{CodeLoginRefused, "The stored password cannot be read, probably because AKTENFUCHS_SECRET_KEY was changed. Enter it again."}
		}
		c.Password = string(plain)
	}
	return c, nil
}

// Acting returns a context that acts for the tenant of the channel.
func (c Channel) Acting(ctx context.Context) context.Context {
	return tenancy.With(ctx, tenancy.TenantActor(c.Tenant))
}

// SaveToken replaces the tokens. A sign-in that happened meanwhile wins.
func (c Channel) SaveToken(ctx context.Context, a *app.App, next Token) error {
	sealed, err := next.Seal(a, TokenContext(c.ID))
	if err != nil {
		return err
	}
	return a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		var now []byte
		if err := tx.QueryRow(ctx, `select token from channels where id = $1 for update`, c.ID).Scan(&now); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNoChannel
			}
			return err
		}
		if t, err := OpenToken(a, TokenContext(c.ID), now); err != nil || t.Refresh != c.Token.Refresh {
			return nil
		}
		_, err := tx.Exec(ctx, `update channels set token = $2 where id = $1`, c.ID, sealed)
		return err
	})
}

// SaveState stores where a fetch stands. ctx is one of Acting.
func (c Channel) SaveState(ctx context.Context, tx pgx.Tx, state any) error {
	tag, err := tx.Exec(ctx, `update channels set state = $2::jsonb where id = $1 and connected_by is not distinct from $3::uuid`, c.ID, db.JSON(state), c.Owner)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrNoChannel // or it belongs to somebody else now, and the state with it
	}
	return err
}

// Seen reports whether a mail or file was taken in under this key within the
// given time; 0 means ever.
func (c Channel) Seen(ctx context.Context, a *app.App, key string, within time.Duration) (seen bool, err error) {
	err = a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from mail_seen where channel_id = $1 and mail_key = $2
			and ($3::float8 = 0 or seen_at > now() - make_interval(secs => $3::float8)))`, c.ID, key, within.Seconds()).Scan(&seen)
	})
	return seen, err
}

// SeenMessage reports whether a mail with this Message-ID was taken in.
func (c Channel) SeenMessage(ctx context.Context, a *app.App, messageID string) (seen bool, err error) {
	err = a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select exists (select 1 from mail_seen where channel_id = $1 and message_id = $2)`, c.ID, messageID).Scan(&seen)
	})
	return seen, err
}

// MarkSeen remembers that something was taken in. ctx is one of Acting.
func (c Channel) MarkSeen(ctx context.Context, tx pgx.Tx, key, messageID string) error {
	_, err := tx.Exec(ctx, `insert into mail_seen (tenant_id, channel_id, mail_key, message_id) values ($1, $2, $3, nullif($4, ''))
		on conflict (channel_id, mail_key) do update set seen_at = now()`, c.Tenant, c.ID, key, Clean(messageID))
	return err
}

// Health is how an attempt went. A Problem together with OK is something that
// works but needs a look.
type Health struct {
	OK      bool
	Problem string
	Code    Code // empty: Problem says it all
}

// Report stores the health of a channel and tells open browsers when it has
// changed.
func Report(ctx context.Context, a *app.App, channel model.ID, h Health) error {
	return a.DB.System(ctx, db.Ingress, func(ctx context.Context, tx pgx.Tx) error {
		var tenant model.ID
		var changed bool
		err := tx.QueryRow(ctx, `with old as (select id, last_error, last_problem, last_ok_at from channels where id = $1 for update)
			update channels c set last_error = nullif($2, ''), last_problem = nullif($4, ''), last_ok_at = case when $3::boolean then now() else c.last_ok_at end
			from old where c.id = old.id
			returning c.tenant_id, (old.last_error, old.last_problem) is distinct from (c.last_error, c.last_problem) or (old.last_ok_at is null and c.last_ok_at is not null)`,
			channel, Clean(h.Problem), h.OK, string(h.Code)).Scan(&tenant, &changed)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted meanwhile
		}
		if err != nil || !changed {
			return err
		}
		return events.Publish(ctx, tx, events.Event{Type: events.TypeChannel, Tenant: tenant, Data: map[string]model.ID{"id": channel}})
	})
}

// JobOrder finishes the orders of a mailbox, see package channels.
const JobOrder = "channels.order"

// OrderJob is its payload. The state is in the list, so all orders of a mailbox
// share one job.
type OrderJob struct {
	Channel model.ID `json:"channel"`
}

// FinishOrders queues the job.
func (c Channel) FinishOrders(ctx context.Context, tx pgx.Tx, at time.Time) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: JobOrder, Tenant: c.Tenant, Payload: OrderJob{c.ID}, RunAt: at, DedupeKey: string(c.ID)})
}
