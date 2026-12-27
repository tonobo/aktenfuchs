package backup

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/cli"
	"aktenfuchs/internal/backup/target"
	"aktenfuchs/internal/config"
	"aktenfuchs/migrations"
)

const (
	usage = `Usage: aktenfuchs backup <command> [flags]

On the server:
  setup         make recovery keys and add a target
  status        show keys, targets and what is wrong
  run           make a snapshot now
  key add       add recovery keys
  key confirm   type a recovery key in again; two are needed before anything runs
  key remove    make later backups unreadable for a key
  proof         enter the code that "verify" shows, as proof that a key works
  resume        end the pause after a restore
  end           there shall be no backups any more: ends the alarm without a target

Anywhere, with a recovery key (also as aktenfuchs-backup, for Windows and macOS):
  list          list the snapshots or their documents
  verify        read a snapshot and check that nothing is missing or changed
  extract       write the documents to a folder or a ZIP file
  check         look at age and locks, without a recovery key, from another machine

For a new server:
  restore       fill an empty database

After you restored the database in another way, before the server starts:
  restored      switch off what may have been ended since, and list who has access

Each command has flags, see "aktenfuchs backup setup --help". Keys are asked for
or read from files; there is no flag for a key itself.
`
	secretKeyFile = "aktenfuchs-secret-key.txt"

	afterRestore = "Mail and reminders rest until \"aktenfuchs backup resume\". Do that when the old server does not run any\n" +
		"more. Everybody has to log in again. Tokens, calendar addresses, webhooks and Firefly III are off until their\n" +
		"owners switch them on again in the settings; connected apps and messages on devices have to be set up again.\n" +
		"Open handovers are withdrawn; whoever still wants one offers the document again."
)

// commandLine is the backup command. Everything it needs can be replaced in tests.
type commandLine struct {
	*cli.Console
	env app.Env
	s   *service
}

func command(ctx context.Context, env app.Env, c *cli.Console, args []string) error {
	return (&commandLine{c, env, newService(env.App)}).run(ctx, args)
}

func (c *commandLine) run(ctx context.Context, args []string) error {
	name := "help"
	if len(args) > 0 {
		name, args = args[0], args[1:]
	}
	if name == "key" {
		if len(args) == 0 {
			return errors.New("want: backup key add, confirm or remove")
		}
		name, args = "key "+args[0], args[1:]
	}
	if fn, ok := cli.Commands[name]; ok {
		return fn(ctx, c.Console, &cli.Source{Default: c.ownTarget}, args)
	}
	switch name {
	case "help", "-h", "--help":
		_, err := fmt.Fprint(c.Out, usage)
		return err
	case "restore":
		return c.restore(ctx, args)
	case "restored":
		return c.restored(ctx, args)
	}
	fn, ok := map[string]func(context.Context, []string) error{"setup": c.setup, "status": c.status, "run": c.runNow, "key add": c.keyAdd,
		"key confirm": c.keyConfirm, "key remove": c.keyRemove, "proof": c.proof, "resume": c.resume, "end": c.end}[name]
	if !ok {
		return fmt.Errorf("unknown command %q, see \"aktenfuchs backup help\"", name)
	}
	return fn(ctx, args)
}

// server makes sure that there is a complete configuration. Reading a backup
// and restoring work without one.
func (c *commandLine) server() error {
	if c.env.App.Config != c.env.Config {
		_, err := config.Load(os.Getenv)
		return fmt.Errorf("this command needs the settings of the server:\n%w", err)
	}
	return nil
}

func (c *commandLine) flags(name, text string, args []string, more func(*flag.FlagSet)) error {
	if err := cli.Parse("aktenfuchs backup "+name, text, c.Console, nil, args, more); err != nil {
		return err
	}
	return c.server()
}

// target finds a target by its name, or the only one.
func (c *commandLine) target(ctx context.Context, name string) (Target, error) {
	list, err := c.s.targets(ctx)
	if err != nil {
		return Target{}, err
	}
	var names []string
	for _, t := range list {
		if name != "" && (strings.EqualFold(t.Name, name) || string(t.ID) == name) || name == "" && len(list) == 1 {
			return t, nil
		}
		names = append(names, t.Name)
	}
	switch {
	case len(list) == 0:
		return Target{}, errors.New("there is no target yet, see \"aktenfuchs backup setup\"")
	case name == "":
		return Target{}, fmt.Errorf("choose a target with --target: %s", strings.Join(names, ", "))
	}
	return Target{}, fmt.Errorf("there is no target %q, only: %s", name, strings.Join(names, ", "))
}

