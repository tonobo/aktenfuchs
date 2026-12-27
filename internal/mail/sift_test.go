package mail

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/emersion/go-imap/v2"

	"aktenfuchs/internal/dbtest"
)

func TestSenders(t *testing.T) {
	t.Parallel()
	x := startList(t)
	ai := &judgeAI{say: func(p string) (string, error) {
		if strings.Contains(p, "Zwischenbescheid") {
			return "document", nil
		}
		return "nothing", nil
	}, kind: func(p string) string {
		switch {
		case strings.Contains(p, "amt@"):
			return "mixed"
		case strings.Contains(p, "einmal@"):
			return "private"
		case strings.Contains(p, "wirr@"):
			return "whatever"
		}
		return "mass"
	}}
	x.App.Services.SetAI(ai)
	n := 0
	add := func(from, subject string) {
		n++
		x.add(t, regexp.MustCompile(`(?m)^From: .*$`).ReplaceAllString(plain(fmt.Sprint(n), subject, "Hallo"), "From: "+from+"\r"), time.Now())
	}
	for i := range 40 {
		add("Netz <netz@example.org>", fmt.Sprint("Neues ", i))
	}
	add("Amt <amt@example.org>", "Zwischenbescheid")
	add("Amt <amt@example.org>", "Hinweis")
	add("Amt <amt@example.org>", "Hinweis")
	add("Amt <amt@example.org>\r\nList-Unsubscribe: <mailto:x@example.org>", "Unser Rundbrief")
	add("Liste <liste@example.org>\r\nList-Id: <l.example.org>", "Beitrag 7")
	add("Einmal <einmal@example.org>", "Nur einer")
	for range 3 {
		add("Wirr <wirr@example.org>", "Gruss")
	}
	add("Ich <"+mailLogin+">", "Meine Antwort")
	x.Exec(`update channels set judging_since = now() where id = $1`, x.c.ID)
	x.all(t)
	if len(ai.sifted) != 0 {
		t.Fatalf("senders went to the AI without permission: %q", ai.sifted)
	}
	x.Exec(`update channels set sifting_since = now() where id = $1`, x.c.ID)
	x.all(t)
	if len(ai.sifted) != 4 {
		t.Errorf("%d senders were asked about: %q", len(ai.sifted), ai.sifted)
	}
	for _, p := range ai.sifted {
		if strings.Contains(p, "netz@") && strings.Count(p, "Neues") != siftSubjects || strings.Contains(p, mailLogin) || strings.Contains(p, "Rundbrief") || strings.Contains(p, "liste@") {
			t.Errorf("asked: %s", p)
		}
	}
	if got := x.choices(); got["Zwischenbescheid"] != "take unclear" || got["Hinweis"] != "leave unclear" || got["Gruss"] != "leave unclear" || got["Nur einer"] != "leave nothing" || got["Neues 3"] != "leave nothing" || got["Unser Rundbrief"] != "leave nothing" || got["Meine Antwort"] != "leave nothing" {
		t.Error(got)
	}
	if len(ai.prompts) != 6 {
		t.Errorf("%d mails were judged", len(ai.prompts))
	}

	// Later mails of a known sender need no further question about them.
	add("Amt <amt@example.org>", "Noch ein Hinweis")
	add("Netz <netz@example.org>", "Neues 99")
	x.all(t)
	if got := x.choices(); len(ai.sifted) != 4 || got["Noch ein Hinweis"] != "leave unclear" || got["Neues 99"] != "leave nothing" {
		t.Errorf("%d, %v", len(ai.sifted), got)
	}

	// One permission ends with the other.
	x.Exec(`update channels set ai_policy = 'none' where id = $1`, x.c.ID)
	if dbtest.Get[bool](x.Env, `select sifting_since is not null from channels where id = $1`, x.c.ID) {
		t.Error("the permission stays")
	}
}

func TestPace(t *testing.T) {
	t.Parallel()
	if got := listsEvery(100); got != 750*time.Millisecond {
		t.Errorf("every %s", got)
	}
	p := pace{burst: 3}
	began := time.Now()
	for range 8 {
		if err := p.wait(t.Context(), 20*time.Millisecond); err != nil {
			t.Fatal(err)
		}
	}
	if took := time.Since(began); took < 90*time.Millisecond || took > time.Second {
		t.Errorf("8 took %s", took)
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if p.wait(ctx, time.Millisecond) == nil {
		t.Error("waits although it is over")
	}
}

// A server that refuses all heads for the sake of one mail makes no newsletter
// a personal mail.
func TestRefusedHeads(t *testing.T) {
	t.Parallel()
	x := startList(t)
	ai := &judgeAI{say: func(string) (string, error) { return "nothing", nil }, kind: func(string) string { return "mixed" }}
	x.App.Services.SetAI(ai)
	for i := range 9 {
		x.add(t, strings.Replace(plain(fmt.Sprint("n", i), "Neues", "Hallo"), "From: ", "List-Id: <l.example.org>\r\nFrom: ", 1), time.Now())
	}
	x.add(t, plain("p", "Gruss", "Hallo"), time.Now())
	x.all(t)
	bad := imap.UID(dbtest.Get[int64](x.Env, `select min(uid) from mailbox_mails where channel_id = $1`, x.c.ID))
	x.refuse(func(o *imap.FetchOptions, uids imap.NumSet) error {
		if set, ok := uids.(imap.UIDSet); ok && set.Contains(bad) && len(o.BodySection) > 0 {
			return &imap.Error{Type: imap.StatusResponseTypeNo, Text: "broken"}
		}
		return nil
	})
	x.Exec(`update channels set judging_since = now(), sifting_since = now() where id = $1`, x.c.ID)
	x.all(t)
	if n := dbtest.Get[int](x.Env, `select count(*) from mailbox_mails where channel_id = $1 and bulk`, x.c.ID); n != 9 {
		t.Errorf("%d of 9 are from a list", n)
	}
	if len(ai.prompts) != 1 {
		t.Errorf("%d mails were judged", len(ai.prompts))
	}
}
