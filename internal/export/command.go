package export

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

var (
	sizePattern = regexp.MustCompile(`^([0-9]+(?:\.[0-9]+)?)([KMGT]?)B?$`)
	sizeUnits   = map[string]float64{"": 1, "K": 1e3, "M": 1e6, "G": 1e9, "T": 1e12}
)

type cli struct{ out, err io.Writer }

type tenant struct {
	id   model.ID
	name string
}

// tenants finds real tenants by id or name; all of them without ref.
func tenants(ctx context.Context, a *app.App, ref string) (found []tenant, err error) {
	err = a.DB.System(ctx, db.Auth, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, name from tenants where kind <> 'virtual' and ($1 = '' or id::text = lower($1) or lower(name) = lower($1)) order by id`, ref)
		if err != nil {
			return err
		}
		found, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (t tenant, err error) {
			err = row.Scan(&t.id, &t.name)
			return t, err
		})
		return err
	})
	if err != nil || ref == "" {
		return found, err
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("there is no person or business %q", ref)
	case 1:
		return found, nil
	}
	ids := make([]string, len(found))
	for i, t := range found {
		ids[i] = string(t.id)
	}
	return nil, fmt.Errorf("%q is the name of several owners, use the id: %s", ref, strings.Join(ids, ", "))
}

// parseSize reads "4.3G" in units of 1000, as discs are sold.
func parseSize(s string) (int64, error) {
	m := sizePattern.FindStringSubmatch(strings.ToUpper(strings.TrimSpace(s)))
	if m == nil {
		return 0, fmt.Errorf("%q is not a size such as 700M or 4.3G", s)
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, err
	}
	if n *= sizeUnits[m[2]]; n < minVolume || n > 1e15 {
		return 0, fmt.Errorf("a volume must have at least %d bytes", minVolume)
	}
	return int64(n), nil
}

// parseSince reads a day, a time or how long ago.
func parseSince(s string, now time.Time) (time.Time, error) {
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC(), nil
	}
	if days, ok := strings.CutSuffix(s, "d"); ok {
		if n, err := strconv.Atoi(days); err == nil && n > 0 {
			return now.UTC().AddDate(0, 0, -n), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return now.UTC().Add(-d), nil
	}
	return time.Time{}, fmt.Errorf("%q is not a day (2026-01-31), a time (RFC 3339) or a duration (7d, 36h)", s)
}

func (c *cli) flags(name, usage string) *flag.FlagSet {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(c.err)
	f.Usage = func() {
		_, _ = fmt.Fprint(c.err, usage, "\nFlags:\n")
		f.PrintDefaults()
	}
	return f
}

func (c *cli) export(ctx context.Context, env app.Env, args []string) error {
	f := c.flags("export", `Usage: aktenfuchs export --tenant <name or id> --output <directory> [flags]

Writes the documents one person or business owns, with a page that searches them
in any browser. The export is not encrypted.
`)
	ref := f.String("tenant", "", "whose documents: name or id of a person or business")
	all := f.Bool("all", false, "all persons and businesses, each in a directory or file of its own")
	format := f.String("format", formatDir, "dir (plain files), zip, tar or iso")
	iso := f.Bool("iso", false, "short for --format iso")
	output := f.String("output", "", "directory to write to; - writes one ZIP or tar file to standard output")
	size := f.String("volume-size", "", "split into volumes of at most this size, e.g. 700M, 4.3G or 25G (not dir)")
	byYear := f.Bool("by-year", false, "a volume of its own for each year (not dir)")
	since := f.String("since", "", "only what is new or changed since a day (2026-01-31), a time or for a duration (7d)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if *iso {
		*format = formatISO
	}
	r := request{format: *format, byYear: *byYear}
	stdout := *output == "-"
	switch {
	case f.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", f.Arg(0))
	case (*ref == "") == !*all:
		return errors.New("name one owner with --tenant, or use --all")
	case *output == "":
		return errors.New("--output is missing")
	case !slices.Contains([]string{formatDir, formatZIP, formatTar, formatISO}, *format):
		return fmt.Errorf("--format %s: want dir, zip, tar or iso", *format)
	case (*size != "" || *byYear) && *format == formatDir:
		return errors.New("--volume-size and --by-year need --format zip, tar or iso")
	case stdout && (*all || *size != "" || *byYear || *format != formatTar && *format != formatZIP):
		return errors.New("--output - needs --format zip or tar, one --tenant, no --volume-size and no --by-year")
	}
	if *size != "" {
		n, err := parseSize(*size)
		if err != nil {
			return fmt.Errorf("--volume-size: %w", err)
		}
		r.volumeSize = n
	}
	if *since != "" {
		t, err := parseSince(*since, time.Now())
		if err != nil {
			return fmt.Errorf("--since: %w", err)
		}
		r.since = t
	}
	owners, err := tenants(ctx, env.App, *ref)
	if err != nil {
		return err
	}
	var errs []error
	for _, t := range owners {
		dir := *output
		if *all {
			dir = filepath.Join(dir, cmp.Or(names.Cut(t.name, 40), "x")+"-"+string(t.id[30:]))
		}
		r.tenant = t.id
		if err := c.exportOne(tenancy.With(ctx, tenancy.TenantActor(t.id)), env.App, r, t.name, dir, stdout); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", t.name, err)) // the others get theirs
		}
	}
	return errors.Join(errs...)
}

func (c *cli) exportOne(ctx context.Context, a *app.App, r request, name, dir string, stdout bool) error {
	p, err := newPlan(ctx, a, r)
	if err != nil {
		return err
	}
	defer p.close()
	switch {
	case stdout:
		w := bufio.NewWriterSize(c.out, 256<<10)
		if err := errors.Join(p.write(ctx, p.volumes[0], w), w.Flush()); err != nil {
			return err
		}
	case r.format == formatDir:
		if err := p.writeDir(ctx, p.volumes[0], dir); err != nil {
			return err
		}
	default:
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return err
		}
		for _, v := range p.volumes {
			if err := p.writeFile(ctx, v, dir); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(c.err, filepath.Join(dir, p.filename(v)))
		}
	}
	_, _ = fmt.Fprintf(c.err, "%s: %d documents, %d volumes. The export is not encrypted.\n", name, p.documents, len(p.volumes))
	for _, path := range p.damaged {
		_, _ = fmt.Fprintf(c.err, "damaged in the database: %s\n", path)
	}
	if n := len(p.damaged); n > 0 {
		return fmt.Errorf("%d stored files are damaged, the rest was exported; see aktenfuchs check", n)
	}
	return nil
}

func (c *cli) restore(ctx context.Context, env app.Env, args []string) error {
	f := c.flags("import", `Usage: aktenfuchs import [flags] <directory, ZIP or tar file>...

Reads exports of aktenfuchs back in: tags, facts, links, history, text and the
"no AI" setting included. Name all volumes at once. Files the owner has already
are skipped, so it can be stopped and started again. For ISO images give the
mounted or extracted directory.
`)
	ref := f.String("tenant", "", "who gets the documents: name or id; default: the owner named in the export")
	dryRun := f.Bool("dry-run", false, "only check the files and say what would happen")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() == 0 {
		f.Usage()
		return errors.New("name at least one directory, ZIP or tar file")
	}
	r := &restorer{app: env.App, dryRun: *dryRun}
	for _, name := range f.Args() {
		if err := c.restoreOne(ctx, r, *ref, name); err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
	}
	if err := r.finish(ctx); err != nil {
		return err
	}
	verb := "restored"
	if *dryRun {
		verb = "would be restored"
	}
	_, _ = fmt.Fprintf(c.out, "%d documents %s, %d were there already, %d failed\n", r.report.Restored, verb, r.report.Existing, len(r.report.Failed))
	if len(r.report.Shared) > 0 {
		_, _ = fmt.Fprintf(c.out, "Documents with these tags are visible to others, because the owner shares the tag:\n  %s\n", strings.Join(r.report.Shared, "\n  "))
	}
	if len(r.report.Remade) > 0 {
		_, _ = fmt.Fprintf(c.out, "%d derived files are damaged or missing in the export. The originals are fine, and the files are made again where possible:\n  %s\n", len(r.report.Remade), strings.Join(r.report.Remade, "\n  "))
	}
	if len(r.report.Trashed) > 0 {
		_, _ = fmt.Fprintf(c.out, "%d documents lie in the trash of this owner. Restore them there, or delete them for good and start again:\n  %s\n", len(r.report.Trashed), strings.Join(r.report.Trashed, "\n  "))
	}
	for _, s := range r.report.Failed {
		_, _ = fmt.Fprintln(c.out, "failed:", s)
	}
	if n := len(r.report.Failed); n > 0 {
		return fmt.Errorf("%d documents failed", n)
	}
	return nil
}

func (c *cli) restoreOne(ctx context.Context, r *restorer, ref, name string) error {
	source, done, err := files.Open(name)
	if err != nil {
		return err
	}
	defer done()
	m, err := readManifest(source)
	if err != nil {
		return err
	}
	if ref == "" {
		ref = string(m.Tenant.ID)
	}
	found, err := tenants(ctx, r.app, ref)
	if err != nil {
		return fmt.Errorf("%w; choose with --tenant who gets the documents", err)
	}
	if r.tenant != "" && r.tenant != found[0].id {
		return errors.New("the exports belong to different owners, import them one by one or use --tenant")
	}
	r.tenant = found[0].id
	_, _ = fmt.Fprintf(c.out, "%s: volume %d of %d, %d documents of %s, for %s\n", name, m.Volume, m.Volumes, len(m.Documents), m.Tenant.Name, found[0].name)
	return r.volume(ctx, source)
}
