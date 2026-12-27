package modules_test

import (
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/modules"
)

// All modules fit together: no route, job or command exists twice, and
// registering needs no configuration.
func TestAllModulesRegister(t *testing.T) {
	t.Parallel()
	s := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}})
	for _, name := range []string{"export", "import-paperless", "check", "demo"} {
		if _, ok := s.App.Commands()[name]; !ok {
			t.Errorf("command %s is missing", name)
		}
	}
	a, err := modules.New(t.Context(), &config.Config{}, s.App.Log, app.Options{})
	if err != nil {
		t.Fatalf("without configuration: %v", err)
	}
	a.Close()
}
