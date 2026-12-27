package demo

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/fakeai"
	"aktenfuchs/migrations"
)

const (
	marker      = "aktenfuchs demo" // comment on databases that may be dropped
	streamPause = 25 * time.Millisecond
	dropTimeout = 5 * time.Second
)

var databaseName = regexp.MustCompile(`^[a-z][a-z0-9_]{0,40}$`)

// Info is what --info writes when the demo is ready, for tests.
type Info struct {
	URL      string  `json:"url"`
	AI       string  `json:"ai"` // the fake provider, see fakeai.Server
	SMTP     string  `json:"smtp"`
	Password string  `json:"password"` // of every login
	Logins   []Login `json:"logins"`
}

// Login is a person who can sign in.
type Login struct {
	Name  string `json:"name"`
	Email string `json:"email"`
}

func run(ctx context.Context, env app.Env, args []string) error {
	f := flag.NewFlagSet("demo", flag.ContinueOnError)
	database := f.String("database", "aktenfuchs_demo", "database to create; an old demo of this name is dropped")
	info := f.String("info", "", "write addresses and logins to this file when everything is ready")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !databaseName.MatchString(*database) {
		return errors.New("--database: only lower-case letters, digits and _")
	}
	return start(ctx, env, *database, func(i Info) error {
		if *info != "" {
			if err := writeInfo(*info, i); err != nil {
				return err
			}
		}
		return announce(os.Stdout, i)
	})
}

// start serves the demo until ctx ends. ready is called once all documents
// are in place.
func start(ctx context.Context, env app.Env, database string, ready func(Info) error) (err error) {
	super := env.Config.DatabaseURL
	if super == "" {
		return errors.New("AKTENFUCHS_DATABASE_URL must name a superuser of a Postgres server, because the demo makes its own roles and database")
	}
	dir, err := os.MkdirTemp(env.Config.TempDir, "aktenfuchs-demo-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(dir)) }()
	watched, exports, temp := filepath.Join(dir, "watch"), filepath.Join(dir, "exports"), filepath.Join(dir, "tmp")
	for _, d := range []string{filepath.Join(watched, watchFolder), exports, temp} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}

	if err := drop(ctx, super, database); err != nil {
		return err
	}
	made, err := db.Provision(ctx, super, database, migrations.Files, db.ProvisionOptions{
		Owner: database + "_owner", Login: database + "_login", Password: rand.Text(),
	})
	if err != nil {
		return fmt.Errorf("demo database: %w", err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), dropTimeout)
		defer cancel()
		_ = drop(ctx, super, database) // the server may be gone already
	}()
	if err := mark(ctx, super, database); err != nil {
		return err
	}

	fake, err := fakeai.Start("127.0.0.1:0", fakeai.Options{Pause: streamPause, TempDir: temp})
	if err != nil {
		return err
	}
	defer fake.Close()
	smtp, err := freeAddress()
	if err != nil {
		return err
	}

	cfg := *env.Config
	fake.Configure(&cfg)
	cfg.DatabaseURL, cfg.MigrateDatabaseURL = made.DSN, made.MigrateDSN
	cfg.SecretKey = make([]byte, 32)
	_, _ = rand.Read(cfg.SecretKey)
	cfg.Demo, cfg.LocalLogin, cfg.OIDCIssuer = true, true, ""
	cfg.AdminEmail, cfg.AdminPassword = "", ""
	cfg.TempDir, cfg.WatchRoot, cfg.ExportDir = temp, watched, exports
	cfg.MetricsListen = "off"
	cfg.AIRequestsMin = 6000
	cfg.SMTPListen, cfg.SMTPTLSListen, cfg.SMTPDomain = smtp, "", "post.winterfeld.example"
	cfg.SMTPPublic = "starttls://post.winterfeld.example:587" // shown in the settings, nobody can reach it

	a, err := env.New(ctx, &cfg)
	if err != nil {
		return err
	}
	defer a.Close()

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	defer wg.Wait()
	return a.Serve(ctx, []app.Role{app.RoleWeb, app.RoleWorker, app.RoleIngest}, func(addr net.Addr) {
		wg.Go(func() {
			a.Log.Info("the family is moving in, this takes a moment")
			s := &seeder{app: a, fake: fake, base: "http://" + reachable(addr), today: time.Now()}
			err := s.run(ctx)
			if err == nil {
				err = ready(Info{URL: cfg.BaseURL, AI: fake.URL, SMTP: smtp, Password: password, Logins: logins})
			}
			if err != nil && ctx.Err() == nil {
				cancel(fmt.Errorf("demo data: %w", err))
			}
		})
	})
}

// reachable turns the address of a listener into one to connect to.
func reachable(a net.Addr) string {
	host, port, err := net.SplitHostPort(a.String())
	if ip := net.ParseIP(host); err == nil && ip.IsUnspecified() {
		return net.JoinHostPort("127.0.0.1", port)
	}
	return a.String()
}

func freeAddress() (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	return l.Addr().String(), l.Close()
}

func onServer(ctx context.Context, dsn string, fn func(c *pgx.Conn) error) error {
	c, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to the database server: %w", err)
	}
	return errors.Join(fn(c), c.Close(ctx))
}

// drop removes the database of an earlier demo, and only that.
func drop(ctx context.Context, dsn, name string) error {
	return onServer(ctx, dsn, func(c *pgx.Conn) error {
		var comment string
		err := c.QueryRow(ctx, `select coalesce(shobj_description(oid, 'pg_database'), '') from pg_database where datname = $1`, name).Scan(&comment)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if comment != marker {
			return fmt.Errorf("there is a database %q that was not made by the demo; choose another name with --database", name)
		}
		_, err = c.Exec(ctx, fmt.Sprintf(`drop database if exists %s with (force)`, pgx.Identifier{name}.Sanitize()))
		return err
	})
}

func mark(ctx context.Context, dsn, name string) error {
	return onServer(ctx, dsn, func(c *pgx.Conn) error {
		_, err := c.Exec(ctx, fmt.Sprintf(`comment on database %s is '%s'`, pgx.Identifier{name}.Sanitize(), marker))
		return err
	})
}

// writeInfo makes the file appear complete.
func writeInfo(path string, i Info) error {
	b, err := json.MarshalIndent(i, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(path+".new", b, 0o600); err != nil {
		return err
	}
	return os.Rename(path+".new", path)
}

func announce(w io.Writer, i Info) error {
	var b strings.Builder
	line := strings.Repeat("-", 64)
	fmt.Fprintf(&b, "\n%s\n  aktenfuchs demo with an invented family\n\n  Open      %s\n", line, i.URL)
	for _, l := range i.Logins {
		fmt.Fprintf(&b, "  Sign in   %-28s %s\n", l.Email, l.Name)
	}
	fmt.Fprintf(&b, "  Password  %s\n\n  Nothing leaves this machine, and nothing is kept.\n%s\n\n", i.Password, line)
	_, err := io.WriteString(w, b.String())
	return err
}
