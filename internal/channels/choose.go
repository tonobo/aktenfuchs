package channels

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	maxKeys     = 500 // mails decided at once
	maxBatches  = 10
	perSender   = 3   // subjects shown of a sender
	maxSearched = 200 // characters
	perStep     = 50  // documents that are moved to the trash or back in one transaction
	maxAnswer   = 10 * time.Second

	// A mail that was ordered again and waits to be fetched, but has documents: some
	// of what it brought was deleted for good. Who does not want it any more wants
	// these undone.
	half = `(batch is not null and taken_at is null and problem is null and not restoring and documents <> '{}')`
)

// chooseSummary is the head of the page on which a person chooses mails.
type chooseSummary struct {
	Mine     bool       `json:"mine"` // otherwise the list belongs to who signed in, and all else is 0
	Total    int        `json:"total"`
	Take     int        `json:"take"` // fits and is not ordered yet
	Unsure   int        `json:"unsure"`
	Leave    int        `json:"leave"`
	Waiting  int        `json:"waiting"` // ordered, still to be fetched
	Taken    int        `json:"taken"`
	Failed   int        `json:"failed"`
	Senders  int        `json:"senders"`  // of what fits
	ListedTo *time.Time `json:"listedTo"` // the oldest mail in the list
	Listed   bool       `json:"listed"`   // nothing old is missing any more
	Since    *time.Time `json:"since"`    // from then on new mails that fit come by themselves
	Open     int        `json:"open"`     // of Unsure those that the AI has not judged
	Judging  bool       `json:"judging"`  // the AI may judge them
	Sifting  bool       `json:"sifting"`  // and look among Leave for senders that write something worth keeping
	Unsifted int        `json:"unsifted"` // senders in Leave that it has not looked at
	NoAI     bool       `json:"noAi"`     // it never may, because of the archive or this way in
	Waits    *string    `json:"waits"`    // why it does not at the moment: ai_cap, ai_not_allowed, unreachable and so on
	// Unsearched counts the mails in the text of which the server has not looked,
	// so a bill among them may be missing. It is asked again with every poll.
	Unsearched int           `json:"unsearched"`
	Batches    []chosenBatch `json:"batches"`
}

type chosenBatch struct {
	ID    model.ID  `json:"id"`
	Mails int       `json:"mails"`
	Last  time.Time `json:"last"`
}

type listedMail struct {
	Key        string     `json:"key"`
	Sender     string     `json:"sender"`
	SenderName string     `json:"senderName"`
	Subject    string     `json:"subject"`
	SentAt     time.Time  `json:"sentAt"`
	Files      []string   `json:"files"`
	Choice     string     `json:"choice"` // take, leave, unsure
	Reason     string     `json:"reason"` // you, sender, sign, model, open, held
	Verdict    *string    `json:"verdict"`
	Ordered    bool       `json:"ordered"`
	TakenAt    *time.Time `json:"takenAt"`
	Problem    *string    `json:"problem"`
}

// listedSender is a company as the AI has read it, or else one address.
type listedSender struct {
	Sender     string    `json:"sender"` // key of the company, or the address
	SenderName string    `json:"senderName"`
	Address    string    `json:"address"` // the latest
	Addresses  int       `json:"addresses"`
	Rule       *string   `json:"rule"` // always, never
	Take       int       `json:"take"`
	Unsure     int       `json:"unsure"`
	Leave      int       `json:"leave"`
	Taken      int       `json:"taken"`
	Latest     time.Time `json:"latest"`
	Subjects   []string  `json:"subjects"`
}

func (m *module) registerChoose() {
	m.app.Jobs.Handle(feed.JobOrder, jobs.HandlerOpts{Concurrency: 1}, m.runOrder)
	m.app.Handle("GET /channels/{id}/mails", m.chooseMails)
	m.app.Handle("GET /channels/{id}/mails/summary", m.chooseSummary)
	m.app.Handle("GET /channels/{id}/mails/senders", m.chooseSenders)
	m.app.Handle("GET /channels/{id}/mails/look", m.chooseLook)
	m.app.Handle("GET /channels/{id}/mails/look/{n}", m.chooseLookFile)
	m.app.Handle("POST /channels/{id}/mails/decide", m.chooseDecide)
	m.app.Handle("POST /channels/{id}/mails/rule", m.chooseRule)
	m.app.Handle("POST /channels/{id}/mails/judge", m.chooseJudge)
	m.app.Handle("POST /channels/{id}/mails/take", m.chooseTake)
	m.app.Handle("POST /channels/{id}/mails/undo", m.chooseUndo)
}

