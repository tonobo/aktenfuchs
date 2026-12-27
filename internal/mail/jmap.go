package mail

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/signin"
)

const (
	jmapCore = "urn:ietf:params:jmap:core"
	jmapMail = "urn:ietf:params:jmap:mail"

	jmapTimeout  = time.Minute
	blobTimeout  = 10 * time.Minute
	maxJMAP      = 16 << 20 // answer of a call
	jmapPage     = 250      // servers must allow 500 at least
	jmapMaxPages = 4000
)

// Where a JMAP session may be if only the server is given.
var sessionPaths = []string{"/.well-known/jmap", "/jmap/session", "/jmap"}

// errStale means that the server no longer knows what changed since our state.
var errStale = errors.New("jmap: cannot calculate changes")

// jmapState is where fetching stands. At first the folder is listed: old mails
// are noted as known, the rest is fetched. Then the server is asked for changes
// only, so the size of the mailbox does not matter.
type jmapState struct {
	progress
	State string `json:"state,omitempty"` // of Email at the server; empty: list the folder
	Next  string `json:"next,omitempty"`  // State once the listing is done
}

type jmapClient struct {
	*http.Client
	c           feed.Channel
	bearer      bool
	renew       func(context.Context) (string, error) // gets another token; nil: there is none
	session     jmapSession
	apiURL      string
	downloadURL string
	account     string
	folder      string   // id, several with commas, or feed.AllFolders
	folders     []string // ids
	moveTo      string   // id
}

// enter chooses the folders that the other methods work on.
func (j *jmapClient) enter(ctx context.Context, c feed.Config) error {
	path := c.Folder
	if len(c.Folders) > 0 {
		return j.enterSeveral(ctx, c.Folders)
	}
	if path != feed.AllFolders {
		id, err := j.mailbox(ctx, path)
		j.folder, j.folders = id, []string{id}
		return err
	}
	list, err := j.mailboxes(ctx)
	if err != nil {
		return err
	}
	byID := map[string]jmapFolder{}
	for _, b := range list {
		byID[b.ID] = b
	}
	j.folder, j.folders = path, nil
	for _, b := range list {
		if b.MyRights.MayReadItems != nil && !*b.MyRights.MayReadItems {
			continue
		}
		wanted, at := true, b
		for range list { // no loop is longer than the list
			if wanted = wanted && !slices.Contains([]string{"drafts", "sent", "junk", "trash"}, at.Role); !wanted || at.ParentID == nil {
				break
			}
			at = byID[*at.ParentID]
		}
		if wanted {
			j.folders = append(j.folders, b.ID)
		}
	}
	if len(j.folders) == 0 {
		return feed.Coded{Code: feed.CodeFolder, Text: feed.Problem("The mailbox has no folder that can be read.")}
	}
	return nil
}

func (j *jmapClient) enterSeveral(ctx context.Context, paths []string) error {
	list, err := j.mailboxes(ctx)
	if err != nil {
		return err
	}
	j.folders = nil
	for _, path := range paths {
		id, err := findFolder(list, path)
		if err != nil {
			return err
		}
		j.folders = append(j.folders, id)
	}
	// In one order, so that the same folders are the same source.
	slices.Sort(j.folders)
	j.folders = slices.Compact(j.folders)
	j.folder = strings.Join(j.folders, ",")
	return nil
}

func (j *jmapClient) has(m map[string]bool) bool {
	return slices.ContainsFunc(j.folders, func(id string) bool { return m[id] })
}

// where is the filter for the mails of the folders that meet the condition, which may be empty.
func (j *jmapClient) where(condition map[string]any) map[string]any {
	if len(j.folders) == 1 {
		condition["inMailbox"] = j.folders[0]
		return condition
	}
	in := make([]any, len(j.folders))
	for i, id := range j.folders {
		in[i] = map[string]any{"inMailbox": id}
	}
	all := []any{map[string]any{"operator": "OR", "conditions": in}}
	if len(condition) > 0 {
		all = append(all, condition)
	}
	return map[string]any{"operator": "AND", "conditions": all}
}

type jmapSession struct {
	Username        string                 `json:"username"`
	APIURL          string                 `json:"apiUrl"`
	DownloadURL     string                 `json:"downloadUrl"`
	PrimaryAccounts map[string]string      `json:"primaryAccounts"`
	Accounts        map[string]jmapAccount `json:"accounts"`
}

