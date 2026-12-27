package feedtest

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/ai"
	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/deadlines"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/einvoice"
	"aktenfuchs/internal/einvoice/sample"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/push"
	"aktenfuchs/internal/shares"
	"aktenfuchs/internal/tenants"
)

// Number and account of the invoice sample.FacturX.
const (
	sampleNumber = "NE-2026-04711"
	sampleIBAN   = "DE89370400440532013000"
)

var dueDate = regexp.MustCompile(`(?s)<ram:DueDateDateTime>.*?</ram:DueDateDateTime>`)

// Whole is the application with the real modules behind a way in, and a fake AI.
type Whole struct {
	*apptest.Server
	AI *fakeai.Server
}

// Start runs it. register is the module under test and may be nil.
func Start(t *testing.T, register func(*app.App) error, change func(*config.Config)) *Whole {
	t.Helper()
	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fake.Close)
	modules := []func(*app.App) error{ai.Register, einvoice.Register, shares.Register, documents.Register, tenants.Register,
		deadlines.Register, push.Register, ingest.Register}
	if register != nil {
		modules = append(modules, register)
	}
	return &Whole{AI: fake, Server: apptest.New(t, apptest.Options{Jobs: true, Modules: modules, Config: func(c *config.Config) {
		fake.Configure(c)
		if change != nil {
			change(c)
		}
	}})}
}

// Delivery is one arrival of a PDF. The first one is new. With Try 1 the same
// thing comes again, with Try 2 the same PDF in another envelope.
type Delivery struct {
	Channel feed.Channel
	Try     int
	Mark    string // a word that is in the PDF, and only there
	PDF     []byte
}

// Mail is the delivery as a printer would mail it.
func (d Delivery) Mail() string {
	var b strings.Builder
	fmt.Fprintf(&b, "From: printer@example.org\r\nTo: archive@example.org\r\nSubject: Scan %[1]s\r\nMessage-ID: <%[1]s-%[2]d@example.org>\r\n"+
		"Date: Mon, 05 Jan 2026 10:00:0%[2]d +0000\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=x\r\n\r\n"+
		"--x\r\nContent-Type: text/plain\r\n\r\nScanned document %[1]s\r\n--x\r\nContent-Type: application/pdf; name=\"%[1]s.pdf\"\r\n"+
		"Content-Disposition: attachment; filename=\"%[1]s.pdf\"\r\nContent-Transfer-Encoding: base64\r\n\r\n", d.Mark, d.Try/2)
	for part := range slices.Chunk([]byte(base64.StdEncoding.EncodeToString(d.PDF)), 76) {
		b.Write(part)
		b.WriteString("\r\n")
	}
	b.WriteString("--x--\r\n")
	return b.String()
}

// Way is a way in, for Together.
type Way struct {
	Kind     model.ChannelKind
	Source   model.SourceKind
	Password string
	// Config prepares a channel of its own for each mark.
	Config  func(mark string) feed.Config
	Deliver func(Delivery)
}

