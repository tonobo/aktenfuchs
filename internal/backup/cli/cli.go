package cli

import (
	"archive/zip"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/backup/dir"
	"aktenfuchs/internal/backup/format"
	"aktenfuchs/internal/backup/keys"
	"aktenfuchs/internal/backup/reader"
	"aktenfuchs/internal/backup/s3"
	"aktenfuchs/internal/backup/target"
)

const (
	defaultFolder = "aktenfuchs-documents"
	timeLayout    = "2006-01-02 15:04"
)

// ownFolder is what a setup calls its folder.
var ownFolder = regexp.MustCompile(`(^|/)aktenfuchs-[0-9a-f]{12}/?$`)

// ErrProblems means that a command has found damage. It has told what.
var ErrProblems = errors.New("the backup has problems, see above")

// Source is where a backup is and what opens it.
type Source struct {
	Dir        string
	Place      keys.Place
	PlaceFile  string
	AccessFile string
	KeyFile    string
	At         string
	Client     *http.Client // nil: the usual one
	// Default is the place without any flag; the server knows its targets by
	// their names.
	Default     func(ctx context.Context, name string) (target.Target, error)
	name        string
	virtualHost bool
	Now         func() time.Time // for tests
}

// Flags adds the flags for the place and the recovery key.
func (s *Source) Flags(f *flag.FlagSet) {
	f.StringVar(&s.Dir, "dir", "", "read a local copy of the backup in this `folder`")
	f.StringVar(&s.PlaceFile, "place-file", "", "read the address from a `file` with the second code of the recovery sheet")
	f.StringVar(&s.Place.Endpoint, "endpoint", "", "`address` of the object store, such as https://s3.example.org")
	f.StringVar(&s.Place.Region, "region", "", "region of the object store")
	f.StringVar(&s.Place.Bucket, "bucket", "", "name of the bucket")
	f.StringVar(&s.Place.Prefix, "prefix", "", "folder in the bucket; without it the program looks for the backup")
	f.BoolVar(&s.virtualHost, "virtual-host", false, "the bucket is part of the host name")
	f.StringVar(&s.AccessFile, "access-key-file", "", "read the access key from a `file`: id and secret, each on a line")
	f.StringVar(&s.KeyFile, "recovery-key-file", "", "read the recovery key from a `file` instead of asking")
	if s.Default != nil {
		f.StringVar(&s.name, "target", "", "`name` of a target of this server")
	}
	f.StringVar(&s.At, "at", "", "show the backup as it was at this `time`, such as 2026-05-31T12:00, for example before an attack")
}

// Target returns the place, and asks for what is missing.
func (s *Source) Target(ctx context.Context, c *Console) (target.Target, error) {
	s.Place.VirtualHost = s.virtualHost
	switch {
	case s.Dir != "":
		return dir.Open(s.Dir)
	case s.Place.Endpoint != "":
		if s.Place.Bucket == "" {
			return nil, errors.New("--bucket is missing")
		}
		id, secret, err := AccessKey(c, s.AccessFile)
		if err != nil {
			return nil, err
		}
		s.Place.AccessKeyID, s.Place.SecretAccessKey = id, secret
	case s.PlaceFile == "" && s.Default != nil:
		return s.Default(ctx, s.name)
	default:
		text, err := c.Secret("Second code of the recovery sheet, address of the object store (https://...), or a folder with a copy", s.PlaceFile)
		if err != nil {
			return nil, err
		}
		text = strings.Trim(text, `"`) // as Windows copies paths
		if info, err := os.Stat(text); err == nil && info.IsDir() {
			return dir.Open(text)
		}
		if strings.HasPrefix(text, "https://") || strings.HasPrefix(text, "http://") {
			return s.ask(ctx, c, text)
		}
		if s.Place, err = keys.ParsePlace(text); err != nil {
			return nil, err
		}
	}
	return s.bucket(ctx)
}

// bucket opens the bucket. Every setup made a folder of its own there. People may
// not know its name when the server is gone, so it is looked up.
func (s *Source) bucket(ctx context.Context) (target.Target, error) {
	p := s.Place
	cfg := s3.Config{Endpoint: p.Endpoint, Region: p.Region, Bucket: p.Bucket, Prefix: p.Prefix, VirtualHost: p.VirtualHost,
		AccessKeyID: p.AccessKeyID, SecretAccessKey: p.SecretAccessKey, Client: s.Client}
	t, err := s3.New(cfg)
	if err != nil || ownFolder.MatchString(p.Prefix) {
		return t, err
	}
	found, err := t.Folders(ctx, "aktenfuchs-")
	if err != nil {
		return nil, fmt.Errorf("look for the backup: %s", target.Explain(err))
	}
	found = slices.DeleteFunc(found, func(f string) bool { return !ownFolder.MatchString(f) })
	switch len(found) {
	case 0:
		return t, nil // the reader says that nothing is there
	case 1:
		cfg.Prefix = found[0]
		return s3.New(cfg)
	}
	return nil, fmt.Errorf("the bucket has more than one backup; choose a folder with --prefix: %s", strings.Join(found, ", "))
}