type jmapEmail struct {
	ID         string          `json:"id"`
	BlobID     string          `json:"blobId"`
	Size       int64           `json:"size"`
	ReceivedAt time.Time       `json:"receivedAt"`
	MailboxIDs map[string]bool `json:"mailboxIds"`
}

func openJMAP(ctx context.Context, a *app.App, c feed.Channel) (*jmapClient, error) {
	j, err := enterJMAP(ctx, a, c)
	if err != nil {
		return nil, err
	}
	if err = j.enter(ctx, c.Config); err == nil && c.Config.MoveTo != "" {
		j.moveTo, err = j.mailbox(ctx, c.Config.MoveTo)
	}
	if err != nil {
		j.CloseIdleConnections()
		return nil, err
	}
	return j, nil
}

// enterJMAP logs in, with a password or a token.
func enterJMAP(ctx context.Context, a *app.App, c feed.Channel) (*jmapClient, error) {
	j := &jmapClient{c: c}
	if c.Config.Auth != "" {
		var err error
		if j.c.Password, _, err = signin.Access(ctx, a, c, false); err != nil {
			return nil, err
		}
		j.bearer = true
		if !c.Trial {
			j.renew = func(ctx context.Context) (string, error) {
				last := c
				last.Token.Access = j.c.Password
				token, _, err := signin.Access(ctx, a, last, true)
				return token, err
			}
		}
	}
	j.Client = c.Config.HTTP()
	if err := j.connect(ctx); err != nil {
		j.CloseIdleConnections()
		return nil, err
	}
	return j, nil
}

func (j *jmapClient) connect(ctx context.Context) error {
	base, err := url.Parse(j.c.Config.URL)
	if err != nil {
		return err
	}
	tries := []string{base.String()}
	if strings.Trim(base.Path, "/") == "" {
		tries = nil
		for _, p := range sessionPaths {
			tries = append(tries, base.JoinPath(p).String())
		}
	}
	for i, u := range tries {
		err = j.getSession(ctx, u, &j.session)
		var status httpStatus
		// Only "not here" leads to the next guess.
		if err == nil || i == len(tries)-1 || !errors.As(err, &status) || status.code == http.StatusUnauthorized || status.code >= 500 {
			break
		}
	}
	if err != nil {
		return err
	}
	if id := j.c.Config.AccountID; id != "" {
		if !j.session.Accounts[id].mail() {
			return feed.Coded{Code: feed.CodeMailboxRefused, Text: "The sign-in is good, but the mail server does not open this mailbox with it."}
		}
		j.account = id
	} else if j.account = j.session.PrimaryAccounts[jmapMail]; j.account == "" {
		return feed.Problem("This account has no mailbox.")
	}
	if j.apiURL, err = j.resolve(base, j.session.APIURL); err != nil {
		return err
	}
	j.downloadURL, err = j.resolve(base, j.session.DownloadURL)
	return err
}

// resolve accepts the addresses the server names, on other hosts too, as large
// providers do. The server has the password anyway, but it must not travel
// without encryption, and addresses inside this machine stay out of reach. A
// token of a sign-in goes to no other host.
func (j *jmapClient) resolve(base *url.URL, s string) (string, error) {
	u, err := base.Parse(strings.NewReplacer("{", "%7B", "}", "%7D").Replace(s))
	if err != nil || s == "" || u.User != nil || u.Scheme != "https" && u.Scheme != base.Scheme ||
		j.c.Config.Auth != "" && !signin.SameOrigin(j.c.Config.URL, u.String()) {
		return "", feed.Problem("The mail server names an address that cannot be used.")
	}
	return strings.NewReplacer("%7B", "{", "%7D", "}").Replace(u.String()), nil
}

type httpStatus struct {
	code     int
	location string
}

func (s httpStatus) Error() string { return fmt.Sprintf("jmap: status %d", s.code) }

// problem says what a status means for the person who set up the channel.
func (s httpStatus) problem() error {
	switch {
	case s.code == http.StatusUnauthorized, s.code == http.StatusForbidden:
		return feed.Coded{Code: feed.CodeLoginRefused, Text: "The mail server refused user name or password."}
	case s.code >= 300 && s.code < 400:
		return feed.Problemf("The mail server sends us on to another address, which is not followed. If you trust it, enter it instead: %s", s.location)
	case s.code == http.StatusNotFound, s.code == http.StatusMethodNotAllowed:
		return feed.Problem("There is no JMAP at this address. Try the address of the session, often ending in /.well-known/jmap or /jmap/session.")
	case s.code == http.StatusTooManyRequests, s.code >= 500:
		return feed.Problemf("The mail server is not available right now (status %d).", s.code)
	}
	return feed.Problemf("The mail server answered with status %d.", s.code)
}