func (c *commandLine) ownTarget(ctx context.Context, name string) (target.Target, error) {
	if err := c.server(); err != nil {
		return nil, fmt.Errorf("say where the backup is, with --dir, --place-file or --endpoint and --bucket, see --help; or %w", err)
	}
	t, err := c.target(ctx, name)
	if err != nil {
		return nil, err
	}
	return c.s.open(ctx, t)
}

func (c *commandLine) print(format string, args ...any) {
	_, _ = fmt.Fprintf(c.Out, format+"\n", args...)
}

func (c *commandLine) setup(ctx context.Context, args []string) error {
	in := defaults()
	var accessFile, names string
	var year int
	var public bool
	if err := c.flags("setup", "Makes recovery keys, if there are none, and adds a target: a bucket with Object Lock.\nIt asks for what is missing. The bucket must exist.", args, func(f *flag.FlagSet) {
		f.StringVar(&in.Name, "name", "", "`name` of the target (default: the name of the bucket)")
		f.StringVar(&in.Place.Endpoint, "endpoint", "", "`address` of the object store, such as https://s3.example.org")
		f.StringVar(&in.Place.Region, "region", "", "region of the object store")
		f.StringVar(&in.Place.Bucket, "bucket", "", "name of the bucket")
		f.StringVar(&in.Place.Prefix, "prefix", "", "folder in the bucket; every setup makes its own folder in it")
		f.BoolVar(&in.Place.VirtualHost, "virtual-host", false, "the bucket is part of the host name")
		f.BoolVar(&in.Place.Private, "private", false, "the target may be in a private network and without TLS")
		f.StringVar(&accessFile, "access-key-file", "", "read the access key from a `file`: id and secret, each on a line")
		f.StringVar(&names, "key-names", "Recovery key 1,Recovery key 2", "names of the recovery keys, with commas")
		publicFlag(f, &public)
		f.BoolVar(&in.AllowUnlocked, "allow-unlocked", false, "use the target although it does not protect what is stored there")
		f.IntVar(&in.LockDays, "lock-days", in.LockDays, "nobody can delete an object for so many days")
		f.IntVar(&year, "year-lock-days", 0, "the same for yearly archives (default: like --lock-days)")
		f.IntVar(&in.KeepDaily, "keep-daily", in.KeepDaily, "days with a snapshot")
		f.IntVar(&in.KeepWeekly, "keep-weekly", in.KeepWeekly, "weeks with a snapshot")
		f.IntVar(&in.KeepMonthly, "keep-monthly", in.KeepMonthly, "months with a snapshot; one of every year stays for good")
		f.IntVar(&in.Hour, "hour", in.Hour, "hour of the day in the time zone of the server")
		f.IntVar(&in.CleanupDays, "cleanup-days", 0, "set the rule of the bucket that deletes hidden versions after so many `days`, at least 30 (default: leave the rules alone)")
	}); err != nil {
		return err
	}
	if year != 0 {
		in.YearLockDays = &year
	}
	have, err := c.s.recoveryKeys(ctx)
	if err != nil {
		return err
	}
	if len(have) == 0 {
		if err := c.makeKeys(ctx, addition{names: strings.Split(names, ",")}, public); err != nil {
			return err
		}
	} else if !ready(have) {
		c.Say("Not enough recovery keys were typed in again; do that with \"aktenfuchs backup key confirm\".")
	}
	for _, q := range []struct {
		question string
		value    *string
	}{{"Address of the object store, such as https://s3.example.org", &in.Place.Endpoint}, {"Region", &in.Place.Region}, {"Bucket", &in.Place.Bucket}} {
		if *q.value == "" {
			if *q.value, err = c.Ask(q.question, false); err != nil {
				return err
			}
		}
	}
	if in.Name == "" {
		in.Name = in.Place.Bucket
	}
	if in.AccessKeyID, in.SecretAccessKey, err = cli.AccessKey(c.Console, accessFile); err != nil {
		return err
	}
	c.Say("Trying what the target protects ...")
	t, err := c.s.addTarget(ctx, in)
	if err != nil {
		return explained(err)
	}
	c.showTest(t)
	if !t.usable() {
		return errors.New("the target is stored, but no backup is made: it does not protect what is stored there. Create a bucket with Object Lock, or use --allow-unlocked")
	}
	c.print("Write this down next to the recovery keys: %s, region %s, bucket %s, folder %s, and an access key that can read.", t.Place.Endpoint, t.Place.Region, t.Place.Bucket, t.Place.Prefix)
	c.print("Target %q is ready, folder %s. The first snapshot starts within a minute if a worker is running, or now with \"aktenfuchs backup run\".", t.Name, t.Place.Prefix)
	return nil
}

