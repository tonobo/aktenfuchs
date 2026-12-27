package channels

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/escl"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/mail"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
	"aktenfuchs/internal/watch"
)

const (
	maxName     = 100
	maxPassword = 1000

	// By user, in each process.
	limitWindow      = time.Minute
	triesPerWindow   = 10
	changesPerWindow = 30

	// Tags that were deleted are left out here.
	selectChannel = `select c.id, c.tenant_id, c.kind, c.name, c.enabled, c.ai_policy,
		array(select t.id from tags t where t.id = any (c.default_tag_ids) and t.tenant_id = c.tenant_id order by lower(t.name)),
		c.auto_file, c.config, coalesce(c.address, ''), c.secret is not null, c.last_ok_at, c.last_error, c.last_problem,
		c.kind not in ('imap', 'jmap') or coalesce(c.connected_by = app_user(), false) from channels c`
)

type module struct {
	app     *app.App
	smtp    *feed.SMTPAccess // nil: not known
	tries   *feed.Throttle   // tests and scans by user
	changes *feed.Throttle   // new addresses by user
	looks   *feed.Throttle   // folders and lookups by user
	dns     mail.Resolver
}

type createBody struct {
	TenantID      model.ID          `json:"tenantId"`
	Kind          model.ChannelKind `json:"kind"`
	Name          string            `json:"name"`
	Enabled       *bool             `json:"enabled"`
	AIPolicy      model.AIPolicy    `json:"aiPolicy"`
	DefaultTagIDs []model.ID        `json:"defaultTagIds"`
	AutoFile      model.AutoFile    `json:"autoFile"`
	Config        map[string]any    `json:"config"`
	Login         model.ID          `json:"login"` // of mailbox_logins, instead of server and password
}

type updateBody struct {
	Name          *string         `json:"name"`
	Enabled       *bool           `json:"enabled"`
	AIPolicy      *model.AIPolicy `json:"aiPolicy"`
	AIExisting    bool            `json:"aiExisting"` // with "none": also what has come already
	DefaultTagIDs *[]model.ID     `json:"defaultTagIds"`
	AutoFile      *model.AutoFile `json:"autoFile"`
	Config        map[string]any  `json:"config"`
	Login         model.ID        `json:"login"` // signs in again, to the same mailbox
}

func (m *module) read(row pgx.Row) (c model.Channel, err error) {
	var config []byte
	var address string
	var hasPassword bool
	if err := row.Scan(&c.ID, &c.TenantID, &c.Kind, &c.Name, &c.Enabled, &c.AIPolicy, &c.DefaultTagIDs, &c.AutoFile,
		&config, &address, &hasPassword, &c.LastOKAt, &c.LastError, &c.Problem, &c.Mine); err != nil {
		return c, err
	}
	if err := json.Unmarshal(config, &c.Config); err != nil {
		return c, err
	}
	switch c.Kind {
	case model.ChannelSMTP:
		c.Config["address"], c.Config["username"], c.Config["hasPassword"] = address, address, hasPassword
		if c.Config["allowedSenders"] == nil {
			c.Config["allowedSenders"] = []string{}
		}
		if m.smtp != nil {
			c.Config["smtpHost"], c.Config["smtpPort"], c.Config["smtpSecurity"] = m.smtp.Host, m.smtp.Port, m.smtp.Security
		}
	case model.ChannelIMAP, model.ChannelJMAP:
		host, _ := c.Config["host"].(string)
		c.Config["hasPassword"], c.Config["provider"] = hasPassword, mail.ProviderOf(host)
	}
	return c, nil
}

func (m *module) load(ctx context.Context, tx pgx.Tx, id model.ID) (model.Channel, error) {
	return m.read(tx.QueryRow(ctx, selectChannel+` where c.id = $1`, id))
}