func (j *jmapClient) getSession(ctx context.Context, u string, into any) error {
	ctx, cancel := context.WithTimeout(ctx, jmapTimeout)
	defer cancel()
	resp, err := j.send(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxJMAP)).Decode(into); err != nil {
		return feed.Problem("There is a web page at this address, but no JMAP.")
	}
	return nil
}

// send makes a request. Any status but 200 is an error that holds httpStatus
// and its explanation.
func (j *jmapClient) send(ctx context.Context, method, u string, body []byte) (*http.Response, error) {
	if j.c.Password == "" {
		return nil, errNobody
	}
	renewed := false
	for {
		r, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		if j.bearer {
			r.Header.Set("Authorization", "Bearer "+j.c.Password)
		} else {
			r.SetBasicAuth(j.c.Config.Username, j.c.Password)
		}
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		resp, err := j.Do(r)
		if err != nil {
			return nil, &transportError{err}
		}
		if resp.StatusCode == http.StatusOK {
			return resp, nil
		}
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusUnauthorized && !j.bearer && wantsBearer(resp.Header) {
			j.bearer = true // the password is an API token
			continue
		}
		if resp.StatusCode == http.StatusUnauthorized && j.renew != nil && !renewed {
			// The token has ended, maybe before its time.
			if j.c.Password, err = j.renew(ctx); err != nil {
				return nil, err
			}
			renewed = true
			continue
		}
		s := httpStatus{resp.StatusCode, feed.Clean(resp.Header.Get("Location"))}
		if j.c.Config.Auth != "" && (s.code == http.StatusUnauthorized || s.code == http.StatusForbidden) {
			return nil, errors.Join(feed.Coded{Code: feed.CodeMailboxRefused, Text: "The mail server does not accept the sign-in."}, s)
		}
		return nil, errors.Join(s.problem(), s)
	}
}

func wantsBearer(h http.Header) bool {
	all := strings.ToLower(strings.Join(h.Values("WWW-Authenticate"), ","))
	return strings.Contains(all, "bearer") && !strings.Contains(all, "basic")
}

// errTooMuch is an answer longer than maxJMAP.
var errTooMuch = errors.New("the answer is too long")

// refusedCall is the type of the error that a method call ended with.
type refusedCall string

func (r refusedCall) Error() string { return string(r) }

// call makes one method call and reads its result into out.
func (j *jmapClient) call(ctx context.Context, method string, args map[string]any, out any) error {
	ctx, cancel := context.WithTimeout(ctx, jmapTimeout)
	defer cancel()
	args["accountId"] = j.account
	body, err := json.Marshal(map[string]any{"using": []string{jmapCore, jmapMail}, "methodCalls": []any{[]any{method, args, "0"}}})
	if err != nil {
		return err
	}
	resp, err := j.send(ctx, http.MethodPost, j.apiURL, body)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	var answer struct {
		MethodResponses [][]json.RawMessage `json:"methodResponses"`
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxJMAP}
	if err := json.NewDecoder(limited).Decode(&answer); err != nil {
		if limited.N <= 0 {
			err = errTooMuch
		}
		return &transportError{fmt.Errorf("jmap: %s: %w", method, err)}
	}
	if len(answer.MethodResponses) == 0 || len(answer.MethodResponses[0]) < 2 {
		return fmt.Errorf("jmap: %s: empty answer", method)
	}
	var name string
	if err := json.Unmarshal(answer.MethodResponses[0][0], &name); err != nil {
		return err
	}
	if name == "error" {
		var e struct{ Type string }
		_ = json.Unmarshal(answer.MethodResponses[0][1], &e)
		if e.Type == "cannotCalculateChanges" {
			return errStale
		}
		return errors.Join(feed.Problemf("The mail server refused a request (%s: %s).", method, e.Type), refusedCall(e.Type))
	}
	return json.Unmarshal(answer.MethodResponses[0][1], out)
}