// explained names the fields of an error for people without a form.
func explained(err error) error {
	if err == nil {
		return nil
	}
	return errors.New(explain(err))
}

func (c *commandLine) showTest(t Target) {
	texts := map[string]string{target.FindStore: "store and read", target.FindLock: "lock", target.FindDelete: "refuse to delete", target.FindShorten: "refuse a shorter lock",
		target.FindWeaken: "refuse a weaker lock", target.FindOverwrite: "keep the old version when it is overwritten", target.FindHide: "keep it when it is deleted without a version",
		target.FindParts: "the same for a large file", target.FindExtend: "make a lock longer"}
	for _, f := range t.Test.Findings {
		mark := "yes"
		if !f.OK {
			mark = "NO "
		}
		c.print("  %s  %s  %s", mark, texts[f.What], f.Detail)
	}
	if t.protected() {
		c.print("Nobody can delete what is stored there before its lock ends. The test runs again tomorrow, because new buckets can behave differently at first.")
	}
	c.warnOfKey(t)
}

// warnOfKey says what the access key of the server can do.
func (c *commandLine) warnOfKey(t Target) {
	if t.Test != nil && t.Test.Deletes {
		c.print("  The access key of the server can delete versions. So only the time of a lock protects: what has no lock, or one that has ended, can be deleted at once. See docs/backup.md.")
	}
}

func publicFlag(f *flag.FlagSet, public *bool) {
	f.BoolVar(public, "public-keys", false, "ask for the public halves of keys made with \"aktenfuchs-backup key\", so that this server never sees a recovery key")
}

// makeKeys shows new keys once and lets somebody type them in again. With public
// it asks for the public halves of keys that were made elsewhere.
func (c *commandLine) makeKeys(ctx context.Context, in addition, public bool) error {
	if public {
		for _, n := range in.names {
			text, err := c.Ask("Public half of "+strings.TrimSpace(n), false)
			if err != nil {
				return err
			}
			in.public = append(in.public, text)
		}
	}
	made, err := c.s.addKeys(ctx, in)
	if err != nil {
		return explained(err)
	}
	if public {
		for _, k := range made {
			c.print("%s has the id %s. Compare it with what \"aktenfuchs-backup key\" has shown.", k.Name, k.ID)
		}
		return nil
	}
	c.Say("These keys are made on this server, so whoever controls it now can see them. To avoid that, make them on another computer with \"aktenfuchs-backup key\" and use --public-keys.")
	c.print("\nThese recovery keys are shown only now. Any one of them opens the backups, and without\none nobody can, whatever else is left. Write or print them, keep them in different\nplaces, and not only in a password manager that runs on the same server.\n")
	for _, k := range made {
		c.print("%s (%s)\n  %s\n", k.Name, k.ID, k.Text)
	}
	c.Say("Type or paste each key again from where you have kept it.")
	for _, k := range made {
		if err := c.confirm(ctx, k.ID, k.Name, ""); err != nil {
			return fmt.Errorf("%s was not confirmed; do that with \"aktenfuchs backup key confirm\": %w", k.Name, err)
		}
	}
	c.print("Clear this terminal and what it keeps, so that the keys are only where you want them.")
	return nil
}

func (c *commandLine) confirm(ctx context.Context, id, name, file string) error {
	for try := 1; ; try++ {
		text, err := c.Secret(name, file)
		if err != nil {
			return err
		}
		if err = explained(c.s.confirmKey(ctx, id, text)); err == nil || file != "" || try == 5 {
			return err
		}
		c.Say("%v", err)
	}
}

