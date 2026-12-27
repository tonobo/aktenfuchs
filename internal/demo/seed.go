package demo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/smtp"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	waitLimit = 5 * time.Minute
	waitPause = 200 * time.Millisecond
)

// seeder fills the running demo. Files go to the Ingestor, because only there
// they can have arrived in the past; everything else goes through the API, as
// the person who would do it.
type seeder struct {
	app   *app.App
	fake  *fakeai.Server
	base  string
	today time.Time

	tenants map[string]model.ID
	users   map[string]model.ID
	clients map[string]*client
	tags    map[string]model.ID // tenant/name
	watched model.ID            // channel
	mailbox string              // address of the first channel for mails
	docs    map[string]model.ID // by arrival.key
}

func (s *seeder) run(ctx context.Context) error {
	s.tenants, s.users, s.clients = map[string]model.ID{}, map[string]model.ID{}, map[string]*client{}
	s.tags, s.docs = map[string]model.ID{}, map[string]model.ID{}
	list := family(s.today)
	for _, step := range []struct {
		name string
		do   func(context.Context) error
	}{
		{"people", s.moveIn},
		{"channels", s.channels},
		{"files", func(ctx context.Context) error { return s.receive(ctx, list) }},
		{"mails", s.mails},
		{"processing", s.settle},
		{"filing", func(ctx context.Context) error { return s.file(ctx, list) }},
		{"sharing", s.arrange},
		{"processing", s.settle},
		{"questions", s.ask},
	} {
		if err := step.do(ctx); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return nil
}

func (s *seeder) moveIn(ctx context.Context) error {
	var both []model.ID
	for i, l := range logins {
		user, tenant, err := s.app.Auth.CreateUser(ctx, auth.NewUser{Name: l.Name, Email: l.Email, Password: password, IsAdmin: i == 0})
		if err != nil {
			return err
		}
		s.users[l.Name], s.tenants[l.Name] = user, tenant
		both = append(both, user)
	}
	for _, t := range []struct {
		kind, name, color string
		admins            []model.ID
	}{
		{"person", lotte, "#3b82a0", both},
		{"person", emil, "#b58a1b", both},
		{"business", studio, "#7d5ba6", both[:1]},
		{"virtual", couple, "#2f7d64", both},
	} {
		id, err := s.app.Auth.CreateTenant(ctx, auth.NewTenant{Kind: t.kind, Name: t.name, Color: t.color, Invite: t.admins})
		if err != nil {
			return fmt.Errorf("%s: %w", t.name, err)
		}
		s.tenants[t.name] = id
	}
	// They have accepted their invitations.
	if err := s.app.DB.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update memberships set state = 'active' where state = 'pending'`); err != nil {
			return err
		}
		for _, user := range both {
			if err := auth.SetAIAllowed(ctx, tx, user, true); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	for _, l := range logins {
		jar, err := cookiejar.New(nil)
		if err != nil {
			return err
		}
		c := &client{base: s.base, http: &http.Client{Jar: jar, Timeout: 2 * time.Minute}}
		if err := c.do(ctx, "POST", "/auth/local", map[string]string{"email": l.Email, "password": password}, nil); err != nil {
			return err
		}
		s.clients[l.Name] = c
	}
	for _, t := range []struct{ owner, name, color string }{
		{mara, tagHome, "#8a6a4a"}, {mara, tagContract, "#7d5ba6"}, {mara, tagWarranty, "#5b6fb5"}, {mara, tagTravel, "#2f7d64"},
		{jannis, tagCar, "#3b82a0"}, {jannis, tagTravel, "#2f7d64"},
		{lotte, tagSchool, "#d99a1c"}, {emil, tagContract, "#7d5ba6"}, {studio, tagMaterial, "#c2562d"},
	} {
		var made model.Tag
		if err := s.clients[manager(t.owner)].do(ctx, "POST", "/tags",
			map[string]any{"tenantId": s.tenants[t.owner], "name": t.name, "color": t.color}, &made); err != nil {
			return err
		}
		s.tags[t.owner+"/"+t.name] = made.ID
	}
	return nil
}

// manager is who acts for a tenant.
func manager(tenant string) string {
	if tenant == jannis {
		return jannis
	}
	return mara
}

func (s *seeder) channels(ctx context.Context) error {
	for _, c := range []map[string]any{
		{"kind": model.ChannelSMTP, "name": "Rechnungen per Mail", "config": map[string]any{"address": mailInvoices, "password": "", "allowedSenders": []string{"*@tierschutzbrief.example", "*@fernweh-tickets.example"}}},
		{"kind": model.ChannelSMTP, "name": "Privat, ohne KI", "aiPolicy": model.AINone, "config": map[string]any{"address": mailPrivate, "password": password}},
		{"kind": model.ChannelWatch, "name": "Scanner im Flur", "config": map[string]any{"path": watchFolder}},
	} {
		c["tenantId"] = s.tenants[mara]
		var made model.Channel
		if err := s.clients[mara].do(ctx, "POST", "/channels", c, &made); err != nil {
			return err
		}
		if made.Kind == model.ChannelWatch {
			s.watched = made.ID
		} else if s.mailbox == "" {
			// The server completes the address, so that nobody can guess it.
			s.mailbox, _ = made.Config["address"].(string)
		}
	}
	return nil
}

func (s *seeder) receive(ctx context.Context, list []arrival) error {
	for i, a := range list {
		data, err := a.file(s)
		if err != nil {
			return fmt.Errorf("%s: %w", a.name, err)
		}
		actor, err := s.app.DB.Actor(ctx, s.users[a.by])
		if err != nil {
			return err
		}
		r := model.IngestRequest{
			Tenant: s.tenants[a.owner], Source: model.Source{Kind: a.via},
			Files:   []model.IngestFile{{Name: a.name, Data: bytes.NewReader(data)}},
			AddedAt: s.today.AddDate(0, 0, -a.age).Add(time.Duration(i-len(list)) * time.Minute),
		}
		if a.via == model.SourceWatch {
			r.Channel = s.watched
		}
		if a.none {
			r.AIPolicy = model.AINone
		}
		res, err := s.app.Services.Ingestor().Ingest(tenancy.With(ctx, actor), r)
		if err != nil {
			return fmt.Errorf("%s: %w", a.name, err)
		}
		if item := res.Items[0]; item.DocumentID == "" {
			return fmt.Errorf("%s was not taken in: %+v", a.name, item)
		}
		s.docs[a.name] = res.Items[0].DocumentID
		s.docs[a.key] = res.Items[0].DocumentID
	}
	return nil
}

func (s *seeder) mails(ctx context.Context) error {
	pet := letter{
		from: "Tierschutzbrief Versicherung AG", addr: "Pfotenweg 6 · 04999 Lindental", color: plum, to: to(mara),
		info:    []string{"Versicherungsnummer: TB-77120", "Rechnungsdatum: " + german(s.today)},
		subject: "Beitragsrechnung für Kater Moritz",
		body:    []string{"Guten Tag Mara Winterfeld,", "für die Versicherung Ihres Katers Moritz berechnen wir den Beitrag für das nächste Jahr."},
		rows:    [][2]string{{"Krankenschutz Katze, 12 Monate", euro(18720)}}, total: [2]string{"Rechnungsbetrag", euro(18720)},
		after: []string{"Zahlbar bis " + german(s.today.AddDate(0, 0, 21)) + "."}, foot: "Tierschutzbrief Versicherung AG · Pfotenweg 6 · 04999 Lindental",
	}
	for _, m := range []struct {
		from, name, subject, text, file string
		data                            []byte
	}{
		{"service@tierschutzbrief.example", "Tierschutzbrief", "Ihre Beitragsrechnung", "Guten Tag,\n\nim Anhang finden Sie Ihre Rechnung.\n\nTierschutzbrief\n", "Beitragsrechnung.pdf", pet.pdf()},
		{"noreply@fernweh-tickets.example", "Fernweh Tickets", "Ihre Rechnung steht bereit",
			"Guten Tag Mara Winterfeld,\n\nIhre Rechnung zur Buchung FT-3391 steht in Ihrem Kundenkonto zum Download bereit:\nhttps://konto.fernweh-tickets.example/rechnungen/3391\n\nFernweh Tickets\n", "", nil},
	} {
		body := message(m.name+" <"+m.from+">", s.mailbox, m.subject, m.text, s.today, m.file, m.data)
		if err := s.deliver(ctx, m.from, s.mailbox, body); err != nil {
			return err
		}
	}
	return nil
}

// deliver hands a mail to the receiver, which may still be starting.
func (s *seeder) deliver(ctx context.Context, from, to string, body []byte) error {
	var err error
	for range 50 {
		if err = smtp.SendMail(s.app.Config.SMTPListen, nil, from, []string{to}, body); err == nil || !strings.Contains(err.Error(), "refused") {
			return err
		}
		if err := pause(ctx, waitPause); err != nil {
			return err
		}
	}
	return err
}

func pause(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// settle waits until all documents are processed.
func (s *seeder) settle(ctx context.Context) error {
	for end := time.Now().Add(waitLimit); time.Now().Before(end); {
		open := 0
		for _, state := range []string{"queued", "running", "dead"} {
			for name, c := range s.clients {
				var jobs model.Page[model.Job]
				if err := c.do(ctx, "GET", "/jobs?state="+state, nil, &jobs); err != nil {
					return err
				}
				if state == "dead" && jobs.Total > 0 {
					return fmt.Errorf("a job of %s failed: %s: %s", name, jobs.Items[0].Kind, jobs.Items[0].Error)
				}
				open += jobs.Total
				for _, j := range jobs.Items {
					if j.Kind == "stacks.find" || j.Kind == "duplicates.find" { // waits for more documents
						open--
					}
				}
			}
		}
		if open == 0 {
			return nil
		}
		if err := pause(ctx, waitPause); err != nil {
			return err
		}
	}
	return errors.New("the documents are still not processed")
}

// file does what people do in the inbox: look, correct, confirm.
func (s *seeder) file(ctx context.Context, list []arrival) error {
	for _, a := range list {
		if !a.filed {
			continue
		}
		c, path := s.clients[a.by], "/documents/"+string(s.docs[a.name])
		change := map[string]any{"suggestedTagIds": []model.ID{}}
		if a.title != "" {
			change["title"] = a.title
		}
		tags := []model.ID{}
		for _, t := range a.tags {
			tags = append(tags, s.tags[a.owner+"/"+t])
		}
		change["tagIds"] = tags
		if a.topic != "" {
			id, err := s.category(ctx, c, s.tenants[a.owner], a.topic)
			if err != nil {
				return err
			}
			change["categoryId"] = id
		}
		if err := errors.Join(c.do(ctx, "PATCH", path, change, nil), c.do(ctx, "POST", path+"/file", nil, nil)); err != nil {
			return fmt.Errorf("%s: %w", a.name, err)
		}
	}
	return nil
}

func (s *seeder) category(ctx context.Context, c *client, tenant model.ID, key string) (model.ID, error) {
	var list model.Page[model.Category]
	if err := c.do(ctx, "GET", "/categories?tenant="+string(tenant), nil, &list); err != nil {
		return "", err
	}
	for _, x := range list.Items {
		if x.Key != nil && *x.Key == key {
			return x.ID, nil
		}
	}
	return "", fmt.Errorf("there is no category %q", key)
}

func (s *seeder) arrange(ctx context.Context) error {
	share := func(by, subject string, id model.ID, with string, permission model.Permission) error {
		return s.clients[by].do(ctx, "POST", "/shares", map[string]any{"subject": subject, "subjectId": id, "targetTenantId": s.tenants[with], "permission": permission}, nil)
	}
	return errors.Join(
		share(mara, "tag", s.tags[mara+"/"+tagHome], couple, model.PermissionRead),
		share(mara, "document", s.docs["rent"], jannis, model.PermissionRead),
		share(jannis, "document", s.docs["holiday"], mara, model.PermissionEdit),
		s.clients[jannis].do(ctx, "POST", "/documents/"+string(s.docs["car"])+"/handover", map[string]any{"tenantId": s.tenants[mara]}, nil),
		s.clients[mara].do(ctx, "DELETE", "/documents/"+string(s.docs["flyer"]), nil, nil),
	)
}

// ask leaves two conversations behind.
func (s *seeder) ask(ctx context.Context) error {
	for _, q := range []string{"Wie lang ist die Kündigungsfrist im Kraftwerk Nord?", "Was haben wir letztes Jahr für Strom bezahlt?"} {
		var chat model.Chat
		if err := s.clients[mara].do(ctx, "POST", "/chats", map[string]any{}, &chat); err != nil {
			return err
		}
		if err := s.clients[mara].do(ctx, "POST", "/chats/"+string(chat.ID)+"/messages", map[string]string{"content": q}, nil); err != nil {
			return err
		}
	}
	return nil
}

func (s *seeder) scanned(text string) ([]byte, error) {
	s.fake.Know(text)
	return fakeai.ScanPDF(text)
}

func (s *seeder) photographed(text string) ([]byte, error) {
	s.fake.Know(text)
	return photo(text)
}

// Dates as the sample invoices write them.
var sampleDate = regexp.MustCompile(`\b(20\d\d)(-?)(\d\d)(-?)(\d\d)\b|\b\d\d\.\d\d\.20\d\d\b`)

// moved returns a sample invoice with all dates moved, so that the one on
// issued becomes the day with this age.
func (s *seeder) moved(xml []byte, issued string, age int) []byte {
	from, err := time.ParseInLocation(time.DateOnly, issued, time.Local)
	if err != nil {
		panic(err)
	}
	days := int(s.today.AddDate(0, 0, -age).Sub(from).Hours() / 24)
	return sampleDate.ReplaceAllFunc(xml, func(b []byte) []byte {
		for _, layout := range []string{time.DateOnly, "20060102", "02.01.2006"} {
			if t, err := time.Parse(layout, string(b)); err == nil {
				return []byte(t.AddDate(0, 0, days).Format(layout))
			}
		}
		return b
	})
}

func replaced(xml []byte, pairs ...string) []byte {
	return []byte(strings.NewReplacer(pairs...).Replace(string(xml)))
}

// pianoInvoice is an XRechnung for Lotte's piano lessons.
func (s *seeder) pianoInvoice() []byte {
	return replaced(s.moved(sample.XML(sample.XRechnungUBL), "2026-10-31", 21),
		"Jana Sonnenberg", mara, "jana@example.org", logins[0].Email, "Birkenallee 12", home[0], "Musterstadt", "Lindental", "12345", "04999")
}

// energyInvoice is a ZUGFeRD invoice for the workshop.
func (s *seeder) energyInvoice() ([]byte, error) {
	xml := replaced(s.moved(sample.XML(sample.FacturX), "2026-10-05", 3),
		"Jana Sonnenberg", studio, "Birkenallee 12", home[0], "Hinterhaus", "Werkstatt", "Musterstadt", "Lindental", "12345", "04999")
	return sample.PDF(context.Background(), "factur-x.xml", xml)
}

// client is a person at a browser.
type client struct {
	base string
	http *http.Client
}

func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+app.APIPrefix+path, body)
	if err != nil {
		return err
	}
	if in != nil {
		r.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(r)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, b)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}
