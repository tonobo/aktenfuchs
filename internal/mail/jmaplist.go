package mail

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
)

const (
	jmapIDs   = 1000 // ids asked for at once; the server may give fewer
	jmapHeads = 100  // mails whose head and text are read at once
)

// The words that an IMAP server looks for itself.
var inTextWords = regexp.MustCompile(`(?i)\b(` + strings.Join(textWords, "|") + `)\b`)

var listHeaders = []string{"List-Unsubscribe", "List-Id", "Precedence"}

type jmapPart struct {
	PartID string `json:"partId"`
	Name   string `json:"name"`
	Type   string `json:"type"`
	Size   int64  `json:"size"`
}

// jmapHead is what the list needs of a mail.
type jmapHead struct {
	ID         string
	MessageID  []string
	From       []struct{ Name, Email string }
	Subject    string
	SentAt     string // as the mail says, so perhaps no date
	ReceivedAt time.Time
	Size       int64
	MailboxIDs map[string]bool
	TextBody   []jmapPart
	// Attachments are all parts that are not text to read, pictures in it included.
	Attachments []jmapPart
	BodyValues  map[string]struct {
		Value       string
		IsTruncated bool
	}
}

func (j *jmapClient) source() string {
	return source(j.c.Config.URL, j.c.Config.Username, j.account, j.folder)
}

// choose is that of imapBox. Ids stay the same as long as the folder does.
func (j *jmapClient) choose(ctx context.Context, a *app.App, c feed.Channel) (feed.Result, error) {
	st := &listState{}
	if err := readState(c, st); err != nil {
		return feed.Result{}, err
	}
	// Without After the state is that of a mailbox that took everything.
	if src := j.source(); st.Source != src || st.After.IsZero() {
		if err := forgetOld(ctx, a, c); err != nil {
			return feed.Result{}, err
		}
		st = &listState{progress: started(c, src), Down: 2, After: time.Now().UTC()}
		if err := setAside(ctx, a, c, st); err != nil {
			return feed.Result{}, err
		}
	} else if st.reachBack(c) {
		st.State, st.Next, st.Down = "", "", 2
	}
	return choose(ctx, a, c, j, st)
}

func (j *jmapClient) list(ctx context.Context, t *taker, st *listState) (more bool, err error) {
	begun := st.State == ""
	if begun {
		if more, err = j.listFolder(ctx, t, st); more || err != nil {
			return more, err
		}
	}
	for range listSteps {
		ids, state, more, err := j.changes(ctx, st.State)
		if errors.Is(err, errStale) {
			t.app.Log.Warn("the mail server has forgotten our state, listing the folder", "channel", t.c.ID)
			st.State, st.Next = "", ""
			return !begun, nil // or it never knows, and there is no hurry
		}
		if err != nil {
			return false, err
		}
		if _, err := j.listNew(ctx, t, st, ids); err != nil {
			return false, err
		}
		st.State = state
		if !more {
			return false, nil
		}
	}
	return true, nil
}

// listFolder goes through the folder, the latest first. What changes from its
// start on comes later as a change.
func (j *jmapClient) listFolder(ctx context.Context, t *taker, st *listState) (more bool, err error) {
	if st.Next == "" {
		if st.Next, err = j.currentState(ctx); err != nil {
			return false, err
		}
		if err := t.save(ctx); err != nil {
			return false, err
		}
	}
	filter := map[string]any{}
	if !st.Since.IsZero() {
		filter["after"] = st.Since.UTC().Format(time.RFC3339)
	}
	filter = j.where(filter)
	added := 0
	for seen, page := 0, 0; ; page++ {
		if page == jmapMaxPages {
			return false, feed.Problem("The folder has too many mails.")
		}
		var out struct {
			IDs []string `json:"ids"`
		}
		if err := j.call(ctx, "Email/query", map[string]any{"filter": filter, "position": seen, "limit": jmapIDs,
			"sort": []any{map[string]any{"property": "receivedAt", "isAscending": false}}}, &out); err != nil {
			return false, err
		}
		if len(out.IDs) == 0 {
			break
		}
		seen += len(out.IDs)
		n, err := j.listNew(ctx, t, st, out.IDs)
		if err != nil {
			return false, err
		}
		if added += n; added >= listStep*listSteps {
			return true, nil
		}
	}
	if added > 0 {
		return true, nil // mails deleted meanwhile move the pages, so look again
	}
	st.State, st.Next, st.Down = st.Next, "", 1
	return false, nil
}

