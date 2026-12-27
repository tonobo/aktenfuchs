package mail

import (
	"context"
	"encoding/json"
	"errors"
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
	BodyValues  map[string]struct{ Value string }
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
	if src := j.source(); st.Source != src {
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
	if st.State == "" {
		if more, err = j.listFolder(ctx, t, st); more || err != nil {
			return more, err
		}
	}
	for range listSteps {
		ids, state, more, err := j.changes(ctx, st.State)
		if errors.Is(err, errStale) {
			t.app.Log.Warn("the mail server has forgotten our state, listing the folder", "channel", t.c.ID)
			st.State, st.Next = "", ""
			return true, nil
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
	filter := map[string]any{"inMailbox": j.folder}
	if !st.Since.IsZero() {
		filter["after"] = st.Since.UTC().Format(time.RFC3339)
	}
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
		var heads []jmapHead
		if err := j.get(ctx, ids, map[string]any{"fetchTextBodyValues": true, "maxBodyValueBytes": judgeBytes, "bodyProperties": []string{"partId", "name", "type"}},
			[]string{"id", "messageId", "from", "subject", "sentAt", "receivedAt", "size", "mailboxIds", "textBody", "attachments", "bodyValues"}, &heads); err != nil {
			return added, err
		}
		rows := make([]listed, 0, len(heads))
		for _, m := range heads {
			if m.MailboxIDs[j.folder] {
				rows = append(rows, st.jmapRow(m, own))
			}
		}
		if len(rows) == 0 {
			continue
		}
		if err := t.keep(ctx, func(ctx context.Context, tx pgx.Tx) error { return t.insert(ctx, tx, rows) }); err != nil {
			return added, err
		}
		added += len(rows)
	}
	return added, nil
}

func (st *listState) jmapRow(m jmapHead, own []string) listed {
	// The time orders the list, as the number does with IMAP.
	r := listed{Key: jmapKey(st.Source, m.ID), UID: uint32(min(max(m.ReceivedAt.Unix(), 0), 1<<32-1)), Subject: m.Subject, Size: m.Size, Later: m.ReceivedAt.After(st.After)}
	r.Sent, _ = time.Parse(time.RFC3339, m.SentAt)
	if len(m.MessageID) > 0 {
		r.MessageID = m.MessageID[0]
	}
	if len(m.From) > 0 {
		r.Sender, r.SenderName = m.From[0].Email, m.From[0].Name
	}
	parts := make([]attached, len(m.Attachments))
	for i, p := range m.Attachments {
		parts[i] = attached{p.Name, p.Type}
	}
	return r.complete(m.ReceivedAt, parts, own, inTextWords.MatchString(m.Subject+" "+m.text(judgeBytes)))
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
	var heads []jmapHead
	if err := j.get(ctx, ids, map[string]any{"fetchTextBodyValues": true, "maxBodyValueBytes": judgeBytes, "bodyProperties": []string{"partId", "type"}}, []string{"id", "textBody", "bodyValues"}, &heads); err != nil {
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
