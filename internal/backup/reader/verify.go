package reader

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"

	"aktenfuchs/internal/backup/format"
)

const (
	verifyAtOnce = 4
	maxProblems  = 50
)

// Checked is the result of Verify.
type Checked struct {
	Documents, Files, Damaged int
	Rows                      int64
	Objects                   int
	Bytes                     int64
	Problems                  []string
}

// Verify downloads and decrypts everything a snapshot has and compares sizes,
// checksums and numbers of rows. progress may be nil.
func (s Snapshot) Verify(ctx context.Context, progress func(done, total int)) (c Checked, err error) {
	var mu sync.Mutex
	problem := func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		if len(c.Problems) < maxProblems {
			c.Problems = append(c.Problems, fmt.Sprintf(format, args...))
		}
	}
	// What the target did to an object is a problem of the snapshot. That it
	// cannot be reached is an error.
	bad := func(err error) error {
		if !errors.Is(err, format.ErrDamaged) && !errors.Is(err, ErrMissing) {
			return err
		}
		problem("%v", err)
		return nil
	}

	listed := map[string]format.Object{}
	if err := bad(s.Objects(ctx, func(o format.Object) error { listed[o.Name] = o; c.Bytes += o.Size; return nil })); err != nil {
		return c, err
	}
	c.Objects = len(listed)
	contents, err := s.Contents(ctx)
	if err != nil {
		return c, bad(err)
	}
	seen := map[string]bool{}
	use := func(b format.Blob) (first bool) {
		if listed[b.Name] != b.Object {
			problem("%s: %v: it is not in the list of objects", b.Name, format.ErrDamaged)
		}
		first = !seen[b.Name]
		seen[b.Name] = true
		return first
	}
	use(s.Manifest.Contents)

	type task struct {
		blob  format.Blob
		table *format.Table
	}
	var tasks []task
	for _, b := range slices.Concat(contents.Files, contents.Documents) {
		use(b) // read below
	}
	for i, t := range contents.Tables {
		for _, p := range t.Parts {
			use(p) // the same part twice still counts twice
			tasks = append(tasks, task{p, &contents.Tables[i]})
		}
	}
	for _, a := range contents.Archives {
		if use(a.Blob) {
			tasks = append(tasks, task{blob: a.Blob})
		}
	}
	files := map[string]bool{}
	if err := bad(s.Files(ctx, contents, func(f format.File) error {
		if c.Files++; f.Damaged {
			c.Damaged++
		} else if f.Blob.PlainSHA256 != f.SHA256 {
			problem("%s: %v: another file", f.Blob.Name, format.ErrDamaged)
		}
		files[f.Blob.Name] = true
		if use(f.Blob) {
			tasks = append(tasks, task{blob: f.Blob})
		}
		return nil
	})); err != nil {
		return c, err
	}
	if err := bad(s.Documents(ctx, contents, func(d format.Document) error {
		c.Documents++
		for _, f := range d.Files {
			if !files[f.Blob.Name] {
				problem("document %s: a file is not in the snapshot", d.ID)
			}
		}
		return nil
	})); err != nil {
		return c, err
	}
	if c.Documents != contents.Totals.Documents || c.Files != contents.Totals.Files {
		problem("%d documents and %d files instead of %d and %d", c.Documents, c.Files, contents.Totals.Documents, contents.Totals.Files)
	}

	rows := map[string]int64{}
	done := 0
	err = each(ctx, tasks, func(ctx context.Context, t task) error {
		n, err := s.read(ctx, t.blob, t.table)
		mu.Lock()
		if t.table != nil {
			rows[t.table.Name] += n
		}
		if done++; progress != nil {
			progress(done, len(tasks))
		}
		mu.Unlock()
		return bad(err)
	})
	for _, t := range contents.Tables {
		c.Rows += rows[t.Name]
		if err == nil && rows[t.Name] != t.Rows {
			problem("table %s: %d rows instead of %d", t.Name, rows[t.Name], t.Rows)
		}
	}
	slices.Sort(c.Problems)
	return c, err
}

// read reads an object to its end and counts the rows of a table.
func (s Snapshot) read(ctx context.Context, b format.Blob, t *format.Table) (rows int64, err error) {
	in, err := s.Open(ctx, b)
	if err != nil {
		return 0, err
	}
	defer func() { _ = in.Close() }()
	if t == nil {
		_, err = io.Copy(io.Discard, in)
		return 0, err
	}
	var raw bytes.Buffer // the end of a part shows whether it is sound
	if _, err := io.Copy(&raw, in); err != nil {
		return 0, err
	}
	r := csv.NewReader(&raw)
	r.ReuseRecord, r.FieldsPerRecord = true, len(t.Columns)
	for {
		if _, err := r.Read(); errors.Is(err, io.EOF) {
			return max(rows-1, 0), nil // without the header
		} else if err != nil {
			return 0, fmt.Errorf("%s: %w: not a table", b.Name, format.ErrDamaged)
		}
		rows++
	}
}

func each[T any](ctx context.Context, list []T, fn func(context.Context, T) error) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	work := make(chan T)
	var wg sync.WaitGroup
	for range verifyAtOnce {
		wg.Go(func() {
			for v := range work {
				if err := fn(ctx, v); err != nil {
					cancel(err)
				}
			}
		})
	}
	for _, v := range list {
		if ctx.Err() != nil {
			break
		}
		work <- v
	}
	close(work)
	wg.Wait()
	return context.Cause(ctx)
}
