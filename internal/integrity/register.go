// Package integrity checks stored files at night: whether their content still
// has the checksum it was stored with, whether files belong to nothing, and
// whether documents lack something that is derived from their original.
package integrity

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/export/files"
)

const (
	every = 24 * time.Hour
	// A night's share per person or business. With a few thousand documents
	// every file is read about once a month.
	nightFiles = 500
	nightBytes = 2 << 30

	usage = `Usage: aktenfuchs check [flags]

Reads all stored files and compares them with their checksums, and looks for
files that belong to nothing and documents without their derived files. It
changes nothing without --repair or --repair-from. The exit code is 1 if there
is a problem left.

Flags:
`
)

// Register adds the module to the application.
func Register(a *app.App) error {
	c := &checker{app: a}
	a.Jobs.Every("integrity", every, c.night)
	a.Command(app.Command{Name: "check", Short: "check the integrity of all stored files", Run: func(ctx context.Context, env app.Env, args []string) error {
		return (&checker{app: env.App}).command(ctx, os.Stdout, os.Stderr, args)
	}})
	return nil
}

func (c *checker) night(ctx context.Context) error {
	start := time.Now()
	r, err := c.all(ctx, options{files: nightFiles, bytes: nightBytes, sweep: true})
	if err != nil {
		return err // the time of the last run stays, which raises an alert
	}
	for _, check := range []string{checkHash, checkOrphan, checkMissing} {
		c.app.Metrics.IntegrityErrors.WithLabelValues(check).Set(float64(r.counts[check]))
	}
	c.app.Metrics.IntegrityLastRun.SetToCurrentTime()
	for _, p := range r.problems {
		c.app.Log.ErrorContext(ctx, "integrity: "+p.text, "check", p.check)
	}
	c.app.Log.InfoContext(ctx, "integrity checked", "files", r.files, "bytes", r.bytes, "deleted_orphans", r.swept, "problems", len(r.problems), "took", time.Since(start))
	return nil
}

func (c *checker) command(ctx context.Context, out, errOut io.Writer, args []string) error {
	f := flag.NewFlagSet("check", flag.ContinueOnError)
	f.SetOutput(errOut)
	f.Usage = func() {
		_, _ = fmt.Fprint(errOut, usage)
		f.PrintDefaults()
	}
	sample := f.Int("sample", 0, "read only this many files of each person or business, those first that were not checked for longest")
	repair := f.Bool("repair", false, "make missing thumbnails, PDFs and search data again from the originals")
	var from []*files.Archive
	defer func() {
		for _, a := range from {
			a.Close()
		}
	}()
	f.Func("repair-from", "take the content of damaged files, originals included, from this `export` (directory, ZIP or tar file); can be given several times", func(name string) error {
		a, err := files.OpenArchive(name)
		if err == nil {
			from = append(from, a)
		}
		return err
	})
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 || *sample < 0 {
		return errors.New("wrong arguments, see --help")
	}
	r, err := c.all(ctx, options{files: *sample, repair: *repair, repairFrom: from})
	for _, text := range r.restored {
		_, _ = fmt.Fprintf(out, "repaired: %s\n", text)
	}
	for _, p := range r.problems {
		_, _ = fmt.Fprintf(out, "%s: %s\n", p.check, p.text)
	}
	_, _ = fmt.Fprintf(out, "%d files read, %d MB: %d damaged, %d without a document, %d documents incomplete\n",
		r.files, r.bytes/1e6, r.counts[checkHash], r.counts[checkOrphan], r.counts[checkMissing])
	if r.repaired > 0 {
		_, _ = fmt.Fprintf(out, "%d documents are processed again in the background; run the check again later\n", r.repaired)
	}
	if err != nil {
		return err
	}
	if n := len(r.problems); n > 0 {
		return fmt.Errorf("%d problems found", n)
	}
	return nil
}
