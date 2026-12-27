// Package app wires the core together and is what modules plug into.
//
// A module has func Register(a *app.App) error. Register only connects things:
// routes, job handlers, services, commands. It must not touch the database or
// the network and must work with an incomplete configuration, because it also
// runs for commands such as "demo" that bring their own.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"time"

	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

// Roles a process can have.
const (
	RoleWeb    Role = "web"    // HTTP
	RoleWorker Role = "worker" // jobs
	RoleIngest Role = "ingest" // mail, watch folders
)

const housekeeping = 10 * time.Minute

// Version is set by the build: -ldflags "-X aktenfuchs/internal/app.Version=...".
var Version = "dev"

// Role is a part of the work, see "serve --roles".
type Role string

// App is the running application.
type App struct {
	Config   *config.Config
	DB       *db.DB
	Blobs    blob.Store
	Jobs     *jobs.Runner
	Events   *events.Hub
	Metrics  *metrics.Metrics
	Auth     *auth.Auth
	Mux      *http.ServeMux // use Handle, not this
	inner    *http.ServeMux // the same routes for Call
	Log      *slog.Logger
	Services Services

	commands   map[string]Command
	background []background
	errs       []error
	routes     []Route

	crossOrigin []string // routes that pages of other sites may call

	users, programs, anonymous *httpx.Limiter
	tokens                     *tokenDoor
	bodyTimeout                time.Duration
}

// Env is what a command gets to work with.
type Env struct {
	App    *App
	Config *config.Config
	// New makes another App with all modules from a different configuration.
	// The demo uses it after it has created its database.
	New func(ctx context.Context, cfg *config.Config) (*App, error)
}

// Command is a subcommand of the binary.
type Command struct {
	Name  string
	Short string // one line for the help
	// NoConfig lets the command run without a valid configuration.
	NoConfig bool
	Run      func(ctx context.Context, env Env, args []string) error
}

// Options change how the core works. The zero value is right outside tests.
type Options struct {
	Jobs jobs.Options
	Auth []auth.Option
	// Requests is how many a person may make at once, 0 for the usual number.
	// Tests that try every route need more.
	Requests int
}

type background struct {
	role Role
	name string
	fn   func(ctx context.Context) error
}

// New builds the core without connecting to anything. Modules are added with
// Register, see package modules. Call Close at the end.
func New(ctx context.Context, cfg *config.Config, log *slog.Logger, o Options) (*App, error) {
	d, err := db.Open(ctx, cfg.DatabaseURL, cfg.DatabaseMaxConns)
	if err != nil {
		return nil, err
	}
	m := metrics.New(d, metrics.Options{Version: Version, TempDir: cfg.TempDir, Users: cfg.MetricsUsers})
	if o.Jobs.Workers == 0 {
		o.Jobs.Workers = cfg.JobWorkers
	}
	perSecond, burst := userPerSecond, userBurst
	if o.Requests > 0 {
		perSecond, burst = o.Requests, o.Requests
	}
	a := &App{
		Config:   cfg,
		DB:       d,
		Blobs:    blob.New(d, cfg.TempDir),
		Jobs:     jobs.NewRunner(d, log, m, o.Jobs),
		Events:   events.NewHub(d, log, m),
		Metrics:  m,
		Auth:     auth.New(d, cfg, log, m, o.Auth...),
		Mux:      http.NewServeMux(),
		inner:    http.NewServeMux(),
		Log:      log,
		commands: map[string]Command{},

		users:       httpx.NewLimiter(perSecond, burst),
		programs:    httpx.NewLimiter(programPerSecond, programBurst),
		tokens:      newTokenDoor(),
		bodyTimeout: bodyTimeout,
		anonymous:   httpx.NewLimiter(anonymousPerSecond, anonymousBurst),
	}
	a.registerCore()
	a.Jobs.Every("core.cleanup", housekeeping, a.Cleanup)
	return a, a.Err()
}

// Cleanup removes what is no longer needed and tells people who have to sign in
// again. It runs regularly by itself.
func (a *App) Cleanup(ctx context.Context) error {
	return errors.Join(a.Events.Cleanup(ctx), a.Auth.Cleanup(ctx), a.Jobs.Cleanup(ctx), a.remindToSignIn(ctx))
}

// Close ends all database connections.
func (a *App) Close() {
	a.Metrics.Close()
	a.DB.Close()
}

// Err returns the mistakes made while registering, such as a route that exists
// twice.
func (a *App) Err() error { return errors.Join(a.errs...) }

// Command adds a subcommand.
func (a *App) Command(c Command) {
	if _, dup := a.commands[c.Name]; dup {
		a.errs = append(a.errs, fmt.Errorf("command %q exists twice", c.Name))
		return
	}
	a.commands[c.Name] = c
}

// Commands returns the subcommands of all modules by name.
func (a *App) Commands() map[string]Command { return a.commands }

// Background runs fn for as long as the process has the role. fn must return
// when ctx ends. If it returns an error earlier, it is started again after a
// pause. It runs in every process with the role; use Jobs.Every for work that
// must happen once. ctx has no actor.
func (a *App) Background(role Role, name string, fn func(ctx context.Context) error) {
	a.background = append(a.background, background{role, name, fn})
}

// EachTenant runs fn for every real tenant, acting for it. An error does not
// stop the others.
func (a *App) EachTenant(ctx context.Context, fn func(ctx context.Context, tenant model.ID) error) error {
	ids, err := a.DB.TenantIDs(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if err := fn(tenancy.With(ctx, tenancy.TenantActor(id)), id); err != nil {
			errs = append(errs, fmt.Errorf("tenant %s: %w", id, err))
		}
	}
	return errors.Join(errs...)
}
