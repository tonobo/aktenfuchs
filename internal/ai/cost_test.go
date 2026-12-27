package ai_test

import (
	"net/http"
	"testing"

	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
)

func TestTheFirstCap(t *testing.T) {
	t.Parallel()
	w := setup(t)
	admin := w.User("Chef")
	w.Exec(`update users set is_admin = true where id = $1`, admin.ID)
	w.Exec(`delete from ai_settings`)
	w.Exec(`insert into ai_settings default values`) // as it is after the migration
	limits := func(method string, in any) (c model.AICosts) {
		t.Helper()
		if status, code := w.As(admin).JSON(method, "/admin/ai", in, &c); status != http.StatusOK {
			t.Fatal(status, code)
		}
		return c
	}
	if c := limits("GET", nil); c.TotalCap == nil || *c.TotalCap != 50 || c.TotalCapChosen || c.UserCap != nil {
		t.Errorf("at the start: %+v", c)
	}
	if c := limits("PATCH", map[string]any{"userCap": 5}); c.TotalCapChosen {
		t.Error("another rule counts as the choice of a cap")
	}
	if c := limits("PATCH", map[string]any{"totalCap": nil}); c.TotalCap != nil || !c.TotalCapChosen {
		t.Errorf("without a cap: %+v", c)
	}
}

// Whoever has not signed in for long is allowed, but it does not count.
func TestTheAdminSeesALapsedPermission(t *testing.T) {
	t.Parallel()
	w := setup(t)
	w.Exec(`update users set is_admin = true, ai_until = now() + interval '1 day' where id = $1`, w.ben.ID)
	w.Exec(`update users set ai_until = now() - interval '1 day' where id = $1`, w.anna.ID)
	var costs model.AICosts
	if status, code := w.As(w.ben).JSON("GET", "/admin/ai", nil, &costs); status != http.StatusOK {
		t.Fatal(status, code)
	}
	for _, p := range costs.Items {
		if p.UserID != nil && (!p.Allowed || p.Lapsed != (*p.UserID == w.anna.ID)) {
			t.Errorf("%+v", p)
		}
	}
	if n := dbtest.Get[int](w.Env, `select count(*) from ai_settings`); n != 1 || len(costs.Items) < 2 {
		t.Error("nobody is listed")
	}
}
