package paperless

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/model"
)

const usage = `Usage:
  aktenfuchs import-paperless --write-mapping mapping.json <export>
  aktenfuchs import-paperless --mapping mapping.json --dry-run <export>
  aktenfuchs import-paperless --mapping mapping.json <export>

<export> is a directory or zip file made by the document_exporter of
paperless-ngx. The first call writes a mapping file to fill in: who owns the
documents, what becomes of groups and tags, what must stay without AI. The
import can be stopped and started again, and repeated for new documents.

Flags:
`

type cli struct {
	out, err io.Writer
	sleep    func(context.Context, time.Duration) error
}

func sleep(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

func (c *cli) run(ctx context.Context, env app.Env, args []string) error {
	f := flag.NewFlagSet("import-paperless", flag.ContinueOnError)
	f.SetOutput(c.err)
	f.Usage = func() {
		_, _ = fmt.Fprint(c.err, usage)
		f.PrintDefaults()
	}
	mappingFile := f.String("mapping", "", "the mapping file")
	template := f.String("write-mapping", "", "write a mapping file for this export to fill in, and stop")
	dryRun := f.Bool("dry-run", false, "read and check everything, change nothing")
	limit := f.Int("limit", 0, "stop after this many documents, to try it out")
	rate := f.Int("rate", 200, "at most this many MB per minute, 0 for no limit")
	zone := f.String("time-zone", "Europe/Berlin", "time zone of paperless, for --write-mapping")
	if err := f.Parse(args); err != nil {
		return err
	}
	switch {
	case f.NArg() != 1:
		f.Usage()
		return errors.New("name one export")
	case (*mappingFile == "") == (*template == ""):
		return errors.New("use either --write-mapping or --mapping")
	case *limit < 0 || *rate < 0:
		return errors.New("--limit and --rate cannot be negative")
	}
	var m *mapping
	if *mappingFile != "" {
		var err error
		if m, err = readMapping(*mappingFile); err != nil {
			return err
		}
	}

	files, done, err := openExport(f.Arg(0))
	if err != nil {
		return err
	}
	defer done()
	s, err := readSource(files)
	if err != nil {
		return err
	}
	tenants, err := loadTenants(ctx, env.App)
	if err != nil {
		return err
	}
	if m == nil {
		return c.writeTemplate(*template, s, tenants, *zone)
	}
	im := &importer{app: env.App, source: s, mapping: m, tenants: tenants, plan: newPlan(s, m, tenants), out: c.err, dryRun: *dryRun, limit: *limit, rate: int64(*rate) * 1e6, sleep: c.sleep, now: time.Now}
	im.overview(c.out)
	if len(im.plan.blocking) > 0 && !*dryRun {
		return errors.New("nothing was imported: solve the open points in the mapping first")
	}
	err = im.run(ctx)
	im.results(c.out) // also if it stopped: the next run does not mention these documents again
	if ctx.Err() != nil {
		return errors.New("stopped; start the same command again to go on")
	}
	if err != nil {
		return err
	}
	failed := 0
	for _, list := range listsFailed {
		failed += len(im.report.lists[list])
	}
	if failed > 0 {
		return fmt.Errorf("%d documents are not imported, the report says why", failed)
	}
	if len(im.plan.blocking) > 0 {
		return errors.New("the mapping has open points")
	}
	return nil
}

func (c *cli) writeTemplate(name string, s *source, tenants []tenant, zone string) error {
	f, err := os.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // never over one that is filled in
	if err != nil {
		return err
	}
	if err := errors.Join(writeTemplate(f, s, tenants, zone), f.Close()); err != nil {
		return err
	}
	_, _ = fmt.Fprintf(c.out, "%d documents. Fill in %s, then check it with --mapping %s --dry-run\n", len(s.documents), name, name)
	return nil
}

func loadTenants(ctx context.Context, a *app.App) (list []tenant, err error) {
	err = a.DB.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, name, kind from tenants order by name, id`)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (t tenant, err error) {
			err = row.Scan(&t.id, &t.name, &t.kind)
			return t, err
		})
		return err
	})
	return list, err
}

// overview tells what the mapping says, before anything happens.
func (im *importer) overview(w io.Writer) {
	s, p := im.source, im.plan
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	say("Export of paperless-ngx %s: %d documents, %d in the trash and %d older versions left out", or(s.version, "(unknown version)"), len(s.documents), s.trashed, s.versions)
	if p.skipped > 0 {
		say("%d documents stay behind, as the mapping says", p.skipped)
	}
	print := func(title string, list []string) {
		if len(list) > 0 {
			say("\n%s:\n  %s", title, strings.Join(list, "\n  "))
		}
	}
	print("Open points, they must be solved before the import", p.blocking)
	print("Please check", p.warnings)
}

func (im *importer) results(w io.Writer) {
	say := func(format string, args ...any) { _, _ = fmt.Fprintf(w, format+"\n", args...) }
	r := im.report
	title := "Imported"
	if im.dryRun {
		title = "This would be imported"
	}
	say("\n%s (%d MB):", title, r.bytes/1e6)
	for _, id := range slices.SortedFunc(maps.Keys(r.perTenant), func(a, b model.ID) int { return strings.Compare(r.names[a], r.names[b]) }) {
		t := r.perTenant[id]
		say("  %s: %d documents, %d of them without AI, %d to the inbox, %d shared; %d imported before", r.names[id], t.documents, t.none, t.inbox, t.shared, t.before)
	}
	if r.left > 0 {
		say("  %d documents are left for the next run, because of --limit", r.left)
	}
	var visible []string
	for id, tags := range im.shared {
		for tag, with := range tags {
			if slices.ContainsFunc(slices.Collect(maps.Keys(im.used[id])), func(name string) bool { return strings.EqualFold(name, tag) }) {
				names := make([]string, len(with))
				for i, t := range with {
					names[i] = t.name
				}
				visible = append(visible, fmt.Sprintf("%s: %s → %s", r.names[id], tag, strings.Join(names, ", ")))
			}
		}
	}
	if slices.Sort(visible); len(visible) > 0 {
		say("\nThese tags are shared, so their documents are visible to others, too:\n  %s", strings.Join(visible, "\n  "))
	}
	dropped := map[string]bool{}
	p := planner{source: im.source, m: im.mapping}
	for _, t := range im.source.tags {
		if p.tagName(t) == "" || matchAny(im.mapping.MailTags, t.Name) {
			dropped[t.Name] = true
		}
	}
	if len(dropped) > 0 {
		say("\nTags left behind: %s", strings.Join(slices.Sorted(maps.Keys(dropped)), ", "))
	}
	for _, list := range listOrder {
		if ids := r.lists[list]; len(ids) > 0 {
			say("\n%s (%d):\n  %s", list, len(ids), numbers(ids))
		}
	}
	for _, remark := range slices.Sorted(maps.Keys(r.remarks)) {
		say("\n%s (%d):\n  %s", remark, len(r.remarks[remark]), numbers(r.remarks[remark]))
	}
	if r.linked+r.unlinked > 0 {
		say("\n%d links between documents made, %d not possible: the other one is missing or belongs to somebody else", r.linked, r.unlinked)
	}
}

// numbers lists ids of paperless, ten in a line.
func numbers(ids []int) string {
	var b strings.Builder
	for i, id := range ids {
		if i > 0 && i%10 == 0 {
			b.WriteString("\n  ")
		} else if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprint(&b, id)
	}
	return b.String()
}
