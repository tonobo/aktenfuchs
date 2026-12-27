package modules_test

import (
	"slices"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

// After a restore people hear of what is off only if they have it.
func TestWhatARestoreSwitchedOff(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}})
	anna, ben := s.User("Anna"), s.User("Ben")
	firm := s.Tenant("business", "Firma")
	s.Member(firm, anna.ID, "admin", "active")
	s.Member(firm, ben.ID, "editor", "active")
	off := func(p dbtest.Person) []string { return apptest.Get[model.Me](s.As(p), "/me").RestoredOff }

	s.Exec(`insert into webhooks (tenant_id, url, secret, enabled) values ($1, 'https://example.org/hook', '\x00', false)`, firm)
	s.Exec(`insert into integrations (tenant_id, kind, config) values ($1, 'firefly', '{"enabled": false}')`, anna.Tenant)
	s.Exec(`insert into api_tokens (user_id, name, token_hash, off) values ($1, 'x', 'a', true), ($2, 'x', 'b', false)`, anna.ID, ben.ID)
	s.Exec(`insert into calendar_tokens (user_id, token_hash, secret, off) values ($1, 'a', '\x00', false), ($2, 'b', '\x00', true)`, anna.ID, ben.ID)
	if got := off(anna); len(got) != 0 {
		t.Errorf("without a restore: %v", got)
	}
	s.Exec(`insert into restore_state (snapshot, restored_at) values ('20260503T101112Z-0a', now() + interval '1 second')`)
	if got := off(anna); !slices.Equal(got, []string{"tokens", "webhooks", "firefly"}) {
		t.Errorf("Anna: %v", got)
	}
	if got := off(ben); !slices.Equal(got, []string{"calendar"}) { // the webhook is a matter of the admins of the firm
		t.Errorf("Ben: %v", got)
	}
}
