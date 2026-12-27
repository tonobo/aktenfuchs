// Command aktenfuchs-backup reads a backup of aktenfuchs on any computer: Linux,
// macOS or Windows, without a server, a database or anything else.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	_ "time/tzdata"

	"aktenfuchs/internal/backup/cli"
)

const usage = `Usage: aktenfuchs-backup <command> [flags]

Commands:
  list      list the snapshots of a backup, or the documents of one
  verify    check that nothing is missing or changed
  extract   write the documents to a folder or a ZIP file
  check     look at age and locks, for a timer; needs no recovery key
  key       make a recovery key here, so that the server never sees it
  version   print the version

Each command has more flags, see "aktenfuchs-backup extract --help". Without any
command the program asks for everything and extracts the newest snapshot.
`

// version is set by the build.
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	c := cli.Std()
	err := run(ctx, c, os.Args[1:])
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		fmt.Fprintln(os.Stderr, "aktenfuchs-backup:", err)
	}
	if len(os.Args) == 1 && c.Terminal { // the window may close at the end
		_, _ = c.Ask("Press Enter to end", false)
	}
	if err != nil && !errors.Is(err, flag.ErrHelp) {
		os.Exit(1) //nolint:gocritic // stop is of no use any more
	}
}

func run(ctx context.Context, c *cli.Console, args []string) error {
	name := "extract"
	if len(args) > 0 {
		name, args = args[0], args[1:]
	} else if !c.Terminal {
		name = "help"
	}
	switch name {
	case "help", "-h", "--help":
		_, err := io.WriteString(c.Out, usage)
		return err
	case "version":
		_, err := fmt.Fprintln(c.Out, version)
		return err
	}
	fn, ok := cli.Commands[name]
	if name == "key" {
		fn, ok = cli.NewKey, true
	}
	if !ok {
		return fmt.Errorf("unknown command %q, see \"aktenfuchs-backup help\"", name)
	}
	return fn(ctx, c, &cli.Source{}, args)
}
