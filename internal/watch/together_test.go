package watch

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/channels/feed/feedtest"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/model"
)

// With the real modules behind it.
func TestTogether(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	s := feedtest.Start(t, nil, func(c *config.Config) { c.WatchRoot = root })
	x := &watchTest{Server: s.Server, t: t, root: root, at: time.Now()}
	s.Together(t, feedtest.Way{Kind: model.ChannelWatch, Source: model.SourceWatch,
		Config: func(mark string) feed.Config {
			if err := os.Mkdir(filepath.Join(root, mark), 0o755); err != nil {
				t.Fatal(err)
			}
			return feed.Config{Path: mark}
		},
		Deliver: func(d feedtest.Delivery) {
			x.dir, x.c, x.w = filepath.Join(root, d.Mark), d.Channel, x.watcher()
			x.write(fmt.Sprintf("%s-%d.pdf", d.Mark, d.Try/2), string(d.PDF))
			if err := x.poll(settle); err != nil {
				t.Error(err)
			}
			if left := x.names("."); len(left) != 0 {
				t.Errorf("left: %v", left)
			}
		}})
}
