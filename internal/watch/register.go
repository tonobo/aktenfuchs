// Package watch takes files from watch folders. It looks at them again and
// again instead of waiting for messages from the system, because network shares
// send none.
package watch

import (
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/model"
)

const (
	pollInterval = 10 * time.Second
	pollMaxPause = 10 * time.Minute
	pollParallel = 2
)

// Register adds the module to the application.
func Register(a *app.App) error {
	w := newWatcher(a)
	a.Background(app.RoleIngest, "watch folders", feed.Poller{
		App: a, Kinds: []string{string(model.ChannelWatch)},
		Interval: pollInterval, MaxPause: pollMaxPause, Parallel: pollParallel, Poll: w.poll,
	}.Run)
	return nil
}