type jmapFolder struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	ParentID *string `json:"parentId"`
	Role     string  `json:"role"`
	Mails    uint32  `json:"totalEmails"`
	MyRights struct {
		MayReadItems *bool `json:"mayReadItems"`
	} `json:"myRights"`

	path string // with "/" between the names
}

func (j *jmapClient) mailboxes(ctx context.Context) ([]jmapFolder, error) {
	var out struct {
		List []jmapFolder `json:"list"`
	}
	if err := j.call(ctx, "Mailbox/get", map[string]any{"ids": nil, "properties": []string{"id", "name", "parentId", "role", "totalEmails", "myRights"}}, &out); err != nil {
		return nil, err
	}
	byID := map[string]jmapFolder{}
	for _, b := range out.List {
		byID[b.ID] = b
	}
	for i, b := range out.List {
		s := b.Name
		for range out.List { // no loop is longer than the list
			if b.ParentID == nil {
				break
			}
			b = byID[*b.ParentID]
			s = b.Name + "/" + s
		}
		out.List[i].path = s
	}
	return out.List, nil
}

// mailbox finds a folder by its path.
func (j *jmapClient) mailbox(ctx context.Context, path string) (string, error) {
	list, err := j.mailboxes(ctx)
	if err != nil {
		return "", err
	}
	return findFolder(list, path)
}

func findFolder(list []jmapFolder, path string) (string, error) {
	for _, b := range list {
		if strings.EqualFold(path, "INBOX") && b.Role == "inbox" || strings.EqualFold(b.path, path) {
			return b.ID, nil
		}
	}
	return "", feed.Coded{Code: feed.CodeFolder, Text: feed.Problemf("The folder “%s” does not exist.", path)}
}

// currentState asks for the state of all mails without getting any.
func (j *jmapClient) currentState(ctx context.Context) (string, error) {
	var out struct {
		State string `json:"state"`
	}
	err := j.call(ctx, "Email/get", map[string]any{"ids": []string{}, "properties": []string{"id"}}, &out)
	return out.State, err
}

// pages goes through the folder, oldest first. Before limits it to old mails.
func (j *jmapClient) pages(ctx context.Context, before time.Time, page func(ids []string) error) error {
	filter := map[string]any{}
	if !before.IsZero() {
		filter["before"] = before.UTC().Format(time.RFC3339)
	}
	filter = j.where(filter)
	seen := 0
	for range jmapMaxPages {
		var out struct {
			IDs []string `json:"ids"`
		}
		if err := j.call(ctx, "Email/query", map[string]any{"filter": filter, "position": seen, "limit": jmapPage,
			"sort": []any{map[string]any{"property": "receivedAt", "isAscending": true}}}, &out); err != nil {
			return err
		}
		if len(out.IDs) == 0 {
			return nil
		}
		seen += len(out.IDs)
		if err := page(out.IDs); err != nil {
			return err
		}
	}
	return feed.Problem("The folder has too many mails.")
}

// changes lists what is new or changed, mails moved into the folder included.
func (j *jmapClient) changes(ctx context.Context, since string) (ids []string, state string, more bool, err error) {
	var out struct {
		NewState       string   `json:"newState"`
		HasMoreChanges bool     `json:"hasMoreChanges"`
		Created        []string `json:"created"`
		Updated        []string `json:"updated"`
	}
	err = j.call(ctx, "Email/changes", map[string]any{"sinceState": since, "maxChanges": jmapPage}, &out)
	return append(out.Created, out.Updated...), out.NewState, out.HasMoreChanges, err
}

// emails returns those of ids that are in the folder now, oldest first.
func (j *jmapClient) emails(ctx context.Context, ids []string) (list []jmapEmail, err error) {
	for part := range slices.Chunk(ids, jmapPage) {
		var out struct {
			List []jmapEmail `json:"list"`
		}
		if err := j.call(ctx, "Email/get", map[string]any{"ids": part, "properties": []string{"id", "blobId", "size", "receivedAt", "mailboxIds"}}, &out); err != nil {
			return nil, err
		}
		for _, m := range out.List {
			if j.has(m.MailboxIDs) {
				list = append(list, m)
			}
		}
	}
	slices.SortStableFunc(list, func(a, b jmapEmail) int { return a.ReceivedAt.Compare(b.ReceivedAt) })
	return list, nil
}