func (c *commandLine) keyAdd(ctx context.Context, args []string) error {
	var names, file string
	var public, fromNow bool
	if err := c.flags("key add", "Adds recovery keys. An existing one opens the older backups for them.", args, func(f *flag.FlagSet) {
		publicFlag(f, &public)
		f.BoolVar(&fromNow, "from-now-on", false, "ask for no existing key: the new ones do not open older backups, and the next backup sends everything again")
		f.StringVar(&names, "names", "", "`names` of the new keys, with commas")
		f.StringVar(&file, "recovery-key-file", "", "read an existing recovery key from a `file` instead of asking")
	}); err != nil {
		return err
	}
	have, err := c.s.recoveryKeys(ctx)
	if err != nil {
		return err
	}
	if names == "" {
		if names, err = c.Ask("Names of the new keys, with commas", false); err != nil {
			return err
		}
	}
	existing := ""
	if len(have) > 0 && !fromNow {
		if existing, err = c.Secret("An existing recovery key", file); err != nil {
			return err
		}
	}
	return c.makeKeys(ctx, addition{names: strings.Split(names, ","), existing: existing, fromNow: fromNow}, public)
}

// key finds a recovery key by name or id.
func (c *commandLine) key(ctx context.Context, name string) (RecoveryKey, error) {
	list, err := c.s.recoveryKeys(ctx)
	if err != nil {
		return RecoveryKey{}, err
	}
	var names []string
	for _, k := range list {
		if strings.EqualFold(k.Name, name) || k.ID == name {
			return k, nil
		}
		names = append(names, k.Name)
	}
	return RecoveryKey{}, fmt.Errorf("choose a recovery key with --name: %s", strings.Join(names, ", "))
}

func (c *commandLine) keyConfirm(ctx context.Context, args []string) error {
	var name, file string
	if err := c.flags("key confirm", "Checks a recovery key that you have kept, and notes that you have it.", args, func(f *flag.FlagSet) {
		f.StringVar(&name, "name", "", "`name` of the key")
		f.StringVar(&file, "recovery-key-file", "", "read the key from a `file` instead of asking")
	}); err != nil {
		return err
	}
	k, err := c.key(ctx, name)
	if err != nil {
		return err
	}
	if err := c.confirm(ctx, k.ID, k.Name, file); err != nil {
		return err
	}
	c.print("%s is right.", k.Name)
	return nil
}

func (c *commandLine) keyRemove(ctx context.Context, args []string) error {
	var name string
	if err := c.flags("key remove", "Makes a new key pair, so that a lost recovery key does not open later backups. It still\nopens those from before until they are gone.", args, func(f *flag.FlagSet) {
		f.StringVar(&name, "name", "", "`name` of the key")
	}); err != nil {
		return err
	}
	k, err := c.key(ctx, name)
	if err != nil {
		return err
	}
	if err := c.s.removeKey(ctx, k.ID); err != nil {
		return explained(err)
	}
	c.print("%s does not open backups from now on. The next one sends everything again.", k.Name)
	return nil
}

func (c *commandLine) runNow(ctx context.Context, args []string) error {
	var name string
	if err := c.flags("run", "Makes a snapshot now, looks after the old ones and checks the target.", args, func(f *flag.FlagSet) {
		f.StringVar(&name, "target", "", "`name` of the target (default: all)")
	}); err != nil {
		return err
	}
	list, err := c.s.targets(ctx)
	if err != nil {
		return err
	}
	if name != "" || len(list) == 0 {
		t, err := c.target(ctx, name)
		if err != nil {
			return err
		}
		list = []Target{t}
	}
	var errs []error
	for _, t := range list {
		err := c.s.backup(ctx, t, func(msg string, args ...any) { c.Say("%s: %s %v", t.Name, msg, args) })
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %s", t.Name, explain(err)))
		}
		if t, err = c.s.target(ctx, t.ID); err != nil {
			return err
		}
		for _, p := range t.Problems {
			errs = append(errs, fmt.Errorf("%s: %s", t.Name, p.Detail))
		}
	}
	return errors.Join(errs...)
}