// choosing runs fn for the person whose list this is. For all others there is
// no list; the database sees to that as well.
func (m *module) choosing(r *http.Request, fn func(ctx context.Context, tx pgx.Tx, c feed.Channel) error) error {
	c, err := m.allowed(r, tenancy.Actor.CanAdmin)
	if err != nil && c.ID == "" {
		return err
	}
	if !c.Config.Choose {
		return httpx.ErrConflict.With("This channel has no list of mails.")
	}
	return m.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var mine bool
		if err := tx.QueryRow(ctx, `select app_mailbox_mine($1, $2)`, c.ID, c.Tenant).Scan(&mine); err != nil {
			return err
		}
		if !mine {
			return httpx.ErrNotFound
		}
		return fn(ctx, tx, c)
	})
}

// changing is choosing for one at a time. All that writes to the list locks the
// channel first, the worker as well.
func (m *module) changing(r *http.Request, fn func(ctx context.Context, tx pgx.Tx, c feed.Channel) error) error {
	return m.choosing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		mine, err := lockList(ctx, tx, c)
		if err != nil {
			return err
		}
		if !mine {
			return httpx.ErrNotFound
		}
		return fn(ctx, tx, c)
	})
}

// lockList says whose the list is once nobody else can change that.
func lockList(ctx context.Context, tx pgx.Tx, c feed.Channel) (mine bool, err error) {
	if _, err := tx.Exec(ctx, `select 1 from channels where id = $1 for no key update`, c.ID); err != nil {
		return false, err
	}
	err = tx.QueryRow(ctx, `select app_mailbox_mine($1, $2)`, c.ID, c.Tenant).Scan(&mine)
	return mine, err
}