func (j *jmapClient) download(ctx context.Context, m jmapEmail) (*http.Response, error) {
	u := strings.NewReplacer("{accountId}", url.PathEscape(j.account), "{blobId}", url.PathEscape(m.BlobID),
		"{type}", url.QueryEscape(mimeMessage), "{name}", "mail.eml").Replace(j.downloadURL)
	resp, err := j.send(ctx, http.MethodGet, u, nil)
	var s httpStatus
	if errors.As(err, &s) && (s.code == http.StatusUnauthorized || s.code == http.StatusTooManyRequests || s.code >= 500) {
		err = &transportError{err}
	}
	return resp, err
}

func fetchJMAP(ctx context.Context, a *app.App, c feed.Channel) (feed.Result, error) {
	st := &jmapState{}
	if err := readState(c, st); err != nil {
		return feed.Result{}, err
	}
	j, err := openJMAP(ctx, a, c)
	if err != nil {
		return feed.Result{}, err
	}
	defer j.CloseIdleConnections()
	if c.Config.Choose {
		return j.choose(ctx, a, c)
	}
	src := source(c.Config.URL, c.Config.Username, j.account, j.folder)
	if st.Source != src {
		st = &jmapState{progress: started(c, src)}
	} else if st.reachBack(c) {
		// The old mails were noted as known. Those that were taken in have an id.
		if err := forgetOld(ctx, a, c); err != nil {
			return feed.Result{}, err
		}
		st.State, st.Next = "", ""
	}
	t := newTaker(a, c, &st.progress, st)
	f := &jmapFetch{jmapClient: j, t: t, st: st}

	var more bool
	switch {
	case st.full():
		err = f.take(ctx, sortedKeys(st.Tries))
	case st.State != "":
		more, err = f.follow(ctx)
	default:
		more, err = f.listing(ctx)
	}
	if errors.Is(err, errStale) {
		a.Log.Warn("the mail server has forgotten our state, listing the folder", "channel", c.ID)
		st.State, st.Next = "", ""
		// Without Since nothing is old: what is unknown now came meanwhile.
		st.Since = time.Time{}
		more, err = true, nil
	}
	if err == nil {
		err = errors.Join(t.settle(ctx), f.markAll(ctx))
	}
	if err != nil {
		return feed.Result{}, err
	}
	if err := t.save(ctx); err != nil {
		return feed.Result{}, err
	}
	if t.first != nil {
		return feed.Result{}, t.first
	}
	return st.result(more), nil
}

func forgetOld(ctx context.Context, a *app.App, c feed.Channel) error {
	return a.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from mail_seen where channel_id = $1 and starts_with(mail_key, 'jmap:') and message_id is null`, c.ID)
		return err
	})
}

type jmapFetch struct {
	*jmapClient
	t    *taker
	st   *jmapState
	done int
}

// listing goes through the whole folder. What changes from its start on comes
// later through follow.
func (f *jmapFetch) listing(ctx context.Context) (more bool, err error) {
	if f.st.Next == "" {
		next, err := f.currentState(ctx)
		if err != nil {
			return false, err
		}
		if !f.st.Since.IsZero() {
			if err := f.pages(ctx, f.st.Since, func(ids []string) error { return f.remember(ctx, ids) }); err != nil {
				return false, err
			}
		}
		f.st.Next = next
		if err := f.t.save(ctx); err != nil {
			return false, err
		}
	}
	errEnough := errors.New("enough for now")
	err = f.pages(ctx, time.Time{}, func(ids []string) error {
		ids, err := f.unknown(ctx, ids)
		if err != nil || len(ids) == 0 {
			return err
		}
		if f.done >= batch {
			return errEnough
		}
		return f.take(ctx, ids)
	})
	if errors.Is(err, errEnough) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if f.done > 0 {
		return true, nil // mails deleted meanwhile move the pages, so look again
	}
	f.st.State, f.st.Next = f.st.Next, ""
	return true, nil // catch up with what came meanwhile
}

// follow fetches what is new since the last time.
func (f *jmapFetch) follow(ctx context.Context) (more bool, err error) {
	for f.done < batch {
		ids, state, more, err := f.changes(ctx, f.st.State)
		if err != nil {
			return false, err
		}
		if ids, err = f.unknown(ctx, ids); err != nil {
			return false, err
		}
		if err := f.take(ctx, ids); err != nil {
			return false, err
		}
		f.st.State = state
		if err := f.t.save(ctx); err != nil {
			return false, err
		}
		if !more {
			// Last, so that a mail that always fails holds up nobody.
			return false, f.take(ctx, sortedKeys(f.st.Tries))
		}
	}
	return true, nil
}

func (f *jmapFetch) take(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	mails, err := f.emails(ctx, ids)
	if err != nil {
		return err
	}
	for _, id := range ids { // no longer there
		if !slices.ContainsFunc(mails, func(m jmapEmail) bool { return m.ID == id }) {
			delete(f.st.Tries, id)
		}
	}
	for _, m := range mails {
		if err := f.hand(ctx, f.t, m, letter{id: m.ID, key: f.key(m.ID)}); err != nil {
			return err
		}
		f.done++
	}
	return nil
}

// hand fetches a mail for the taker.
func (j *jmapClient) hand(ctx context.Context, t *taker, m jmapEmail, l letter) error {
	ctx, cancel := context.WithTimeout(ctx, blobTimeout)
	defer cancel()
	var resp *http.Response
	defer func() {
		if resp != nil {
			_ = resp.Body.Close()
		}
	}()
	l.size, l.open = m.Size, func() (r io.Reader, size int64, err error) {
		if resp, err = j.download(ctx, m); err != nil {
			return nil, 0, err
		}
		return resp.Body, resp.ContentLength, nil
	}
	return t.take(ctx, l)
}

func (f *jmapFetch) key(id string) string { return jmapKey(f.st.Source, id) }

func jmapKey(source, id string) string { return "jmap:" + source + ":" + id }

// unknown drops the ids of mails that were taken in or are old, and those that
// wait for another try.
func (f *jmapFetch) unknown(ctx context.Context, ids []string) (left []string, err error) {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = f.key(id)
	}
	known := map[string]bool{}
	err = f.t.app.DB.Tx(f.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select mail_key from mail_seen where channel_id = $1 and mail_key = any ($2::text[])`, f.c.ID, keys)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, k := range list {
			known[k] = true
		}
		return err
	})
	for i, id := range ids {
		if _, waits := f.st.Tries[id]; !known[keys[i]] && !waits && !slices.Contains(left, id) {
			left = append(left, id)
		}
	}
	return left, err
}