func (c *commandLine) status(ctx context.Context, args []string) error {
	if err := c.flags("status", "Shows keys, targets and what is wrong.", args, nil); err != nil {
		return err
	}
	st, err := c.s.status(ctx)
	if err != nil {
		return err
	}
	if st.Restored != nil && st.Restored.ResumedAt == nil {
		c.print("This database was restored (%s). Mail, webhooks, Firefly III and reminders are paused until \"aktenfuchs backup resume\".\n"+
			"What was ended after %s counts again: members, shares and blocked people.", st.Restored.Snapshot, st.Restored.To.Local().Format(time.DateTime))
	}
	for _, k := range st.Keys {
		state := "never typed in again"
		if k.ConfirmedAt != nil {
			state = "typed in again on " + k.ConfirmedAt.Local().Format(time.DateOnly)
		}
		c.print("Recovery key %s (%s): %s", k.Name, k.ID, state)
	}
	if !st.Ready {
		c.print("No backups are made before two recovery keys were typed in again.")
	}
	bad := false
	for _, t := range st.Targets {
		c.print("Target %s: %d snapshots, %s", t.Name, t.Snapshots, cli.Size(t.Bytes))
		c.print("  at %s, region %s, bucket %s, folder %s", t.Place.Endpoint, t.Place.Region, t.Place.Bucket, t.Place.Prefix)
		if !t.Enabled {
			c.print("  SWITCHED OFF: no snapshots are made")
		}
		switch {
		case !t.Protected:
			c.print("  NOT PROTECTED: the last test could delete or change what is stored there")
		case t.ShortestLock != nil:
			c.print("  locked: nobody can delete what the snapshots need before %s, and every day that moves on", t.ShortestLock.Local().Format(time.DateOnly))
		}
		if t.Test != nil {
			c.warnOfKey(Target{Test: t.Test})
		}
		if t.LastOKAt != nil {
			c.print("  last snapshot %s", t.LastOKAt.Local().Format(time.DateTime))
		}
		if t.LastError != nil {
			bad = true
			c.print("  FAILED: %s", *t.LastError)
		}
		for _, p := range t.Problems {
			bad = true
			c.print("  PROBLEM: %s", p.Detail)
		}
	}
	if len(st.Targets) == 0 {
		c.print("There is no target, so there are no backups. See \"aktenfuchs backup setup\".")
		if st.Expected {
			bad = true
			c.print("There was one before. If that is right, end the alarm with \"aktenfuchs backup end\".")
		}
	}
	if bad {
		return errors.New("something is wrong, see above")
	}
	return nil
}

func (c *commandLine) proof(ctx context.Context, args []string) error {
	if err := c.flags("proof", "Notes that somebody has opened a snapshot with a recovery key. \"verify\" shows the code.", args, nil); err != nil {
		return err
	}
	code, err := c.Ask("Code", false)
	if err != nil {
		return err
	}
	if err := c.s.prove(ctx, code); err != nil {
		return explained(err)
	}
	c.print("Noted: the backup can be opened.")
	return nil
}

func (c *commandLine) resume(ctx context.Context, args []string) error {
	if err := c.flags("resume", "Lets a restored server fetch mail, call webhooks and Firefly III and send reminders again.\nDo it only when the old server does not run any more: both would fetch the same mail.", args, nil); err != nil {
		return err
	}
	if err := c.s.resume(ctx); err != nil {
		return err
	}
	c.print("Everything runs again.")
	return nil
}

func (c *commandLine) end(ctx context.Context, args []string) error {
	if err := c.flags("end", "Says that there shall be no backups any more. Without this a missing target is an alarm.", args, nil); err != nil {
		return err
	}
	if err := c.s.end(ctx); err != nil {
		return explained(err)
	}
	c.print("There are no backups, and that is no alarm any more. What is stored in a bucket stays there.")
	return nil
}

