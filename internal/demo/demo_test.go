package demo_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/cookiejar"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/demo"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

type person struct {
	*http.Client
	t   *testing.T
	url string
}

func signIn(t *testing.T, url, email, password string) person {
	jar, _ := cookiejar.New(nil)
	p := person{&http.Client{Jar: jar, Timeout: time.Minute}, t, url}
	resp, err := p.Post(url+"/api/v1/auth/local", "application/json", strings.NewReader(`{"email":"`+email+`","password":"`+password+`"}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("login of %s: %s", email, resp.Status)
	}
	return p
}

func get[T any](p person, path string) (v T) {
	p.t.Helper()
	resp, err := p.Get(p.url + "/api/v1" + path)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		p.t.Fatalf("GET %s: %s %s", path, resp.Status, b)
	}
	if err := json.Unmarshal(b, &v); err != nil {
		p.t.Fatalf("GET %s: %v", path, err)
	}
	return v
}

func (p person) documents(query string) map[string]model.Document {
	out := map[string]model.Document{}
	for _, d := range get[model.Page[model.Document]](p, "/documents?limit=200&"+query).Items {
		out[d.Title] = d
	}
	return out
}

// TestDemo starts the whole demo as a user would and looks at what is there.
func TestDemo(t *testing.T) {
	t.Parallel()
	super := os.Getenv("AKTENFUCHS_TEST_DSN")
	if super == "" {
		super = "postgres://postgres:dev@127.0.0.1:55432/postgres?sslmode=disable"
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := l.Addr().String()
	_ = l.Close()
	cfg, _ := config.Load(func(k string) string {
		return map[string]string{
			"AKTENFUCHS_DATABASE_URL": super, "AKTENFUCHS_DATABASE_MAX_CONNS": "4",
			"AKTENFUCHS_LISTEN": address, "AKTENFUCHS_BASE_URL": "http://" + address, "AKTENFUCHS_TEMP_DIR": t.TempDir(),
		}[k]
	})
	log := t.Output()
	newApp := func(ctx context.Context, cfg *config.Config) (*app.App, error) {
		return modules.New(ctx, cfg, newLog(log), app.Options{})
	}
	a, err := newApp(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	file := filepath.Join(t.TempDir(), "info.json")
	ctx, stop := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- a.Commands()["demo"].Run(ctx, app.Env{App: a, Config: cfg, New: newApp}, []string{"--database", "aktenfuchs_demo_test", "--info", file})
	}()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Errorf("the demo ends with %v", err)
		}
	}()
	var info demo.Info
	for end := time.Now().Add(3 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if b, err := os.ReadFile(file); err == nil {
			if err := json.Unmarshal(b, &info); err != nil {
				t.Fatal(err)
			}
			break
		}
		select {
		case err := <-done:
			done <- nil
			t.Fatalf("the demo stopped: %v", err)
		default:
		}
		if time.Now().After(end) {
			t.Fatal("the demo does not get ready")
		}
	}

	mara, jannis := signIn(t, info.URL, info.Logins[0].Email, info.Password), signIn(t, info.URL, info.Logins[1].Email, info.Password)
	filed, inbox := mara.documents("status=filed"), mara.documents("status=inbox")
	all := map[string]model.Document{}
	for _, m := range []map[string]model.Document{filed, inbox, mara.documents("status=trashed"), jannis.documents("status=filed"), jannis.documents("status=inbox")} {
		for title, d := range m {
			all[title] = d
			if d.Processing != nil {
				t.Errorf("%q hangs in %+v", title, *d.Processing)
			}
		}
	}
	titles := func(m map[string]model.Document) (out []string) {
		for title, d := range m {
			out = append(out, title+" ["+d.TenantName+"]")
		}
		slices.Sort(out)
		return out
	}
	t.Logf("filed:\n  %s\ninbox:\n  %s", strings.Join(titles(filed), "\n  "), strings.Join(titles(inbox), "\n  "))

	count := func(what string, want int, ok func(d model.Document) bool) {
		t.Helper()
		n := 0
		for _, d := range all {
			if ok(d) {
				n++
			}
		}
		if n < want {
			t.Errorf("%s: %d documents, want %d", what, n, want)
		}
	}
	count("without AI", 1, func(d model.Document) bool { return d.AIPolicy == model.AINone })
	count("e-invoices", 2, func(d model.Document) bool { return d.HasEInvoice })
	count("photo", 1, func(d model.Document) bool { return d.MIME == "image/jpeg" })
	count("Office", 1, func(d model.Document) bool { return strings.Contains(d.MIME, "officedocument") })
	count("by mail", 2, func(d model.Document) bool { return d.Source.Kind == model.SourceSMTP })
	count("missing attachment", 1, func(d model.Document) bool { return d.MissingAttachment })
	count("scan folder", 1, func(d model.Document) bool { return d.Source.Kind == model.SourceWatch })
	count("in English", 1, func(d model.Document) bool { return d.Lang != nil && *d.Lang == "en" })
	count("with a sender", 25, func(d model.Document) bool { return d.Correspondent != nil })

	for title, d := range inbox {
		if d.TenantName == "Mara Winterfeld" && d.Correspondent == nil {
			t.Errorf("%q in the inbox has no sender", title)
		}
	}
	other := jannis.documents("status=filed")
	for title, want := range map[string]bool{"Mietvertrag Lindenhof 7": true, "Zeugnis Klasse 3, Lotte": true, "Betreuungsvertrag Emil": true, "Reparatur Thermostatventil": true,
		"Laborbefund Praxis Quittenbaum": false, "Ton und Glasuren": false, "Waschmaschine Aquilo 8": false} {
		if _, sees := other[title]; sees != want {
			t.Errorf("Jannis sees %q: %v, want %v", title, sees, want)
		}
	}
	if h := get[model.Page[model.Handover]](mara, "/handovers"); len(h.Items) != 1 {
		t.Errorf("handovers: %+v", h.Items)
	}

	today := time.Now().Format(time.DateOnly)
	kinds := map[model.DeadlineKind]int{}
	for _, d := range get[model.Page[model.Deadline]](mara, "/deadlines").Items {
		if string(d.Date) >= today {
			kinds[d.Kind]++
		}
	}
	if kinds[model.DeadlineDue] < 2 || kinds[model.DeadlineCancelBy] < 1 || kinds[model.DeadlineWarranty] < 1 {
		t.Errorf("deadlines ahead: %v", kinds)
	}

	chats := get[model.Page[model.Chat]](mara, "/chats")
	for _, c := range chats.Items {
		messages := get[model.ChatDetail](mara, "/chats/"+string(c.ID)).Messages
		last := messages[len(messages)-1]
		if len(last.Citations) == 0 || last.Error != "" {
			t.Errorf("chat %q: answer without a source: %+v", c.Title, last)
		}
		if strings.Contains(messages[0].Content, "Kraftwerk") && (last.Citations[0].Page == nil || *last.Citations[0].Page != 2) {
			t.Errorf("the notice period is on page 2: %+v", last.Citations[0])
		}
		t.Logf("%s\n%s", messages[0].Content, last.Content)
	}
	if len(chats.Items) != 2 {
		t.Errorf("%d chats", len(chats.Items))
	}

	resp, err := http.Get(info.AI + "/_fake/requests")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var seen []fakeai.Request
	if err := json.NewDecoder(resp.Body).Decode(&seen); err != nil {
		t.Fatal(err)
	}
	saw := func(word string) bool {
		return slices.ContainsFunc(seen, func(r fakeai.Request) bool {
			return strings.Contains(r.Text, word) || strings.Contains(string(r.Body), word)
		})
	}
	if !saw("Turbinenstra") {
		t.Error("the AI has not seen the contract, so the next check proves nothing")
	}
	if saw(demo.SecretWord) {
		t.Error("the AI has seen the document without AI")
	}
}

func newLog(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelWarn}))
}