// remember notes old mails as known.
func (f *jmapFetch) remember(ctx context.Context, ids []string) error {
	keys := make([]string, len(ids))
	for i, id := range ids {
		keys[i] = f.key(id)
	}
	return f.t.app.DB.Tx(f.c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into mail_seen (tenant_id, channel_id, mail_key) select $1::uuid, $2::uuid, k from unnest($3::text[]) k
			on conflict do nothing`, f.c.Tenant, f.c.ID, keys)
		return err
	})
}

func (f *jmapFetch) markAll(ctx context.Context) error {
	n, err := f.setAll(ctx, &f.st.progress)
	if n > 0 { // deleted meanwhile, or no right to change
		f.t.app.Log.Warn("mails could not be marked", "channel", f.c.ID, "count", n)
	}
	return err
}

// setAll sets the keyword on stored mails or moves them, and counts those where
// that did not work.
func (j *jmapClient) setAll(ctx context.Context, st *progress) (failed int, err error) {
	if j.moveTo == "" && j.c.Config.Keyword == "" {
		st.Mark = nil
	}
	for part := range slices.Chunk(st.Mark, jmapPage) {
		update := map[string]any{}
		for _, id := range part {
			if j.moveTo != "" {
				update[id] = map[string]any{"mailboxIds/" + j.folder: nil, "mailboxIds/" + j.moveTo: true}
			} else {
				update[id] = map[string]any{"keywords/" + strings.ToLower(j.c.Config.Keyword): true}
			}
		}
		var out struct {
			NotUpdated map[string]struct{ Type string } `json:"notUpdated"`
		}
		if err := j.call(ctx, "Email/set", map[string]any{"update": update}, &out); err != nil {
			return failed, err
		}
		failed += len(out.NotUpdated)
	}
	st.Mark = nil
	return failed, nil
}

func sortedKeys(m map[string]int) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func checkJMAP(ctx context.Context, a *app.App, c feed.Channel) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	j, err := openJMAP(ctx, a, c)
	if err != nil {
		return "", err
	}
	defer j.CloseIdleConnections()
	if n := len(c.Config.Folders); n > 0 {
		return fmt.Sprintf("Signed in. All %d folders are there.", n), nil
	}
	return fmt.Sprintf("Signed in. The folder “%s” is there.", c.Config.Folder), nil
}