// ask asks for everything about a bucket.
func (s *Source) ask(ctx context.Context, c *Console, endpoint string) (target.Target, error) {
	s.Place.Endpoint = endpoint
	for _, q := range []struct {
		question string
		value    *string
	}{{"Region", &s.Place.Region}, {"Bucket", &s.Place.Bucket}} {
		if *q.value == "" {
			var err error
			if *q.value, err = c.Ask(q.question, false); err != nil {
				return nil, err
			}
		}
	}
	id, secret, err := AccessKey(c, s.AccessFile)
	if err != nil {
		return nil, err
	}
	s.Place.AccessKeyID, s.Place.SecretAccessKey = id, secret
	return s.bucket(ctx)
}

// AccessKey reads an access key from a file with two lines or asks for it.
func AccessKey(c *Console, file string) (id, secret string, err error) {
	if file == "" {
		if id, err = c.Ask("Access key id", false); err != nil {
			return "", "", err
		}
		secret, err = c.Ask("Secret access key", true)
		return id, secret, err
	}
	text, err := c.Secret("", file)
	if err != nil {
		return "", "", err
	}
	parts := strings.Fields(text)
	if len(parts) != 2 {
		return "", "", fmt.Errorf("%s must have two lines: the id and the secret of the access key", file)
	}
	return parts[0], parts[1], nil
}

func (s *Source) at() (time.Time, error) {
	if s.At == "" {
		return time.Time{}, nil
	}
	return ParseTime("at", s.At)
}

// ParseTime reads the time that somebody has given for a flag.
func ParseTime(name, text string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02T15:04", timeLayout, "2006-01-02"} {
		if t, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return t, nil
		}
	}
	return time.Time{}, errors.New("--" + name + " needs a time such as 2026-05-31T12:00")
}

// Snapshots opens the backup and lists what is there.
func (s *Source) Snapshots(ctx context.Context, c *Console) (*reader.Backup, reader.Found, error) {
	at, err := s.at()
	if err != nil {
		return nil, reader.Found{}, err
	}
	t, err := s.Target(ctx, c)
	if err != nil {
		return nil, reader.Found{}, err
	}
	var key keys.Recovery
	for try := 1; ; try++ {
		text, err := c.Secret("Recovery key", s.KeyFile)
		if err != nil {
			return nil, reader.Found{}, err
		}
		if key, err = keys.ParseRecovery(text); err == nil {
			break
		}
		if !c.Terminal || s.KeyFile != "" || try == 5 {
			return nil, reader.Found{}, err
		}
		c.Say("%v", err)
	}
	b, err := reader.Open(ctx, t, key)
	if err != nil {
		return nil, reader.Found{}, err
	}
	f, err := b.Snapshots(ctx, at)
	return b, f, err
}

// Pick opens the backup and returns one snapshot, by default the newest. What is
// wrong with the others is said and returned.
func (s *Source) Pick(ctx context.Context, c *Console, id string, index bool) (reader.Snapshot, []string, error) {
	b, f, err := s.Snapshots(ctx, c)
	if err != nil {
		return reader.Snapshot{}, nil, err
	}
	for _, p := range f.Problems {
		c.Say("Warning: %s", p)
	}
	snap, err := f.Pick(id)
	if err == nil && index {
		err = b.Index(ctx)
	}
	return snap, f.Problems, err
}

// Commands are what a backup can be read with.
var Commands = map[string]func(ctx context.Context, c *Console, s *Source, args []string) error{
	"list": List, "verify": Verify, "extract": Extract, "check": Check,
}

// Parse reads the flags of a command, with those of a source if there is one.
func Parse(name, usage string, c *Console, s *Source, args []string, more func(*flag.FlagSet)) error {
	f := flag.NewFlagSet(name, flag.ContinueOnError)
	f.SetOutput(c.Err)
	f.Usage = func() {
		c.Say("Usage: %s [flags]\n\n%s\n\nFlags:", name, usage)
		f.PrintDefaults()
	}
	if s != nil {
		s.Flags(f)
	}
	if more != nil {
		more(f)
	}
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q, see --help", f.Arg(0))
	}
	return nil
}

