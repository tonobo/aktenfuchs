package backup

import (
	"context"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/backup/cli"
)

// Register adds the module to the application.
func Register(a *app.App) error {
	s := newService(a)
	a.Jobs.Every("backup", tickEvery, s.tick)
	s.routes(a)
	a.Command(app.Command{Name: "backup", Short: "encrypted backups that nobody can delete (setup, key, run, list, verify, restore, extract)", NoConfig: true,
		Run: func(ctx context.Context, env app.Env, args []string) error {
			return command(ctx, env, cli.Std(), args)
		}})
	return nil
}