func (m *module) chooseSummary(w http.ResponseWriter, r *http.Request) error {
	s := chooseSummary{Mine: true, Batches: []chosenBatch{}}
	err := m.choosing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		const open = `taken_at is null and problem is null and batch is null`
		err := tx.QueryRow(ctx, `select count(*), count(*) filter (where choice = 'take' and `+open+`), count(*) filter (where choice = 'unsure' and `+open+`),
				count(*) filter (where choice = 'leave' and `+open+`), count(*) filter (where taken_at is null and problem is null and batch is not null and not undoing),
				count(*) filter (where taken_at is not null), count(*) filter (where problem is not null),
				count(distinct who) filter (where choice = 'take' and `+open+`), min(sent_at), count(*) filter (where reason in ('open', 'held') and `+open+`),
				count(*) filter (where unsearched and choice = 'leave' and reason = 'sign' and `+open+`)
			from mailbox_list where channel_id = $1`, c.ID).
			Scan(&s.Total, &s.Take, &s.Unsure, &s.Leave, &s.Waiting, &s.Taken, &s.Failed, &s.Senders, &s.ListedTo, &s.Open, &s.Unsearched)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select c.choosing_since, coalesce((c.state ->> 'down')::bigint, 2) <= 1, c.judging_since is not null, c.sifting_since is not null, c.ai_policy <> 'standard' or t.ai_policy_default <> 'standard',
				case when c.judging_since is not null then c.state ->> 'waits' end
			from channels c join tenants t on t.id = c.tenant_id where c.id = $1`, c.ID).Scan(&s.Since, &s.Listed, &s.Judging, &s.Sifting, &s.NoAI, &s.Waits); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select count(distinct sender) from mailbox_list l where channel_id = $1 and choice = 'leave' and reason = 'sign' and problem is null and bulk is distinct from true and sender <> '' and sender <> all ($2)
			and not exists (select 1 from mailbox_senders k where k.channel_id = $1 and k.sender = l.sender)`, c.ID, feed.OwnAddresses(c.Config.Username)).Scan(&s.Unsifted); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select batch, count(*), max(coalesce(taken_at, sent_at)) from mailbox_mails where channel_id = $1 and batch is not null and taken_at is not null and not undoing
			group by batch order by max(taken_at) desc limit $2`, c.ID, maxBatches)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[chosenBatch])
		s.Batches = append(s.Batches, list...)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, s)
}

// filter are the conditions that lists of mails and senders share.
type filter struct{ choice, sender, search string }

func readFilter(r *http.Request) (f filter, err error) {
	q := r.URL.Query()
	f = filter{q.Get("choice"), strings.ToLower(q.Get("sender")), strings.TrimSpace(q.Get("q"))}
	switch f.choice {
	case "", "take", "unsure", "leave", "waiting", "taken", "failed":
	default:
		return f, httpx.ErrBadRequest.With("choice is not known.")
	}
	if len(f.search) > maxSearched || feed.Clean(f.search) != f.search {
		return f, httpx.ErrBadRequest.With("q is too long.")
	}
	return f, nil
}

// Every word must be somewhere in sender, subject or the names of the files.
const chooseWhere = ` channel_id = $1 and ($2 = '' or case $2 when 'taken' then taken_at is not null when 'failed' then problem is not null
		when 'waiting' then batch is not null and taken_at is null and problem is null and not undoing
		else choice = $2 and taken_at is null and problem is null and batch is null end)
	and ($3 = '' or who = $3)
	and not exists (select 1 from unnest(string_to_array(lower($4), ' ')) w where w <> '' and position(w in lower(coalesce(company, '') || ' ' || sender || ' ' || sender_name || ' ' || subject || ' ' || files::text)) = 0)`

func (m *module) chooseMails(w http.ResponseWriter, r *http.Request) error {
	f, err := readFilter(r)
	if err != nil {
		return err
	}
	limit, err := httpx.Limit(r)
	if err != nil {
		return err
	}
	var after struct {
		At  time.Time `json:"at"`
		Key string    `json:"key"`
	}
	next, err := httpx.DecodeCursor(r, &after)
	if err != nil {
		return err
	}
	page := model.Page[listedMail]{Items: []listedMail{}}
	err = m.choosing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		if err := tx.QueryRow(ctx, `select count(*) from mailbox_list where`+chooseWhere, c.ID, f.choice, f.sender, f.search).Scan(&page.Total); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select mail_key, sender, sender_name, subject, sent_at, files, choice, reason, verdict, batch is not null, taken_at, problem
			from mailbox_list where`+chooseWhere+` and (not $5 or (sent_at, mail_key) < ($6, $7)) order by sent_at desc, mail_key desc limit $8`,
			c.ID, f.choice, f.sender, f.search, next, after.At, after.Key, limit+1)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[listedMail])
		page.Items = append(page.Items, list...)
		return err
	})
	if err != nil {
		return err
	}
	if len(page.Items) > limit {
		page.Items = page.Items[:limit]
		after.At, after.Key = page.Items[limit-1].SentAt, page.Items[limit-1].Key
		page.NextCursor = httpx.EncodeCursor(after)
	}
	return httpx.JSON(w, http.StatusOK, page)
}

func (m *module) chooseSenders(w http.ResponseWriter, r *http.Request) error {
	f, err := readFilter(r)
	if err != nil {
		return err
	}
	page := model.Page[listedSender]{Items: []listedSender{}}
	err = m.choosing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		// The counts are of all mails of the company, the filter says which companies.
		rows, err := tx.Query(ctx, `with fit as (select who, count(*) as n, (array_agg(subject order by sent_at desc))[1:$6] as subjects
				from mailbox_list where`+chooseWhere+` group by who order by n desc, who limit $5)
			select l.who, case when max(l.company_key) <> '' then max(l.company) when count(distinct l.sender_name) = 1 then max(l.sender_name) else '' end, (array_agg(l.sender order by l.sent_at desc))[1], count(distinct l.sender),
				case when count(distinct coalesce(l.rule, '')) = 1 then max(l.rule) end,
				count(*) filter (where l.choice = 'take' and l.taken_at is null), count(*) filter (where l.choice = 'unsure' and l.taken_at is null),
				count(*) filter (where l.choice = 'leave' and l.taken_at is null), count(*) filter (where l.taken_at is not null), max(l.sent_at), min(fit.subjects)
			from fit join mailbox_list l on l.who = fit.who and l.channel_id = $1 group by l.who order by max(fit.n) desc, l.who`,
			c.ID, f.choice, f.sender, f.search, maxKeys, perSender)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[listedSender])
		page.Items = append(page.Items, list...)
		page.Total = len(page.Items)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, page)
}

