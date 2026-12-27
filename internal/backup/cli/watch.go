package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"time"

	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/target"
)

const (
	checkAge  = 36 * time.Hour
	checkLock = 28 // days; the shortest lock that a server may use leaves 29
)

// Check looks at a backup without a recovery key. It is for a timer on a machine
// that the server cannot reach: whoever takes over a server can also keep its own
// alarms quiet.
func Check(ctx context.Context, c *Console, s *Source, args []string) error {
	age, days := checkAge, checkLock
	if err := Parse("check", "Looks whether the newest snapshot is young enough, whether everything that it wants to\nkeep is there, and reads until when all of that is locked. It needs an access key that\ncan read, but no recovery key. If something is wrong, it ends with status 1.\nRun it every day on another machine than the server.", c, s, args, func(f *flag.FlagSet) {
		f.DurationVar(&age, "max-age", age, "how old the newest snapshot may be")
		f.IntVar(&days, "min-lock-days", days, "for how many more `days` everything must be locked")
	}); err != nil {
		return err
	}
	t, err := s.Target(ctx, c)
	if err != nil {
		return err
	}
	if s.Dir != "" {
		return errors.New("a local copy has no locks; use verify for it")
	}
	w, err := reader.Watch(ctx, t)
	if errors.Is(err, reader.ErrNoBackup) {
		return err
	}
	if err != nil {
		return fmt.Errorf("the backup cannot be checked: %s", target.Explain(err))
	}
	now := time.Now()
	if s.Now != nil {
		now = s.Now()
	}
	bad := w.Problems
	// The time at which the store got it. What a manifest says is up to whoever
	// has the keys of the server.
	if old := now.Sub(w.Newest.StoredAt); old > age {
		bad = append(bad, fmt.Sprintf("the newest snapshot was stored %s ago", old.Round(time.Hour)))
	}
	left := w.Locked.Sub(now)
	switch {
	case w.Locked.IsZero():
		bad = append(bad, w.Shortest+" has no lock")
	case left < time.Duration(days)*24*time.Hour:
		bad = append(bad, fmt.Sprintf("%s is locked for only %.1f more days", w.Shortest, left.Hours()/24))
	}
	for _, p := range bad {
		_, _ = fmt.Fprintf(c.Out, "PROBLEM: %s\n", p)
	}
	_, _ = fmt.Fprintf(c.Out, "newest snapshot %s, stored %s; %d snapshots, %d objects; shortest lock ends %s\n", w.Newest.ID, w.Newest.StoredAt.Local().Format(timeLayout),
		w.Snapshots, w.Objects, lockText(w.Locked))
	return found(bad)
}

func lockText(at time.Time) string {
	if at.IsZero() {
		return "now"
	}
	return at.Local().Format(timeLayout)
}

// NewKey makes a recovery key on this computer. The server gets only its public
// half, so it never sees what opens the backups.
func NewKey(_ context.Context, c *Console, _ *Source, args []string) error {
	if err := Parse("key", "Makes a recovery key on this computer and shows it once. After you have typed it in\nagain, it shows the public half for \"aktenfuchs backup setup --public-keys\". Run it once\nfor each key. It connects to nothing and stores nothing.", c, nil, args, nil); err != nil {
		return err
	}
	r := keys.NewRecovery()
	p, err := r.Public()
	if err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.Out, "This recovery key is shown only now. It opens all documents of everybody on the server.\nWrite or print it and keep it in a safe place.\n\n  %s\n\n", r.Text())
	for try := 1; ; try++ {
		text, err := c.Ask("Type or paste it again from where you have kept it", true)
		if err != nil {
			return err
		}
		again, err := keys.ParseRecovery(text)
		if err == nil && again == r {
			break
		}
		if err == nil {
			err = errors.New("this is another key")
		}
		if !c.Terminal || try == 5 {
			return err
		}
		c.Say("%v", err)
	}
	_, _ = fmt.Fprintf(c.Out, "Right. The key has the id %s. This is its public half, one line and no secret:\n\n%s\n\nNow clear this terminal and what it keeps.\n", p.ID(), p.Text())
	return nil
}
