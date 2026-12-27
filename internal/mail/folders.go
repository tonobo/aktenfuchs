package mail

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/emersion/go-imap/v2"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/model"
)

const (
	maxFolders = 500
	// Asking for the number of mails takes a command each on servers without
	// LIST-STATUS.
	maxCounted = 60
	// Mails whose parts the preview looks at.
	maxPreview = 1000
)

// Folder is a folder of a mailbox, or a label at Gmail.
type Folder struct {
	Name  string  `json:"name"`
	Mails *uint32 `json:"mails"` // null: not known
	// Role is inbox, all, archive, sent, drafts, junk or trash.
	Role string `json:"role,omitempty"`
}

// Preview is what the first fetch would bring in.
type Preview struct {
	Mails           int `json:"mails"`
	WithAttachments int `json:"withAttachments"`
	// More: there are more mails than were looked at, so WithAttachments is of the
	// latest ones only.
	More bool `json:"more"`
}

var (
	roles = map[imap.MailboxAttr]string{
		imap.MailboxAttrAll: "all", imap.MailboxAttrArchive: "archive", imap.MailboxAttrSent: "sent", imap.MailboxAttrDrafts: "drafts",
		imap.MailboxAttrJunk: "junk", imap.MailboxAttrTrash: "trash",
	}
	jmapRoles = []string{"inbox", "all", "archive", "sent", "drafts", "junk", "trash"}
)