// chooseDecide notes what the person says about single mails. null takes it back.
func (m *module) chooseDecide(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Keys     []string `json:"keys"`
		Decision *string  `json:"decision"`
	}](r)
	if err != nil {
		return err
	}
	if len(in.Keys) == 0 || len(in.Keys) > maxKeys {
		return httpx.Invalid("keys", "invalid")
	}
	if in.Decision != nil && *in.Decision != "take" && *in.Decision != "leave" {
		return httpx.Invalid("decision", "invalid")
	}
	err = m.changing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		// One that failed is tried again if the person asks for it.
		if in.Decision != nil && *in.Decision == "take" {
			if _, err := tx.Exec(ctx, `delete from mail_seen s using mailbox_mails m where s.channel_id = $1 and m.channel_id = $1 and m.mail_key = s.mail_key
				and m.problem is not null and m.mail_key = any ($2)`, c.ID, in.Keys); err != nil {
				return err
			}
		}
		// One that an undo is still working on goes back to the list anyway.
		_, err := tx.Exec(ctx, `update mailbox_mails set decision = $3, problem = case when $3 = 'take' then null else problem end,
			undoing = undoing or $3 is distinct from 'take' and `+half+`,
			batch = case when undoing or `+half+` or $3 = 'take' and problem is null then batch end, restoring = restoring and coalesce($3 = 'take', false)
			where channel_id = $1 and mail_key = any ($2) and (taken_at is null or undoing)`, c.ID, in.Keys, in.Decision)
		if err != nil {
			return err
		}
		return m.changed(ctx, tx, c)
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// changed queues the job if a decision has left something to undo.
func (m *module) changed(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
	var left bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from mailbox_mails where channel_id = $1 and (undoing or restoring))`, c.ID).Scan(&left); err != nil {
		return err
	}
	if left {
		if err := c.FinishOrders(ctx, tx, time.Now()); err != nil {
			return err
		}
	}
	return m.chosen(ctx, tx, c, false)
}

// chooseRule sets, changes or removes the rule for a company or one address. With dryRun it only
// says what that would do.
func (m *module) chooseRule(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Sender string  `json:"sender"`
		Action *string `json:"action"`
		DryRun bool    `json:"dryRun"`
	}](r)
	if err != nil {
		return err
	}
	in.Sender = strings.ToLower(strings.TrimSpace(in.Sender))
	if in.Sender == "" || len(in.Sender) > 1000 || feed.Clean(in.Sender) != in.Sender {
		return httpx.Invalid("sender", "invalid")
	}
	if in.Action != nil && *in.Action != "always" && *in.Action != "never" {
		return httpx.Invalid("action", "invalid")
	}
	var out struct {
		More  int `json:"more"`  // mails that come in addition
		Fewer int `json:"fewer"` // mails that no longer come
	}
	err = m.changing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		before, after, err := 0, 0, error(nil)
		if before, err = fitting(ctx, tx, c); err != nil {
			return err
		}
		if in.DryRun {
			try, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = try.Rollback(ctx) }()
			tx = try
		}
		if err := setRule(ctx, tx, c, in.Sender, in.Action); err != nil {
			return err
		}
		if after, err = fitting(ctx, tx, c); err != nil {
			return err
		}
		out.More, out.Fewer = max(0, after-before), max(0, before-after)
		if in.DryRun {
			return nil
		}
		// What is ordered and not wanted any more is not fetched.
		if _, err := tx.Exec(ctx, `update mailbox_mails set undoing = undoing or `+half+`, batch = case when `+half+` then batch end, restoring = false
			where channel_id = $1 and batch is not null and taken_at is null and not undoing
				and mail_key in (select mail_key from mailbox_list where channel_id = $1 and choice <> 'take')`, c.ID); err != nil {
			return err
		}
		return m.changed(ctx, tx, c)
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// fitting is how many mails would come that have not come yet.
func fitting(ctx context.Context, tx pgx.Tx, c feed.Channel) (n int, err error) {
	err = tx.QueryRow(ctx, `select count(*) from mailbox_list where channel_id = $1 and choice = 'take' and taken_at is null and problem is null and not away`, c.ID).Scan(&n)
	return n, err
}

// setRule replaces the rule for who, an address or the key of a company. See
// 0039 for what it covers; those of others stay as they are.
func setRule(ctx context.Context, tx pgx.Tx, c feed.Channel, who string, action *string) error {
	if strings.Contains(who, "@") {
		if action == nil {
			_, err := tx.Exec(ctx, `delete from mailbox_rules where channel_id = $1 and sender = $2 and (company = '' or action = 'content')`, c.ID, who)
			return err
		}
		// Companies with an entry of their own on the page stay as they are, unless
		// the address has no other mails: then the page did not know them yet.
		if _, err := tx.Exec(ctx, `insert into mailbox_rules (tenant_id, channel_id, sender, company, action)
			select distinct $1::uuid, $2::uuid, sender, company_key, 'content' from mailbox_mails m where channel_id = $2 and sender = $3 and company_key <> ''
				and exists (select 1 from mailbox_list where channel_id = $2 and who = $3)
				and not exists (select 1 from mailbox_rules a where a.channel_id = $2 and a.sender = $3 and a.company = '')
			on conflict do nothing`, c.Tenant, c.ID, who); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into mailbox_rules (tenant_id, channel_id, sender, action) values ($1, $2, $3, $4)
			on conflict (channel_id, sender, company) do update set action = excluded.action`, c.Tenant, c.ID, who, *action)
		return err
	}
	if _, err := tx.Exec(ctx, `delete from mailbox_rules where channel_id = $1 and company = $2`, c.ID, who); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `insert into mailbox_rules (tenant_id, channel_id, sender, company, action)
		select $1, $2, x.sender, $3, coalesce($4, 'content') from (select distinct sender from mailbox_mails where channel_id = $2 and company_key = $3 and sender <> '') x
		where $4::text is not null or exists (select 1 from mailbox_rules a where a.channel_id = $2 and a.sender = x.sender and a.company = '')`, c.Tenant, c.ID, who, action)
	if err == nil && action != nil && tag.RowsAffected() == 0 {
		return httpx.ErrConflict.With("There are no mails of this company any more.")
	}
	return err
}