func (m *module) list(w http.ResponseWriter, r *http.Request) error {
	tenant, err := httpx.QueryID(r, "tenant")
	if err != nil {
		return err
	}
	out := model.Page[model.Channel]{Items: []model.Channel{}}
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, selectChannel+` where $1::uuid is null or c.tenant_id = $1::uuid order by c.kind <> 'upload', lower(c.name), c.id`, tenant)
		if err != nil {
			return err
		}
		out.Items, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Channel, error) { return m.read(row) })
		return err
	})
	if err != nil {
		return err
	}
	out.Total = len(out.Items)
	return httpx.JSON(w, http.StatusOK, out)
}

func (m *module) get(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	var c model.Channel
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		c, err = m.load(ctx, tx, id)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, c)
}

func (m *module) create(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[createBody](r)
	if err != nil {
		return err
	}
	if err := limit(r, m.changes); err != nil {
		return err
	}
	actor, _ := tenancy.For(r.Context())
	if !actor.CanRead(in.TenantID) {
		return httpx.Invalid("tenantId", "invalid")
	}
	if !actor.CanAdmin(in.TenantID) {
		return httpx.ErrForbidden
	}
	switch in.Kind {
	case model.ChannelSMTP, model.ChannelIMAP, model.ChannelJMAP, model.ChannelWatch, model.ChannelESCL:
	default: // every tenant has its upload channel, imports make their own
		return httpx.Invalid("kind", "invalid")
	}
	if in.Kind == model.ChannelSMTP && !m.app.Config.ReceivesMail() { // nothing would ever arrive
		return httpx.Invalid("kind", "no_receiver")
	}
	if in.AIPolicy == "" {
		in.AIPolicy = model.AIStandard
	}
	if in.AutoFile == "" {
		in.AutoFile = model.AutoFileOff
	}
	enabled := in.Enabled == nil || *in.Enabled
	id := model.NewID()
	wrong := map[string]string{}
	in.Name = checkName(in.Name, wrong)
	checkRules(in.AIPolicy, in.AutoFile, wrong)
	var next settings
	if in.Login != "" {
		next, err = m.use(r.Context(), id, in.Login, in.Kind, in.Config, wrong)
	} else {
		next, err = m.settings(actor, feed.Channel{ID: id, Kind: in.Kind}, true, in.Config, wrong)
	}
	if err != nil {
		return err
	}
	if len(wrong) > 0 {
		return invalid(wrong)
	}
	var c model.Channel
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var kind model.TenantKind
		if err := tx.QueryRow(ctx, `select kind from tenants where id = $1`, in.TenantID).Scan(&kind); err != nil {
			return err
		}
		if kind == model.TenantVirtual { // owns nothing; the channel of somebody is shared with it
			return httpx.Invalid("tenantId", "invalid")
		}
		if err := checkTags(ctx, tx, in.TenantID, in.DefaultTagIDs); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into channels (id, tenant_id, kind, name, address, enabled, ai_policy, default_tag_ids, auto_file, config, secret, token, connected_by)
			values ($1, $2, $3, $4, nullif($5, ''), $6, $7, $8, $9, $10::jsonb, $11, $12, case when $3 in ('imap', 'jmap') then app_user() end)`,
			id, in.TenantID, string(in.Kind), in.Name, next.Address, enabled, string(in.AIPolicy), ids(in.DefaultTagIDs), string(in.AutoFile),
			stored(next.Config), next.secret, next.token); err != nil {
			return err
		}
		if err := spend(ctx, tx, next.login); err != nil {
			return err
		}
		if c, err = m.load(ctx, tx, id); err != nil {
			return err
		}
		return publish(ctx, tx, c)
	})
	if err != nil {
		return err
	}
	showOnce(&c, next.generated)
	return httpx.JSON(w, http.StatusCreated, c)
}

func (m *module) update(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[updateBody](r)
	if err != nil {
		return err
	}
	if in.Config != nil || in.Login != "" { // the new address is contacted at once
		if err := limit(r, m.changes); err != nil {
			return err
		}
	}
	actor, _ := tenancy.For(r.Context())
	var c model.Channel
	var generated string
	err = m.change(r, func(ctx context.Context, tx pgx.Tx, old feed.Channel) error {
		wrong := map[string]string{}
		if in.Name != nil {
			*in.Name = checkName(*in.Name, wrong)
		}
		policy, auto := model.AIStandard, model.AutoFileOff
		if in.AIPolicy != nil {
			policy = *in.AIPolicy
		}
		if in.AutoFile != nil {
			auto = *in.AutoFile
		}
		checkRules(policy, auto, wrong)
		if old.Kind == model.ChannelUpload && in.Enabled != nil && !*in.Enabled {
			wrong["enabled"] = "invalid" // nothing could be uploaded any more
		}
		if in.DefaultTagIDs != nil {
			if err := checkTags(ctx, tx, old.Tenant, *in.DefaultTagIDs); err != nil {
				return err
			}
		}
		if in.Config != nil || in.Login != "" {
			var next settings
			if in.Login != "" {
				next, err = m.again(ctx, tx, old, in.Login, in.Config, wrong)
			} else {
				next, err = m.settings(actor, old, false, in.Config, wrong)
			}
			if err != nil {
				return err
			}
			generated = next.generated
			if in.Login == "" && len(wrong) == 0 {
				if err := onlyMine(ctx, tx, old, in.Config["password"] != nil || !reflect.DeepEqual(next.Config, old.Config)); err != nil {
					return err
				}
			}
			if len(wrong) == 0 {
				// What was wrong may be right now, the next try will tell.
				if _, err := tx.Exec(ctx, `update channels set config = $2::jsonb, address = nullif($3, ''), secret = $4, token = $5,
						last_error = case when last_problem is null then last_error end, last_problem = null,
						connected_by = case when $6 then app_user() else connected_by end, signin_id = nullif($7, '')::uuid where id = $1`,
					old.ID, stored(next.Config), next.Address, next.secret, next.token, in.Login != "", string(next.signIn)); err != nil {
					return err
				}
				if err := spend(ctx, tx, next.login); err != nil {
					return err
				}
			}
		}
		if len(wrong) > 0 {
			return invalid(wrong)
		}
		var tags []model.ID
		if in.DefaultTagIDs != nil {
			tags = ids(*in.DefaultTagIDs)
		}
		if _, err := tx.Exec(ctx, `update channels set name = coalesce($2, name), ai_policy = coalesce($3, ai_policy),
				auto_file = coalesce($4, auto_file), default_tag_ids = coalesce($5::uuid[], default_tag_ids) where id = $1`,
			old.ID, in.Name, (*string)(in.AIPolicy), (*string)(in.AutoFile), tags); err != nil {
			return err
		}
		if in.Enabled != nil && *in.Enabled != old.Enabled {
			// An old error says nothing about a channel that starts again.
			if _, err := tx.Exec(ctx, `update channels set enabled = $2, last_error = null, last_problem = null where id = $1`, old.ID, *in.Enabled); err != nil {
				return err
			}
		}
		if in.AIPolicy != nil && *in.AIPolicy == model.AINone {
			if err := m.app.Services.Documents().WithoutAI(ctx, tx, old.Tenant, old.ID, in.AIExisting); err != nil && !errors.Is(err, app.ErrUnavailable) {
				return err
			}
		}
		if c, err = m.load(ctx, tx, old.ID); err != nil {
			return err
		}
		return publish(ctx, tx, c)
	})
	if err != nil {
		return err
	}
	showOnce(&c, generated)
	return httpx.JSON(w, http.StatusOK, c)
}

func (m *module) remove(w http.ResponseWriter, r *http.Request) error {
	err := m.change(r, func(ctx context.Context, tx pgx.Tx, old feed.Channel) error {
		if old.Kind == model.ChannelUpload {
			return httpx.ErrConflict.With("Every owner needs the channel for uploads.")
		}
		if err := publish(ctx, tx, model.Channel{ID: old.ID, TenantID: old.Tenant}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `delete from channels where id = $1`, old.ID)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// onlyMine refuses to change what is fetched from a mailbox that somebody else
// has signed in to. An admin of the same archive could read all of it otherwise.
func onlyMine(ctx context.Context, tx pgx.Tx, c feed.Channel, changed bool) error {
	if !changed || c.Kind != model.ChannelIMAP && c.Kind != model.ChannelJMAP {
		return nil
	}
	var mine bool
	if err := tx.QueryRow(ctx, `select coalesce(connected_by = app_user(), false) from channels where id = $1`, c.ID).Scan(&mine); err != nil || mine {
		return err
	}
	return httpx.ErrForbidden.With("Only the person who signed in to this mailbox can change what is fetched from it. Sign in to it first.")
}

// change runs fn on a channel the caller manages.
func (m *module) change(r *http.Request, fn func(ctx context.Context, tx pgx.Tx, old feed.Channel) error) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	actor, _ := tenancy.For(r.Context())
	return m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		// Changes of the same channel wait for each other from here on. What is
		// being stored refers to the channel and must not wait, see WithoutAI.
		if _, err := tx.Exec(ctx, `select 1 from channels where id = $1 for no key update`, id); err != nil {
			return err
		}
		old, err := feed.Get(ctx, m.app, tx, id)
		// A password that cannot be read any more can still be replaced.
		var problem feed.Problem
		if err != nil && !errors.As(err, &problem) {
			return err
		}
		if !actor.CanAdmin(old.Tenant) {
			return httpx.ErrForbidden
		}
		return fn(ctx, tx, old)
	})
}

// settings is a checked config with its password.
type settings struct {
	feed.Config
	secret    []byte   // sealed password
	token     []byte   // sealed tokens, instead of the password
	signIn    model.ID // which has the tokens, for a sign-in at the mail server
	login     model.ID // where they are from
	generated string   // password to show once
}

// again takes over a new login to the mailbox of a channel. Another mailbox would
// need another channel: what was fetched is known by the numbers of this one.
func (m *module) again(ctx context.Context, tx pgx.Tx, old feed.Channel, id model.ID, in map[string]any, wrong map[string]string) (out settings, err error) {
	if old.Config.Auth == signin.MailServer {
		return m.againAtServer(ctx, tx, old, id, wrong)
	}
	if in == nil {
		in = map[string]any{"folder": old.Config.Folder, "keyword": old.Config.Keyword, "moveTo": old.Config.MoveTo, "sinceDays": old.Config.SinceDays}
		if old.Config.Choose {
			in["choose"] = true
		}
		if len(old.Config.Folders) > 0 {
			in["folders"] = old.Config.Folders
		}
	}
	if out, err = m.use(ctx, old.ID, id, old.Kind, in, wrong); err != nil || len(wrong) > 0 {
		return out, err
	}
	if !out.SameAddress(old.Config) || !strings.EqualFold(out.Username, old.Config.Username) {
		wrong["login"] = "other_mailbox"
		return settings{}, nil
	}
	out.Username = old.Config.Username // as it is, for the numbers
	return out, nil
}

// settings checks the config of a request and seals the password. Without one
// in the request the old one stays; a new smtp channel gets one from us.
// created is false for a change of old.
func (m *module) settings(actor tenancy.Actor, old feed.Channel, created bool, in map[string]any, wrong map[string]string) (out settings, err error) {
	next, bad := feed.ParseConfig(old.Kind, in)
	// Before anything else, so that nobody learns which folders are in use.
	if old.Kind == model.ChannelWatch && !actor.InstanceAdmin && (created || len(bad) > 0 || next.Path != old.Config.Path) {
		return out, httpx.ErrForbidden.With("Only an administrator of the instance may choose folders on the server.")
	}
	if next.AllowLocal && !actor.InstanceAdmin {
		if !old.Config.AllowLocal {
			return out, httpx.ErrForbidden.With("Only an administrator of the instance may allow connections into our own network.")
		}
		if !next.SameAddress(old.Config) { // the old address was allowed, not this one
			in = maps.Clone(in)
			delete(in, "allowLocal")
			next, bad = feed.ParseConfig(old.Kind, in)
		}
	}
	maps.Copy(wrong, bad)
	if len(bad) > 0 {
		return out, nil
	}
	if old.Kind == model.ChannelSMTP && next.Address != old.Address {
		next.Address = uniqueAddress(next.Address, old.Address)
	}
	out.Config = next
	if old.Config.Auth != "" {
		if old.Locked {
			wrong["login"] = "required"
			return out, nil
		}
		// The tokens are for this server and mailbox only.
		if !next.SameServer(old.Config) || next.AllowLocal != old.Config.AllowLocal {
			wrong["host"] = "invalid"
		}
		if next.Username != old.Config.Username {
			wrong["username"] = "invalid"
		}
		if in["password"] != nil {
			wrong["password"] = "unknown"
		}
		out.Auth, out.AccountID = old.Config.Auth, old.Config.AccountID
		if out.Auth == signin.MailServer {
			out.signIn = old.SignIn
			return out, nil
		}
		out.token, err = old.Token.Seal(m.app, feed.TokenContext(old.ID))
		return out, err
	}

	password, given := old.Password, false
	if v, ok := in["password"]; ok {
		s, isText := v.(string)
		if v != nil && !isText || len(s) > maxPassword || strings.ContainsAny(s, "\x00\r\n") || !utf8.ValidString(s) {
			wrong["password"] = "invalid"
			return out, nil
		}
		password, given = s, true
	}
	if old.Kind == model.ChannelSMTP {
		if in["generatePassword"] == true || created && !given {
			out.generated = random(generatedPassword)
			password, given = out.generated, true
		} else if given && password != "" && utf8.RuneCountInString(password) < minPassword {
			wrong["password"] = "too_short"
			return out, nil
		}
	}
	if old.Locked && !given {
		wrong["password"] = "required"
		return out, nil
	}
	switch old.Kind {
	case model.ChannelSMTP:
		if password == "" && len(next.AllowedSenders) == 0 {
			wrong["password"] = "required"
		}
	case model.ChannelIMAP, model.ChannelJMAP:
		// A stored password is only for the server and the login it was typed for.
		// One for a whole server would otherwise open the mailbox of anybody.
		if password == "" || !given && (!next.SameServer(old.Config) || !strings.EqualFold(next.Username, old.Config.Username)) {
			wrong["password"] = "required"
		}
	default:
		if given && password != "" {
			wrong["password"] = "unknown"
		}
		return out, nil
	}
	if password == "" {
		return out, nil
	}
	out.secret, err = m.app.Config.Seal(feed.SecretContext(old.ID), []byte(password))
	return out, err
}

// showOnce adds a password we made to the answer of the request that made it.
// Nobody can read it again.
func showOnce(c *model.Channel, password string) {
	if password != "" {
		c.Config["password"] = password
	}
}

// limit keeps people from using our connections as a scanner of ports.
func limit(r *http.Request, t *feed.Throttle) error {
	actor, _ := tenancy.For(r.Context())
	if !t.Allow(string(actor.UserID)) {
		return httpx.ErrRateLimited
	}
	return nil
}

func (m *module) test(w http.ResponseWriter, r *http.Request) error {
	if err := limit(r, m.tries); err != nil {
		return err
	}
	c, err := m.usable(r, tenancy.Actor.CanAdmin)
	var detail string
	var problem feed.Problem
	switch {
	case errors.As(err, &problem):
	case err != nil:
		return err
	default:
		detail, err = check(r.Context(), m.app, c)
	}
	if r.Context().Err() != nil {
		return r.Context().Err()
	}
	h := feed.Health{OK: err == nil, Code: feed.CodeOf(err)}
	if err != nil {
		var known bool
		if detail, known = feed.Explain(err); !known {
			m.app.Log.Error("test channel", "channel", c.ID, "err", err)
		}
		h.Problem = detail
	}
	if c.Kind == model.ChannelSMTP {
		h.OK = false // the first scan is still to come, the page waits for it
	}
	if err := feed.Report(r.Context(), m.app, c.ID, h); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, map[string]any{"ok": h.Problem == "", "detail": detail, "problem": h.Code})
}

func check(ctx context.Context, a *app.App, c feed.Channel) (string, error) {
	switch c.Kind {
	case model.ChannelSMTP, model.ChannelIMAP, model.ChannelJMAP:
		return mail.Check(ctx, a, c)
	case model.ChannelWatch:
		return watch.Check(ctx, a, c)
	case model.ChannelESCL:
		return escl.Check(ctx, a, c)
	}
	return "Ready.", nil
}

func (m *module) scan(w http.ResponseWriter, r *http.Request) error {
	if err := limit(r, m.tries); err != nil {
		return err
	}
	o, err := httpx.Decode[escl.Options](r)
	if err != nil {
		return err
	}
	c, err := m.usable(r, tenancy.Actor.CanEdit)
	if err != nil {
		return err
	}
	if c.Kind != model.ChannelESCL {
		return httpx.ErrConflict.With("This channel is no scanner.")
	}
	if wrong := o.Valid(); len(wrong) > 0 {
		return invalid(wrong)
	}
	if err := escl.Ready(r.Context(), c, o); err != nil {
		text, known := feed.Explain(err)
		if !known {
			m.app.Log.Error("ask scanner", "channel", c.ID, "err", err)
		}
		if err := feed.Report(r.Context(), m.app, c.ID, feed.Health{Problem: text, Code: feed.CodeOf(err)}); err != nil {
			return err
		}
		return httpx.ErrConflict.With("%s", text)
	}
	if err := m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error { return escl.Start(ctx, tx, c, o) }); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// usable loads a switched on channel for somebody with the right.
func (m *module) usable(r *http.Request, may func(tenancy.Actor, model.ID) bool) (c feed.Channel, err error) {
	if c, err = m.allowed(r, may); err == nil && !c.Enabled {
		err = httpx.ErrConflict.With("The channel is switched off.")
	}
	return c, err
}

// allowed is usable for channels that may be switched off.
func (m *module) allowed(r *http.Request, may func(tenancy.Actor, model.ID) bool) (c feed.Channel, err error) {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return c, err
	}
	err = m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		c, err = feed.Get(ctx, m.app, tx, id)
		return err
	})
	var problem feed.Problem
	if err != nil && !errors.As(err, &problem) {
		return c, err
	}
	actor, _ := tenancy.For(r.Context())
	if !may(actor, c.Tenant) {
		return c, httpx.ErrForbidden
	}
	return c, err
}

func publish(ctx context.Context, tx pgx.Tx, c model.Channel) error {
	return events.Publish(ctx, tx, events.Event{Type: events.TypeChannel, Tenant: c.TenantID, Data: map[string]model.ID{"id": c.ID}})
}

func checkName(s string, wrong map[string]string) string {
	s = strings.TrimSpace(feed.Clean(s))
	if s == "" {
		wrong["name"] = "required"
	} else if utf8.RuneCountInString(s) > maxName {
		wrong["name"] = "invalid"
	}
	return s
}

func checkRules(p model.AIPolicy, f model.AutoFile, wrong map[string]string) {
	if p != model.AIStandard && p != model.AINone {
		wrong["aiPolicy"] = "invalid"
	}
	if f != model.AutoFileOff && f != model.AutoFileConfident && f != model.AutoFileAlways {
		wrong["autoFile"] = "invalid"
	}
}

// checkTags accepts tags of the owner only. There is no foreign key on a list.
func checkTags(ctx context.Context, tx pgx.Tx, tenant model.ID, tags []model.ID) error {
	var ok bool
	if err := tx.QueryRow(ctx, `select not exists (select 1 from unnest($2::uuid[]) x
		where not exists (select 1 from tags t where t.id = x and t.tenant_id = $1))`, tenant, ids(tags)).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return httpx.Invalid("defaultTagIds", "invalid")
	}
	return nil
}

// stored is the config without what has its own column.
func stored(c feed.Config) any {
	c.Address = ""
	return db.JSON(c)
}

func ids(list []model.ID) []model.ID {
	if list == nil {
		return []model.ID{}
	}
	return list
}

func invalid(wrong map[string]string) error {
	e := httpx.Invalid()
	e.Fields = wrong
	return e
}