// listNew lists those of the mails that are in the folder and not on the list.
func (j *jmapClient) listNew(ctx context.Context, t *taker, st *listState, ids []string) (added int, err error) {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = jmapKey(st.Source, id)
	}
	if err := t.app.DB.Tx(t.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select k from unnest($2::text[]) with ordinality as x (k, n) where not exists (select 1 from mailbox_mails where channel_id = $1 and mail_key = k and not away) order by n`, t.c.ID, keys)
		if err != nil {
			return err
		}
		keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		return 0, err
	}
	own := feed.OwnAddresses(t.c.Config.Username)
	for part := range slices.Chunk(slices.Compact(keys), jmapHeads) {
		ids := make([]string, len(part))
		for i, key := range part {
			ids[i] = idOf(key)
		}
		heads, broken, err := j.heads(ctx, ids, []string{"id", "messageId", "from", "subject", "sentAt", "receivedAt", "size", "mailboxIds", "textBody", "attachments"})
		if err != nil {
			return added, err
		}
		heads = slices.DeleteFunc(heads, func(m jmapHead) bool { return !j.has(m.MailboxIDs) })
		if len(heads)+len(broken) == 0 {
			continue
		}
		words, searched, err := j.withWords(ctx, heads)
		if err != nil {
			return added, err
		}
		rows := make([]listed, len(heads))
		for i, m := range heads {
			rows[i] = st.jmapRow(m, own, words[m.ID], !searched && m.cut())
		}
		if err := t.keep(ctx, func(ctx context.Context, tx pgx.Tx) error {
			for _, id := range broken {
				t.app.Log.Warn("a mail cannot be listed", "channel", t.c.ID, "mail", id)
				if _, err := tx.Exec(ctx, `insert into mailbox_mails (tenant_id, channel_id, mail_key, uid, sent_at, later, sign, problem) values ($1, $2, $3, 0, now(), false, 'unclear', 'unreadable')
					on conflict (channel_id, mail_key) do update set away = false`, t.c.Tenant, t.c.ID, jmapKey(st.Source, id)); err != nil {
					return err
				}
			}
			if len(rows) == 0 {
				return nil
			}
			return t.insert(ctx, tx, rows)
		}); err != nil {
			return added, err
		}
		added += len(rows) + len(broken)
	}
	return added, nil
}

// heads reads mails with the beginning of their text. The server answers for
// many at once, and one of them must not hold up the others: if an answer fails
// because of the mails, it goes on in halves, and one alone is read without its
// text. broken are those that still fail, once another one could be read.
func (j *jmapClient) heads(ctx context.Context, ids, properties []string) (heads []jmapHead, broken []string, err error) {
	read := func(ids []string, text bool) error {
		args, properties := map[string]any{"bodyProperties": []string{"partId", "name", "type", "size"}}, properties
		if text {
			args["fetchTextBodyValues"], args["maxBodyValueBytes"] = true, judgeBytes
			properties = append(slices.Clone(properties), "bodyValues")
		}
		var list []jmapHead
		if err := j.get(ctx, ids, args, properties, &list); err != nil {
			return err
		}
		heads = append(heads, list...)
		return nil
	}
	var first error
	var try func(ids []string) error
	try = func(ids []string) error {
		err := read(ids, true)
		if err == nil || !ofMails(err) {
			return err
		}
		if n := len(ids) / 2; n > 0 {
			if err := try(ids[:n]); err != nil {
				return err
			}
			return try(ids[n:])
		}
		if err = read(ids, false); err == nil || !ofMails(err) {
			return err
		}
		broken = append(broken, ids...)
		first = cmp.Or(first, err)
		return nil
	}
	if err := try(ids); err != nil {
		return nil, nil, err
	}
	if len(broken) == len(ids) {
		return nil, nil, first // perhaps because of the server
	}
	return heads, broken, nil
}

// ofMails reports whether an answer may have failed because of the mails asked for.
func ofMails(err error) bool {
	var call refusedCall
	var status httpStatus
	return errors.Is(err, errTooMuch) || errors.As(err, &call) && call != "serverUnavailable" ||
		errors.As(err, &status) && status.code >= 500 && status.code != http.StatusServiceUnavailable
}

// withWords asks the server which of those mails have one of the words whose text
// we have only in part. searched is false if it does not say.
func (j *jmapClient) withWords(ctx context.Context, heads []jmapHead) (found map[string]bool, searched bool, err error) {
	var from, to time.Time
	for _, m := range heads {
		if !m.cut() {
			continue
		}
		if from.IsZero() || m.ReceivedAt.Before(from) {
			from = m.ReceivedAt
		}
		if m.ReceivedAt.After(to) {
			to = m.ReceivedAt
		}
	}
	if from.IsZero() {
		return nil, true, nil
	}
	words := make([]any, len(textWords))
	for i, w := range textWords {
		words[i] = map[string]any{"body": w}
	}
	filter := map[string]any{"operator": "AND", "conditions": []any{
		// A mail cannot be asked for by its id.
		j.where(map[string]any{"after": from.UTC().Format(time.RFC3339), "before": to.UTC().Add(time.Second).Format(time.RFC3339)}),
		map[string]any{"operator": "OR", "conditions": words},
	}}
	found = map[string]bool{}
	seen := 0
	for range listSteps {
		var out struct {
			IDs []string `json:"ids"`
		}
		err := j.call(ctx, "Email/query", map[string]any{"filter": filter, "position": seen, "limit": jmapIDs,
			"sort": []any{map[string]any{"property": "receivedAt", "isAscending": false}}}, &out)
		var no refusedCall
		if errors.As(err, &no) {
			return found, false, nil // subject and attachments remain
		}
		if err != nil {
			return nil, false, err
		}
		if len(out.IDs) == 0 {
			return found, true, nil
		}
		for _, id := range out.IDs {
			found[id] = true
		}
		seen += len(out.IDs)
	}
	return found, false, nil
}

func (st *listState) jmapRow(m jmapHead, own []string, inText, unsearched bool) listed {
	// The time orders the list, as the number does with IMAP. It says what came
	// after the mailbox was connected, too, but not while the folder is listed
	// for the first time: mails may be dated ahead, and the clocks may differ.
	r := listed{Key: jmapKey(st.Source, m.ID), UID: uint32(min(max(m.ReceivedAt.Unix(), 0), 1<<32-1)), Subject: m.Subject, Size: m.Size, Unsearched: unsearched, Later: st.Down <= 1 && m.ReceivedAt.After(st.After)}
	r.Sent, _ = time.Parse(time.RFC3339, m.SentAt)
	if len(m.MessageID) > 0 {
		r.MessageID = m.MessageID[0]
	}
	if len(m.From) > 0 {
		r.Sender, r.SenderName = m.From[0].Email, m.From[0].Name
	}
	parts := make([]attached, len(m.Attachments))
	for i, p := range m.Attachments {
		parts[i] = attached{p.Name, p.Type, p.Size}
	}
	return r.complete(m.ReceivedAt, parts, own, inText || inTextWords.MatchString(m.Subject+" "+m.text(judgeBytes)))
}

// text is what a person would see of the first text, up to a number of characters.
func (m jmapHead) text(limit int) string {
	for _, p := range m.TextBody {
		if v, ok := m.BodyValues[p.PartID]; ok && strings.HasPrefix(strings.ToLower(p.Type), "text/") {
			return shown(v.Value, strings.EqualFold(p.Type, "text/html"), limit)
		}
	}
	return ""
}

// cut reports whether there is more text than we have.
func (m jmapHead) cut() bool {
	if len(m.TextBody) != 1 {
		return len(m.TextBody) > 1
	}
	v, ok := m.BodyValues[m.TextBody[0].PartID]
	return !ok || v.IsTruncated
}

// get reads mails into a list. Those that are gone are missing there.
func (j *jmapClient) get(ctx context.Context, ids []string, args map[string]any, properties []string, into any) error {
	args["ids"], args["properties"] = ids, properties
	return j.call(ctx, "Email/get", args, &struct {
		List any `json:"list"`
	}{into})
}

func (j *jmapClient) fetch(ctx context.Context, t *taker, l letter) (bool, error) {
	mails, err := j.emails(ctx, []string{l.id})
	if err != nil || len(mails) == 0 {
		return false, err
	}
	return true, j.hand(ctx, t, mails[0], l)
}

func (j *jmapClient) beginnings(ctx context.Context, ids []string) (map[string]string, error) {
	heads, _, err := j.heads(ctx, ids, []string{"id", "textBody"})
	if err != nil {
		return nil, err
	}
	texts := map[string]string{}
	for _, id := range ids {
		texts[id] = "" // of one that is gone, too
	}
	for _, m := range heads {
		texts[m.ID] = m.text(judgeText)
	}
	return texts, nil
}

func (j *jmapClient) beginning(ctx context.Context, id string) (string, error) {
	texts, err := j.beginnings(ctx, []string{id})
	return texts[id], err
}

func (j *jmapClient) personal(ctx context.Context, ids []string) ([]string, error) {
	properties := []string{"id"}
	for _, h := range listHeaders {
		properties = append(properties, "header:"+h)
	}
	found := []string{}
	for part := range slices.Chunk(ids, jmapPage) {
		var list []map[string]json.RawMessage
		if err := j.get(ctx, part, map[string]any{}, properties, &list); err != nil {
			return nil, err
		}
		for _, m := range list {
			var id, head string
			if err := json.Unmarshal(m["id"], &id); err != nil {
				return nil, err
			}
			for _, h := range listHeaders {
				var value *string
				if _ = json.Unmarshal(m["header:"+h], &value); value != nil {
					head += h + ":" + *value + "\n"
				}
			}
			if !fromList.MatchString(head) {
				found = append(found, id)
			}
		}
	}
	return found, nil
}

// refused is false: the server answers for many mails at once and leaves out
// what it does not have.
func (j *jmapClient) refused(error) bool { return false }

func (j *jmapClient) mark(ctx context.Context, _ feed.Channel, st *progress) (string, error) {
	_, err := j.setAll(ctx, st)
	return "", err
}
