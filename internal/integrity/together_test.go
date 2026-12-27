package integrity

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/documents"
	"aktenfuchs/internal/ingest"
	"aktenfuchs/internal/model"
)

// What package ingest really makes is complete, and --repair brings back what
// was lost.
func TestTogether(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Jobs: true, Modules: []func(*app.App) error{Register, documents.Register, ingest.Register}})
	anna := s.User("Anna")
	h := &home{Server: s, c: &checker{app: s.App}, anna: anna.Tenant}
	var picture bytes.Buffer
	if err := png.Encode(&picture, image.NewGray(image.Rect(0, 0, 300, 400))); err != nil {
		t.Fatal(err)
	}
	res, err := s.App.Services.Ingestor().Ingest(s.AsTenant(anna.Tenant), model.IngestRequest{Tenant: anna.Tenant,
		Files: []model.IngestFile{{Name: "a.png", Data: &picture}, {Name: "b.txt", Data: strings.NewReader("Nur Text")},
			{Name: "c.eml", Data: strings.NewReader("From: a@example.org\r\nSubject: Hi\r\nContent-Type: text/plain\r\n\r\nHello there\r\n")}},
		Preset: &model.Preset{Pages: []string{"known text"}, Filed: true}})
	if err != nil || len(res.Items) != 3 || res.Items[0].Error+res.Items[1].Error+res.Items[2].Error != "" {
		t.Fatalf("%+v, %v", res, err)
	}
	s.WaitForJobs()
	age := func() {
		s.Exec(`update documents set added_at = now() - interval '2 days', updated_at = now() - interval '2 days'`)
	}
	age()
	if out, err := h.check(t); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	s.Exec(`delete from document_files where role in ('thumbnail', 'rendered')`)
	s.Exec(`delete from chunks`)
	if out, err := h.check(t, "--repair"); err == nil || !strings.Contains(out, "3 documents are processed again") {
		t.Errorf("%v\n%s", err, out)
	}
	s.WaitForJobs()
	age()
	if out, err := h.check(t); err != nil {
		t.Errorf("after the repair: %v\n%s", err, out)
	}
	if n := dbtest.Get[int](s.Env, `select count(*) from document_files where role in ('thumbnail', 'rendered')`); n != 2 {
		t.Errorf("%d derived files", n)
	}
}