// List prints the snapshots, or the documents of one.
func List(ctx context.Context, c *Console, s *Source, args []string) error {
	var snapshot string
	var documents bool
	var filter reader.Filter
	if err := Parse("list", "Lists the snapshots of a backup, or with --documents what is in one.", c, s, args, func(f *flag.FlagSet) {
		f.StringVar(&snapshot, "snapshot", "", "`id` or the start of one (default the newest)")
		f.BoolVar(&documents, "documents", false, "list the documents of a snapshot")
		filterFlags(f, &filter)
	}); err != nil {
		return err
	}
	if documents {
		snap, problems, err := s.Pick(ctx, c, snapshot, false)
		if err != nil {
			return err
		}
		contents, err := snap.Contents(ctx)
		if err != nil {
			return err
		}
		if err := snap.Documents(ctx, contents, func(d format.Document) error {
			if filter.Match(d) {
				_, _ = fmt.Fprintf(c.Out, "%s  %-10s  %s: %s  (%s)\n", d.ID, or(d.Date, d.Added), clean(d.Tenant), clean(d.Title), clean(or(d.Sender, "-")))
			}
			return nil
		}); err != nil {
			return err
		}
		return found(problems)
	}
	_, f, err := s.Snapshots(ctx, c)
	if err != nil {
		return err
	}
	for _, snap := range f.Snapshots {
		note := ""
		if snap.Yearly {
			note += "  yearly archive"
		}
		if snap.Hidden {
			note += "  deleted, still readable"
		}
		// Somebody who has the keys of the server can write any time into a
		// manifest, but not the time at which the target got it.
		if diff := snap.StoredAt.Sub(snap.CreatedAt); s.Dir == "" && !snap.StoredAt.IsZero() && (diff > 48*time.Hour || diff < -time.Hour) {
			note += "  STORED AT " + snap.StoredAt.Local().Format(timeLayout) + ", not when it says"
		}
		_, _ = fmt.Fprintf(c.Out, "%s  %s  %6d objects  %s  version %s%s\n", snap.ID, snap.CreatedAt.Local().Format(timeLayout), snap.ObjectCount, Size(snap.Bytes), snap.App, note)
	}
	for _, p := range f.Problems {
		c.Say("Problem: %s", p)
	}
	return found(f.Problems)
}

func found(problems []string) error {
	if len(problems) > 0 {
		return ErrProblems
	}
	return nil
}

// clean keeps a title from controlling the terminal.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r >= 0x7f && r < 0xa0 {
			return ' '
		}
		return r
	}, s)
}