func (c *commandLine) restore(ctx context.Context, args []string) (err error) {
	src := &cli.Source{}
	var snapshot, keyFile string
	if err := cli.Parse("aktenfuchs backup restore", "Fills an empty database with a snapshot. Do this before the server runs for the first\ntime. The database is that of AKTENFUCHS_MIGRATE_DATABASE_URL, the login of the server\nthat of AKTENFUCHS_DATABASE_URL.",
		c.Console, src, args, func(f *flag.FlagSet) {
			f.StringVar(&snapshot, "snapshot", "", "`id` or the start of one (default the newest)")
			f.StringVar(&keyFile, "secret-key-file", secretKeyFile, "new `file` for the old AKTENFUCHS_SECRET_KEY, if this server has another one; - shows it on the terminal")
		}); err != nil {
		return err
	}
	u, err := url.Parse(c.env.Config.DatabaseURL)
	if err != nil || u.User == nil {
		return errors.New("AKTENFUCHS_DATABASE_URL must be a URL with a user name")
	}
	// Before anything is written: a restore without its key would be worth less.
	var f *os.File
	keep := false
	if keyFile != "-" {
		if f, err = os.OpenFile(keyFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); err != nil {
			return fmt.Errorf("the file for the secret key, see --secret-key-file: %w", err)
		}
		defer func() {
			err = errors.Join(err, f.Close())
			if !keep {
				err = errors.Join(err, os.Remove(keyFile))
			}
		}()
	} else if !c.Terminal {
		return errors.New("--secret-key-file - shows the key on a terminal, and there is none")
	}
	snap, _, err := src.Pick(ctx, c.Console, snapshot, true)
	if err != nil {
		return err
	}
	c.Say("Restoring snapshot %s from %s", snap.ID, snap.CreatedAt.Local().Format(time.DateTime))
	res, err := Restore{Snapshot: snap, DSN: c.ownerDSN(), Logins: []string{u.User.Username()}, Migrations: migrations.Files,
		Log: func(msg string, args ...any) { c.Say("%s %v", msg, args) }}.Run(ctx)
	if !res.Done {
		return explained(err)
	}
	// Everything is there now. Whatever fails from here on, nobody can restore a
	// second time, so they need the old key.
	failed := explained(err)
	c.print("%d rows and %d files are restored.", res.Rows, res.Files)
	if res.Damaged > 0 {
		c.print("%d files were damaged already in the old database, see \"aktenfuchs check\".", res.Damaged)
	}
	if !sameKey(res.SecretKey, c.env.Config.SecretKey) {
		where := "the content of " + keyFile
		if f == nil {
			where = res.SecretKey
		} else if _, err := f.WriteString(res.SecretKey + "\n"); err != nil {
			return errors.Join(failed, fmt.Errorf("everything is restored, but the old AKTENFUCHS_SECRET_KEY cannot be written. "+
				"Get it from the snapshot with docs/backup-decrypt, see docs/backup.md: %w", err))
		}
		keep = true
		c.print("Set AKTENFUCHS_SECRET_KEY to %s before you start the server. With another key all stored\npasswords are lost. Do not leave it lying around.", where)
	}
	res.Review.show(c)
	c.print(afterRestore + "\nSet up a backup for this server.")
	return failed
}

// restored is for whoever has used pg_restore or an archive of the database.
func (c *commandLine) restored(ctx context.Context, args []string) error {
	var text string
	if err := cli.Parse("aktenfuchs backup restored", "Run this after you have restored the database from a dump or an archive, and before the\nserver starts. It logs everybody out, switches off tokens, calendar addresses, webhooks\n"+
		"and Firefly III, withdraws open handovers, and pauses mail and reminders until\n\"aktenfuchs backup resume\". The database is that of AKTENFUCHS_MIGRATE_DATABASE_URL.", c.Console, nil, args, func(f *flag.FlagSet) {
		f.StringVar(&text, "to", "", "the `time` that the database is back at, such as 2026-05-31T12:00")
	}); err != nil {
		return err
	}
	to, err := cli.ParseTime("to", text)
	if err != nil {
		return err
	}
	if to.After(time.Now()) {
		return errors.New("--to is in the future")
	}
	r, err := WentBack(ctx, c.ownerDSN(), to)
	if err != nil {
		return err
	}
	r.show(c)
	c.print(afterRestore)
	return nil
}

func (c *commandLine) ownerDSN() string {
	return cmp.Or(c.env.Config.MigrateDatabaseURL, c.env.Config.DatabaseURL)
}

func sameKey(text string, key []byte) bool { return text == base64.StdEncoding.EncodeToString(key) }
