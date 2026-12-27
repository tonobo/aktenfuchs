// Command aktenfuchs is the document archive: server, worker and tools in one
// binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"syscall"
	_ "time/tzdata" // TZ works in images without zone data

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/auth"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/modules"
	"aktenfuchs/internal/scratch"
	"aktenfuchs/migrations"
)

func main() {
	db.LocalZone() // may change time.Local, so before everything else
	limitMemory(os.Getenv, os.ReadFile)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() { <-ctx.Done(); stop() }() // a second signal kills at once
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "aktenfuchs:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	cfg, cfgErr := config.Load(getenv)
	log := newLogger(cfg, stderr)
	slog.SetDefault(log)
	newApp := func(ctx context.Context, cfg *config.Config) (*app.App, error) {
		return modules.New(ctx, cfg, log, app.Options{})
	}

	if cfgErr == nil && len(args) > 0 && args[0] == "serve" {
		dir, done, err := scratch.Open(cfg.TempDir)
		if err != nil {
			return err
		}
		defer done()
		cfg.TempDir = dir
	}

	// An unusable configuration still has to give the list of commands.
	base := cfg
	if cfgErr != nil {
		base = &config.Config{TempDir: cfg.TempDir, BaseURL: "http://localhost"}
	}
	a, err := newApp(ctx, base)
	if err != nil {
		return err
	}
	defer a.Close()
	a.Command(app.Command{Name: "serve", Short: "run the server (--roles web,worker,ingest; --migrate)", Run: serve})
	a.Command(app.Command{Name: "migrate", Short: "bring the database schema up to date", Run: migrate})
	a.Command(app.Command{Name: "relink", Short: "let people in with a new login of the sign-on service (EMAIL or --all)",
		Run: func(ctx context.Context, env app.Env, args []string) error { return relink(ctx, env, args, stdout) }})
	a.Command(app.Command{Name: "user-add", Short: "add a person with an archive of their own (--name, --email)",
		Run: func(ctx context.Context, env app.Env, args []string) error { return userAdd(ctx, env, args, stdout) }})
	a.Command(app.Command{Name: "version", Short: "print the version", NoConfig: true,
		Run: func(context.Context, app.Env, []string) error {
			_, err := fmt.Fprintln(stdout, app.Version)
			return err
		}})

	if len(args) == 0 || slices.Contains([]string{"help", "-h", "--help"}, args[0]) {
		usage(stdout, a.Commands())
		return nil
	}
	cmd, ok := a.Commands()[args[0]]
	if !ok {
		usage(stderr, a.Commands())
		return fmt.Errorf("unknown command %q", args[0])
	}
	// Asking for help needs no configuration; the flags answer before any use.
	help := slices.ContainsFunc(args[1:], func(s string) bool { return s == "-h" || s == "-help" || s == "--help" })
	if cfgErr != nil && !cmd.NoConfig && !help {
		return fmt.Errorf("configuration:\n%w", cfgErr)
	}
	return cmd.Run(ctx, app.Env{App: a, Config: cfg, New: newApp}, args[1:])
}

func usage(w io.Writer, commands map[string]app.Command) {
	_, _ = fmt.Fprintln(w, "Usage: aktenfuchs <command> [flags]\n\nCommands:")
	for _, name := range slices.Sorted(maps.Keys(commands)) {
		_, _ = fmt.Fprintf(w, "  %-18s %s\n", name, commands[name].Short)
	}
	_, _ = fmt.Fprintln(w, "\nSettings are environment variables with the prefix AKTENFUCHS_.")
}

func serve(ctx context.Context, env app.Env, args []string) error {
	f := flag.NewFlagSet("serve", flag.ContinueOnError)
	list := f.String("roles", "web,worker,ingest", "what this process does")
	withMigrate := f.Bool("migrate", false, "migrate the database first")
	if err := f.Parse(args); err != nil {
		return err
	}
	roles, err := app.ParseRoles(*list)
	if err != nil {
		return err
	}
	if *withMigrate {
		if err := migrate(ctx, env, nil); err != nil {
			return err
		}
	}
	return env.App.Serve(ctx, roles, nil)
}

func migrate(ctx context.Context, env app.Env, args []string) error {
	if err := flag.NewFlagSet("migrate", flag.ContinueOnError).Parse(args); err != nil {
		return err
	}
	u, err := url.Parse(env.Config.DatabaseURL)
	if err != nil || u.User == nil {
		return errors.New("AKTENFUCHS_DATABASE_URL must be a URL with a user name")
	}
	applied, err := db.Migrate(ctx, env.Config.MigrateDatabaseURL, migrations.Files, u.User.Username())
	for _, name := range applied {
		env.App.Log.InfoContext(ctx, "applied migration", "name", name)
	}
	return err
}

// relink is for a sign-on service that was set up anew, or a person who was made
// there again: both look like a stranger who has got somebody's address.
func relink(ctx context.Context, env app.Env, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("relink", flag.ContinueOnError)
	f.Usage = func() {
		_, _ = fmt.Fprint(f.Output(), "Usage: aktenfuchs relink EMAIL | --all\n\nThe next person who signs in through the sign-on service with the address of an account gets\n"+
			"this account, also if it had another login there before. Use it after the service was set up\nanew. Make sure first that the addresses there belong to the right people.\n\n")
		f.PrintDefaults()
	}
	all := f.Bool("all", false, "for all accounts")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *all == (f.NArg() == 1) || f.NArg() > 1 || f.Arg(0) == "" && !*all {
		return errors.New("name one email address, or --all")
	}
	if !env.App.Auth.OIDC() {
		return errors.New("no sign-on service is set, see AKTENFUCHS_OIDC_ISSUER")
	}
	n, err := env.App.Auth.Relink(ctx, f.Arg(0))
	if err != nil {
		return err
	}
	if n == 0 {
		return errors.New("no account with this address is linked to the sign-on service, so nothing is in the way")
	}
	_, err = fmt.Fprintf(stdout, "%d accounts take the next login with their address.\n", n)
	return err
}

// userAdd is the same as adding somebody in the settings. They get no password:
// they sign in through the sign-on service, or an administrator sets one.
func userAdd(ctx context.Context, env app.Env, args []string, stdout io.Writer) error {
	f := flag.NewFlagSet("user-add", flag.ContinueOnError)
	name := f.String("name", "", "how the person is called")
	email := f.String("email", "", "the address that the sign-on service knows")
	locale := f.String("locale", "de", "de or en")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 || *name == "" || *email == "" || *locale != "de" && *locale != "en" {
		return errors.New("--name and --email are required, --locale is de or en")
	}
	if _, _, err := env.App.Auth.CreateUser(ctx, auth.NewUser{Name: *name, Email: *email, Locale: *locale}); err != nil {
		return err
	}
	_, err := fmt.Fprintf(stdout, "%s can sign in now.\n", *email)
	return err
}

func newLogger(cfg *config.Config, w io.Writer) *slog.Logger {
	level := slog.LevelInfo
	_ = level.UnmarshalText([]byte(cfg.LogLevel)) // info if it makes no sense
	o := &slog.HandlerOptions{Level: level}
	if cfg.LogFormat == "text" {
		return slog.New(slog.NewTextHandler(w, o))
	}
	return slog.New(slog.NewJSONHandler(w, o))
}
