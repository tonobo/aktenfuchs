package modules_test

import (
	"net/http"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

// While the database is away no route says that something is wrong with the
// request: a client gives a file up after some answers of 500.
func TestRoutesWithoutDatabase(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}, Requests: 1_000_000})
	anna := s.As(s.User("Anna"))
	s.Exec(`update pg_database set datallowconn = false where datname = current_database()`)
	s.Exec(`select pg_terminate_backend(pid) from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`)
	asked := 0
	for _, r := range s.App.Routes() {
		method, path, _ := strings.Cut(r.Pattern, " ")
		path = strings.NewReplacer("{id}", string(model.NewID()), "{user}", string(model.NewID()), "{link}", string(model.NewID()), "{actionId}", string(model.NewID()), "{n}", "1", "{kind}", "file", "{key}", "x").Replace(path)
		resp := anna.Raw(method, path, nil, nil)
		_ = resp.Body.Close()
		asked++
		if resp.StatusCode == http.StatusInternalServerError || !r.Public && !r.Token && resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("%s: %d", r.Pattern, resp.StatusCode)
		}
	}
	if asked < 100 {
		t.Error("asked only", asked)
	}
}