// Together sends PDFs through a way in to different owners with different
// rules, and looks at the documents they end as.
func (s *Whole) Together(t *testing.T, w Way) {
	t.Helper()
	anna, ben := s.User("Anna"), s.User("Ben")
	made := map[string]model.ID{}
	for name, kind := range map[string]model.TenantKind{"Mia": model.TenantPerson, "Eltern": model.TenantVirtual} {
		var out model.Tenant
		if status, code := s.As(anna).JSON("POST", "/tenants", map[string]any{"kind": kind, "name": name}, &out); status/100 != 2 {
			t.Fatalf("tenant %s: %d %s", name, status, code)
		}
		made[name] = out.ID
	}
	child, parents := made["Mia"], made["Eltern"]
	s.Member(parents, ben.ID, "viewer", "active")
	shop := s.Tenant("business", "Laden")
	s.Member(shop, anna.ID, "admin", "active")

	// Anybody can write a mail, so it is filed by itself only if its account is known.
	s.Exec(`insert into correspondents (tenant_id, name, ibans) values ($1, 'Nordlicht Energie GmbH', array[$2])`, shop, sampleIBAN)
	stranger := model.StatusFiled
	if w.Source == model.SourceMail || w.Source == model.SourceSMTP {
		stranger = model.StatusInbox
	}

	for _, tt := range []struct {
		mark   string
		owner  model.ID
		policy model.AIPolicy
		auto   model.AutoFile
		want   model.DocStatus
		shared bool // the channel is shared with the virtual tenant of both
		clear  bool // without a due date, so that the fake AI is sure which date is the right one
	}{
		{"AF-10001", anna.Tenant, model.AIStandard, model.AutoFileOff, model.StatusInbox, false, true},
		{"AF-10002", child, model.AIStandard, model.AutoFileAlways, model.StatusFiled, true, false},
		{"AF-10003", shop, model.AIStandard, model.AutoFileConfident, model.StatusFiled, false, true},
		{"AF-10007", anna.Tenant, model.AIStandard, model.AutoFileConfident, stranger, false, true},
		{"AF-10006", shop, model.AIStandard, model.AutoFileConfident, model.StatusInbox, false, false},
		{"AF-10004", ben.Tenant, model.AINone, model.AutoFileConfident, model.StatusInbox, false, true},
		{"AF-10005", child, model.AINone, model.AutoFileAlways, model.StatusFiled, false, false},
	} {
		what := fmt.Sprintf("%s %s, %s, %s", w.Kind, tt.mark, tt.policy, tt.auto)
		tag := s.Tag(tt.owner, "Drucker "+tt.mark)
		c := Channel(t, s.Server, dbtest.Person{Tenant: tt.owner}, w.Kind, w.Config(tt.mark), w.Password)
		s.Exec(`update channels set ai_policy = $2, auto_file = $3, default_tag_ids = array[$4::uuid] where id = $1`, c.ID, string(tt.policy), string(tt.auto), tag)
		if tt.shared {
			if status, code := s.As(anna).JSON("POST", "/shares", map[string]any{"subject": "channel", "subjectId": c.ID, "targetTenantId": parents, "permission": "read"}, nil); status/100 != 2 {
				t.Fatalf("share the channel: %d %s", status, code)
			}
		}
		xml := bytes.ReplaceAll(sample.XML(sample.FacturX), []byte(sampleNumber), []byte(tt.mark))
		if tt.clear {
			xml = dueDate.ReplaceAll(xml, nil)
		}
		pdf, err := sample.PDF(t.Context(), "factur-x.xml", xml)
		if err != nil {
			t.Fatal(err)
		}
		for try := range 3 {
			w.Deliver(Delivery{Channel: Reload(t, s.Server, c.ID), Try: try, Mark: tt.mark, PDF: pdf})
			s.WaitForJobs()

			got := dbtest.Get[string](s.Env, `select coalesce(string_agg(concat_ws(' ', d.tenant_id, d.status, d.ai_policy, d.source_kind, d.mime, d.processing_step, d.processing_error,
				(select string_agg(concat_ws(' ', tag_id, state, source), ',') from document_tags where document_id = d.id and source = 'channel')), '; '), '')
				from documents d where channel_id = $1`, c.ID)
			want := fmt.Sprintf("%s %s %s %s application/pdf %s confirmed channel", tt.owner, tt.want, tt.policy, w.Source, tag)
			if got != want {
				t.Errorf("%s, delivery %d:\n got %s\nwant %s", what, try, got, want)
			}
		}
		if text := dbtest.Get[string](s.Env, `select coalesce(string_agg(p.text, ' '), '') from pages p join documents d on d.id = p.document_id where d.channel_id = $1`, c.ID); !strings.Contains(text, tt.mark) {
			t.Errorf("%s: the text %.80q does not have the number", what, text)
		}
		if saw := s.AI.Saw(tt.mark); saw != (tt.policy == model.AIStandard) {
			t.Errorf("%s: the AI saw it: %v", what, saw)
		}
		id := dbtest.Get[model.ID](s.Env, `select id from documents where channel_id = $1 limit 1`, c.ID)
		for who, may := range map[dbtest.Person]bool{anna: tt.owner != ben.Tenant, ben: tt.owner == ben.Tenant || tt.shared} {
			if status, _ := s.As(who).JSON("GET", "/documents/"+string(id), nil, nil); (status == http.StatusOK) != may {
				t.Errorf("%s: %s reads it: %d, want %v", what, who.Email, status, may)
			}
		}
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from documents`); n != 7 {
		t.Errorf("%s: %d documents, want 7", w.Kind, n)
	}
}