// visit runs one of two functions on a mailbox after signing in.
func visit(ctx context.Context, a *app.App, c feed.Channel, withIMAP func(*imapBox) error, withJMAP func(context.Context, *jmapClient) error) (err error) {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	defer func() {
		if err != nil && ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if c.Kind == model.ChannelJMAP {
		j, err := enterJMAP(ctx, a, c)
		if err != nil {
			return err
		}
		defer j.CloseIdleConnections()
		return withJMAP(ctx, j)
	}
	b, err := enterIMAP(ctx, a, c)
	if err != nil {
		return err
	}
	defer b.close()
	return withIMAP(b)
}

// Enter signs in and does nothing more.
func Enter(ctx context.Context, a *app.App, c feed.Channel) error {
	return visit(ctx, a, c, func(*imapBox) error { return nil }, func(context.Context, *jmapClient) error { return nil })
}

// Folders lists the folders that can hold mails, the inbox first.
func Folders(ctx context.Context, a *app.App, c feed.Channel) (list []Folder, err error) {
	err = visit(ctx, a, c, func(b *imapBox) error {
		list, err = b.folders()
		return err
	}, func(ctx context.Context, j *jmapClient) error {
		boxes, err := j.mailboxes(ctx)
		for _, x := range boxes[:min(len(boxes), maxFolders)] {
			f := Folder{Name: x.path, Mails: &x.Mails}
			if slices.Contains(jmapRoles, x.Role) {
				f.Role = x.Role
			}
			list = append(list, f)
		}
		return err
	})
	slices.SortStableFunc(list, func(x, y Folder) int {
		if x.Role == "inbox" {
			return -1
		} else if y.Role == "inbox" {
			return 1
		}
		return cmp.Compare(strings.ToLower(x.Name), strings.ToLower(y.Name))
	})
	return list, err
}

func (b *imapBox) folders() (list []Folder, err error) {
	count := &imap.StatusOptions{NumMessages: true}
	options := &imap.ListOptions{ReturnSpecialUse: b.Caps().Has(imap.CapSpecialUse)}
	if b.Caps().Has(imap.CapListStatus) {
		options.ReturnStatus = count
	}
	found, err := b.List("", "*", options).Collect()
	if err != nil {
		return nil, err
	}
	for _, d := range found {
		if len(list) == maxFolders {
			break
		}
		if slices.ContainsFunc(d.Attrs, func(x imap.MailboxAttr) bool {
			return strings.EqualFold(string(x), string(imap.MailboxAttrNoSelect)) || strings.EqualFold(string(x), string(imap.MailboxAttrNonExistent))
		}) {
			continue
		}
		f := Folder{Name: d.Mailbox}
		if strings.EqualFold(d.Mailbox, "INBOX") {
			f.Name, f.Role = "INBOX", "inbox"
		}
		for _, x := range d.Attrs {
			for attr, role := range roles {
				if strings.EqualFold(string(x), string(attr)) {
					f.Role = role
				}
			}
		}
		if d.Status != nil {
			f.Mails = d.Status.NumMessages
		} else if options.ReturnStatus == nil && len(list) < maxCounted {
			var no *imap.Error
			if s, err := b.Status(d.Mailbox, count).Wait(); err == nil {
				f.Mails = s.NumMessages
			} else if !errors.As(err, &no) { // a folder without rights is still one
				return nil, err
			}
		}
		list = append(list, f)
	}
	return list, nil
}

// CreateFolder makes a folder or label. One that is there already is fine.
func CreateFolder(ctx context.Context, a *app.App, c feed.Channel, name string) error {
	refused := feed.Coded{Code: feed.CodeFolder, Text: feed.Problemf("The mail server does not create the folder “%s”.", name)}
	return visit(ctx, a, c, func(b *imapBox) error {
		err := b.Create(name, nil).Wait()
		var no *imap.Error
		if !errors.As(err, &no) {
			return err
		}
		if _, serr := b.Status(name, &imap.StatusOptions{NumMessages: true}).Wait(); serr == nil {
			return nil
		}
		return refused
	}, func(ctx context.Context, j *jmapClient) error {
		if _, err := j.mailbox(ctx, name); feed.CodeOf(err) != feed.CodeFolder {
			return err
		}
		var out struct {
			Created map[string]any `json:"created"`
		}
		err := j.call(ctx, "Mailbox/set", map[string]any{"create": map[string]any{"new": map[string]any{"name": name, "parentId": nil}}}, &out)
		if err == nil && out.Created["new"] == nil {
			return refused
		}
		return err
	})
}

// Look counts what the first fetch of the folder in c would bring in. It
// changes nothing and reads no mail.
func Look(ctx context.Context, a *app.App, c feed.Channel) (p Preview, err error) {
	since := started(c, "").Since
	err = visit(ctx, a, c, func(b *imapBox) error {
		// The connection is closed twice then, which does no harm.
		if err := b.open(c.Config.Folder, true); err != nil {
			return err
		}
		uids, err := b.search(1, 0, since)
		if err != nil || len(uids) == 0 {
			return err
		}
		slices.Sort(uids)
		p.Mails = len(uids)
		p.More = len(uids) > maxPreview
		mails, err := b.Fetch(imap.UIDSetNum(uids[max(0, len(uids)-maxPreview):]...), &imap.FetchOptions{UID: true, BodyStructure: &imap.FetchItemBodyStructure{Extended: true}}).Collect()
		for _, data := range mails {
			if data.BodyStructure != nil && hasAttachment(data.BodyStructure) {
				p.WithAttachments++
			}
		}
		return err
	}, func(ctx context.Context, j *jmapClient) (err error) {
		if j.folder, err = j.mailbox(ctx, c.Config.Folder); err != nil {
			return err
		}
		if p.Mails, err = j.count(ctx, since, false); err != nil {
			return err
		}
		p.WithAttachments, err = j.count(ctx, since, true)
		return err
	})
	return p, err
}

// hasAttachment is a good guess: named parts and those called attachment.
func hasAttachment(s imap.BodyStructure) (found bool) {
	s.Walk(func(_ []int, part imap.BodyStructure) bool {
		single, ok := part.(*imap.BodyStructureSinglePart)
		if !ok {
			return true
		}
		d := single.Disposition()
		attached := d != nil && strings.EqualFold(d.Value, "attachment")
		// Pictures in the text have names too.
		inline := strings.EqualFold(single.Type, "image") && (d == nil || strings.EqualFold(d.Value, "inline"))
		found = found || attached || single.Filename() != "" && !inline
		return true
	})
	return found
}

// count asks for the number of mails in the folder since then.
func (j *jmapClient) count(ctx context.Context, since time.Time, attachment bool) (int, error) {
	filter := map[string]any{"inMailbox": j.folder}
	if !since.IsZero() {
		filter["after"] = since.UTC().Format(time.RFC3339)
	}
	if attachment {
		filter["hasAttachment"] = true
	}
	var out struct {
		Total int `json:"total"`
	}
	err := j.call(ctx, "Email/query", map[string]any{"filter": filter, "limit": 1, "calculateTotal": true}, &out)
	return out.Total, err
}