// chooseJudge allows or forbids that the AI judges what the free signs leave open.
func (m *module) chooseJudge(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		On      bool `json:"on"`
		Senders bool `json:"senders"` // also what is left out: first the senders, then what those write that are not only noise
	}](r)
	if err != nil {
		return err
	}
	err = m.changing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		if _, err := tx.Exec(ctx, `update channels set judging_since = case when $2 then coalesce(judging_since, now()) end,
			sifting_since = case when $2 then coalesce(sifting_since, case when $3 then now() end) end where id = $1`, c.ID, in.On, in.Senders); err != nil {
			return err
		}
		return m.chosen(ctx, tx, c, in.On)
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// chooseTake orders everything that fits. From the first time on, new mails that
// fit come by themselves. What an undo has put into the trash, or still would,
// comes back from there.
func (m *module) chooseTake(w http.ResponseWriter, r *http.Request) error {
	var out struct {
		Batch model.ID `json:"batch"`
		Mails int      `json:"mails"`
	}
	out.Batch = model.NewID()
	latest := 1 << 30
	if s := r.URL.Query().Get("latest"); s != "" {
		var err error
		if latest, err = strconv.Atoi(s); err != nil || latest < 1 || latest > 1<<30 {
			return httpx.Invalid("latest", "invalid")
		}
	}
	err := m.changing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		if _, err := tx.Exec(ctx, `update channels set choosing_since = coalesce(choosing_since, now()) where id = $1`, c.ID); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `update mailbox_mails m set batch = $2, taken_at = null, undoing = false, restoring = m.documents || m.known <> '{}'
			from (select o.mail_key from mailbox_list l join mailbox_mails o on o.channel_id = l.channel_id and o.mail_key = l.mail_key
				where l.channel_id = $1 and l.choice = 'take' and o.problem is null and (o.undoing or o.taken_at is null and o.batch is null)
				order by o.sent_at desc, o.mail_key limit $3) l
			where m.channel_id = $1 and m.mail_key = l.mail_key`, c.ID, out.Batch, latest)
		if err != nil {
			return err
		}
		out.Mails = int(tag.RowsAffected())
		if err := m.finishLater(ctx, tx, c); err != nil {
			return err
		}
		return m.chosen(ctx, tx, c, true)
	})
	if err != nil {
		return err
	}
	m.finishOrders(r)
	return httpx.JSON(w, http.StatusOK, out)
}