func or(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// Size writes a number of bytes for people.
func Size(n int64) string {
	switch {
	case n >= 1e9:
		return fmt.Sprintf("%.1f GB", float64(n)/1e9)
	case n >= 1e6:
		return fmt.Sprintf("%.1f MB", float64(n)/1e6)
	}
	return fmt.Sprintf("%.1f kB", float64(n)/1e3)
}

func filterFlags(f *flag.FlagSet, r *reader.Filter) {
	f.StringVar(&r.Tenant, "tenant", "", "only this person or business (`name` or id)")
	f.StringVar(&r.Year, "year", "", "only documents of this `year`")
	f.StringVar(&r.Text, "search", "", "only documents with this `text` in title, sender or category")
	f.StringVar(&r.Document, "document", "", "only the document with this `id`")
	f.BoolVar(&r.Trash, "trash", false, "also documents in the trash")
}

// Verify reads all of a snapshot.
func Verify(ctx context.Context, c *Console, s *Source, args []string) error {
	var snapshot string
	var all bool
	if err := Parse("verify", "Downloads and decrypts a snapshot and checks that nothing is missing or changed.\nIt writes nothing.", c, s, args, func(f *flag.FlagSet) {
		f.StringVar(&snapshot, "snapshot", "", "`id` or the start of one (default the newest)")
		f.BoolVar(&all, "all", false, "check every snapshot")
	}); err != nil {
		return err
	}
	b, f, err := s.Snapshots(ctx, c)
	if err != nil {
		return err
	}
	bad := len(f.Problems) > 0
	for _, p := range f.Problems {
		c.Say("Problem: %s", p)
	}
	list := f.Snapshots
	if !all {
		one, err := f.Pick(snapshot)
		if err != nil {
			return err
		}
		list = []reader.Snapshot{one}
	}
	if err := b.Index(ctx); err != nil {
		return err
	}
	for _, snap := range list {
		var last time.Time
		r, err := snap.Verify(ctx, func(done, total int) {
			if time.Since(last) > 5*time.Second {
				last = time.Now()
				c.Say("%s: %d of %d objects", snap.ID, done, total)
			}
		})
		if err != nil {
			return err
		}
		for _, p := range r.Problems {
			c.Say("Problem: %s", p)
		}
		bad = bad || len(r.Problems) > 0
		contents, err := snap.Contents(ctx)
		if err != nil {
			return errors.Join(ErrProblems, err)
		}
		_, _ = fmt.Fprintf(c.Out, "%s: %d documents, %d files, %d rows, %d objects, %s: %d problems\n", snap.ID, r.Documents, r.Files, r.Rows, r.Objects, Size(r.Bytes), len(r.Problems))
		if r.Damaged > 0 {
			_, _ = fmt.Fprintf(c.Out, "%d files were damaged already when they were backed up; see \"aktenfuchs check\"\n", r.Damaged)
		}
		if len(r.Problems) == 0 {
			_, _ = fmt.Fprintf(c.Out, "Code for the settings of aktenfuchs, which proves that a recovery key works: %s\n", contents.Proof)
		}
	}
	if bad {
		return ErrProblems
	}
	return nil
}

// Extract writes the documents of a snapshot as files.
func Extract(ctx context.Context, c *Console, s *Source, args []string) (err error) {
	var snapshot, out, zipFile string
	var archives bool
	var filter reader.Filter
	if err := Parse("extract", "Writes the documents of a snapshot to a folder, or with --zip to a ZIP file. The names\nare those of an export: a folder for every person or business, year and sender.", c, s, args, func(f *flag.FlagSet) {
		f.StringVar(&snapshot, "snapshot", "", "`id` or the start of one (default the newest)")
		f.StringVar(&out, "to", "", "new or empty `folder` for the documents (default "+defaultFolder+")")
		f.StringVar(&zipFile, "zip", "", "write one ZIP `file` instead of a folder")
		f.BoolVar(&archives, "archives", false, "write the ready ZIP files of a yearly archive instead")
		filterFlags(f, &filter)
	}); err != nil {
		return err
	}
	if zipFile != "" && (out != "" || archives) {
		return errors.New("--zip does not go together with --to and --archives")
	}
	snap, problems, err := s.Pick(ctx, c, snapshot, filter == reader.Filter{})
	if err != nil {
		return err
	}
	contents, err := snap.Contents(ctx)
	if err != nil {
		return err
	}
	if archives && len(contents.Archives) == 0 {
		return errors.New("this snapshot is no yearly archive; leave --archives out")
	}
	var w writer
	where := zipFile
	if zipFile != "" {
		w, err = newZip(zipFile)
	} else {
		where = or(out, defaultFolder)
		w, err = newFolder(where)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, w.finish(err == nil || errors.Is(err, ErrProblems))) }()
	var r reader.Extracted
	files := 0
	create := func(name string) (io.WriteCloser, error) {
		if files++; files%500 == 0 {
			c.Say("%d files ...", files)
		}
		return w.create(name)
	}
	if archives {
		r, err = snap.Archives(ctx, contents, filter.Tenant, create)
	} else {
		r, err = snap.Extract(ctx, contents, filter, create)
	}
	if err != nil {
		return err
	}
	for _, p := range r.Problems {
		c.Say("Problem: %s", p)
	}
	_, _ = fmt.Fprintf(c.Out, "%d documents, %d files, %s written to %s\n", r.Documents, r.Files, Size(r.Bytes), where)
	return found(append(r.Problems, problems...))
}

type writer interface {
	create(name string) (io.WriteCloser, error)
	finish(ok bool) error
}

// folder writes below one directory and nowhere else, whatever a name says.
type folder struct{ root *os.Root }

func newFolder(name string) (*folder, error) {
	if err := os.MkdirAll(name, 0o700); err != nil {
		return nil, err
	}
	if list, err := os.ReadDir(name); err != nil {
		return nil, err
	} else if len(list) > 0 {
		return nil, fmt.Errorf("the folder %s is not empty; choose another one with --to", name)
	}
	r, err := os.OpenRoot(name)
	return &folder{r}, err
}

func (f *folder) create(name string) (io.WriteCloser, error) {
	if err := f.root.MkdirAll(filepath.FromSlash(path.Dir(name)), 0o700); err != nil {
		return nil, err
	}
	return f.root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
}

func (f *folder) finish(bool) error { return f.root.Close() }

// zipped writes a ZIP file. Documents are compressed already.
type zipped struct {
	f *os.File
	z *zip.Writer
}

func newZip(name string) (*zipped, error) {
	f, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("the file %s exists already", name)
	}
	if err != nil {
		return nil, err
	}
	return &zipped{f, zip.NewWriter(f)}, nil
}

type noClose struct{ io.Writer }

func (noClose) Close() error { return nil }

func (z *zipped) create(name string) (io.WriteCloser, error) {
	w, err := z.z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: time.Now()})
	return noClose{w}, err
}

// finish removes a file that is not complete.
func (z *zipped) finish(ok bool) error {
	err := errors.Join(z.z.Close(), z.f.Close())
	if !ok {
		return errors.Join(err, os.Remove(z.f.Name()))
	}
	return err
}