// chooseUndo puts what came with one order into the trash and the mails back on
// the list.
func (m *module) chooseUndo(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Batch model.ID `json:"batch"`
	}](r)
	if err != nil {
		return err
	}
	var out struct {
		Documents int `json:"documents"`
	}
	// A mail that came later would come again by itself.
	const decision = `decision = case when later then 'leave' else decision end`
	err = m.changing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
		tag, err := tx.Exec(ctx, `update mailbox_mails set `+decision+`, restoring = false, undoing = undoing or taken_at is not null or `+half+`,
			batch = case when undoing or taken_at is not null or `+half+` then batch end where channel_id = $1 and batch = $2`, c.ID, in.Batch)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return httpx.ErrNotFound
		}
		if err := tx.QueryRow(ctx, `select coalesce(sum(cardinality(documents)), 0) from mailbox_mails where channel_id = $1 and batch = $2`, c.ID, in.Batch).Scan(&out.Documents); err != nil {
			return err
		}
		if err := m.finishLater(ctx, tx, c); err != nil {
			return err
		}
		return m.chosen(ctx, tx, c, false)
	})
	if err != nil {
		return err
	}
	if n, done := m.finishOrders(r); done {
		out.Documents = min(n, out.Documents)
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// finishOrders moves the documents of an order to the trash or back while the person
// waits. After a while, or if something goes wrong, it leaves the rest to the job.
func (m *module) finishOrders(r *http.Request) (trashed int, done bool) {
	for start := time.Now(); time.Since(start) < maxAnswer; {
		n, more := 0, false
		if err := m.changing(r, func(ctx context.Context, tx pgx.Tx, c feed.Channel) (err error) {
			n, more, err = m.step(ctx, tx, c)
			return err
		}); err != nil {
			m.app.Log.Warn("an order of mails is finished later", "err", err)
			return trashed, false
		}
		if trashed += n; !more {
			return trashed, true
		}
	}
	return trashed, false
}

// finishLater sees to it that an order is finished whatever happens to this request.
func (m *module) finishLater(ctx context.Context, tx pgx.Tx, c feed.Channel) error {
	return c.FinishOrders(ctx, tx, time.Now().Add(maxAnswer))
}

// runOrder does what is left of the orders of a mailbox, as the person whose list it is.
func (m *module) runOrder(ctx context.Context, j jobs.Job) error {
	var in feed.OrderJob
	if err := json.Unmarshal(j.Payload, &in); err != nil {
		return jobs.Permanent(err)
	}
	for {
		c := feed.Channel{ID: in.Channel, Tenant: j.Tenant}
		var person *model.ID
		err := m.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select connected_by from channels where id = $1`, c.ID).Scan(&person)
		})
		if errors.Is(err, pgx.ErrNoRows) || err == nil && person == nil {
			return nil // the list is gone
		}
		if err != nil {
			return err
		}
		actor, err := m.app.DB.Actor(ctx, *person)
		if errors.Is(err, pgx.ErrNoRows) {
			return jobs.RetryAfter(err, time.Hour) // may be let in again
		}
		if err != nil {
			return err
		}
		more := false
		if err := m.app.DB.Tx(tenancy.With(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
			mine, err := lockList(ctx, tx, c)
			if err != nil || !mine {
				return err
			}
			_, more, err = m.step(ctx, tx, c)
			return err
		}); err != nil || !more {
			return err
		}
	}
}

// step does a small part of what orders have left to do, so that it holds up
// nobody. The caller has locked the list.
func (m *module) step(ctx context.Context, tx pgx.Tx, c feed.Channel) (trashed int, more bool, err error) {
	// Left by a version that did not know the mark.
	if _, err := tx.Exec(ctx, `update mailbox_mails set restoring = false where channel_id = $1 and restoring and batch is null`, c.ID); err != nil {
		return 0, false, err
	}
	keys, err := moving(ctx, tx, c, "undoing")
	if err != nil {
		return 0, false, err
	}
	if len(keys) > 0 {
		trashed, err = m.stepBack(ctx, tx, c, keys)
	} else if keys, err = moving(ctx, tx, c, "restoring"); err == nil && len(keys) > 0 {
		err = m.stepAgain(ctx, tx, c, keys)
	}
	if err != nil || len(keys) == 0 {
		return trashed, false, err
	}
	return trashed, true, m.chosen(ctx, tx, c, false)
}

func moving(ctx context.Context, tx pgx.Tx, c feed.Channel, how string) ([]string, error) {
	rows, err := tx.Query(ctx, `select mail_key from mailbox_mails where channel_id = $1 and `+how+` order by mail_key limit $2`, c.ID, perStep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// stepBack undoes some mails: what came with any mail of this list goes into the
// trash, unless another taken mail holds it too.
func (m *module) stepBack(ctx context.Context, tx pgx.Tx, c feed.Channel, keys []string) (int, error) {
	list, err := documentIDs(tx.Query(ctx, `with mine as materialized (select distinct unnest(documents || known) as id from mailbox_mails where channel_id = $1 and mail_key = any ($2)),
			fit as materialized (select id from mine where id in (select unnest(documents) from mailbox_mails where channel_id = $1 and documents <> '{}')
				and not exists (select 1 from (select unnest(documents || known) as id from mailbox_mails where channel_id = $1 and taken_at is not null and not undoing) o where o.id = mine.id))
		select d.id from fit join documents d on d.id = fit.id where d.tenant_id = $3 and d.status <> 'trashed' order by d.id for update of d`, c.ID, keys, c.Tenant))
	if err != nil {
		return 0, err
	}
	for _, id := range list {
		if err := m.app.Services.Documents().Trash(ctx, tx, id); err != nil {
			return 0, err
		}
	}
	_, err = tx.Exec(ctx, `update mailbox_mails set batch = null, taken_at = null, undoing = false, undone_at = now() where channel_id = $1 and mail_key = any ($2)`, c.ID, keys)
	return len(list), err
}

// stepAgain brings back the documents of some mails that were ordered again. If
// one of them has been deleted for good, the mail is fetched once more.
func (m *module) stepAgain(ctx context.Context, tx pgx.Tx, c feed.Channel, keys []string) error {
	list, err := documentIDs(tx.Query(ctx, `select d.id from documents d where d.tenant_id = $3 and d.status = 'trashed'
		and d.id = any (array(select unnest(documents || known) from mailbox_mails where channel_id = $1 and mail_key = any ($2))) order by d.id for update of d`, c.ID, keys, c.Tenant))
	if err != nil {
		return err
	}
	for _, id := range list {
		if err := m.app.Services.Documents().Restore(ctx, tx, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `with there as materialized (select d.id from documents d where d.id = any (array(select unnest(documents || known) from mailbox_mails where channel_id = $1 and mail_key = any ($2))))
		update mailbox_mails m set restoring = false, taken_at = case when not exists (select 1 from unnest(m.documents || m.known) u where u not in (select id from there)) then now() end,
			documents = array(select u from unnest(m.documents) u where u in (select id from there)), known = array(select u from unnest(m.known) u where u in (select id from there))
		where m.channel_id = $1 and m.mail_key = any ($2)`, c.ID, keys); err != nil {
		return err
	}
	gone, err := tx.Exec(ctx, `delete from mail_seen s using mailbox_mails m where s.channel_id = $1 and m.channel_id = $1 and s.mail_key = m.mail_key and m.mail_key = any ($2) and m.taken_at is null`, c.ID, keys)
	if err != nil || gone.RowsAffected() == 0 {
		return err
	}
	return m.chosen(ctx, tx, c, true)
}

func documentIDs(rows pgx.Rows, err error) ([]model.ID, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[model.ID])
}

// chosen tells open pages, and the worker that there is something to fetch.
func (m *module) chosen(ctx context.Context, tx pgx.Tx, c feed.Channel, fetch bool) error {
	if fetch {
		if _, err := tx.Exec(ctx, `select app_mailbox_due($1)`, c.ID); err != nil {
			return err
		}
	}
	return events.Publish(ctx, tx, events.Event{Type: events.TypeChannel, Tenant: c.Tenant, Data: map[string]model.ID{"id": c.ID}})
}
