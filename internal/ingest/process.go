package ingest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/config"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/pdf"
)

const (
	sourcePDF       = "pdf_text"
	sourceInvoice   = "einvoice"
	sourceMail      = "mail"
	sourceText      = "text"
	sourceImport    = "import"
	thumbnailSize   = 640
	maxOCRRequest   = 40 << 20 // the provider takes 50 MB
	largeScan       = 2600     // pixels of a page that is too large to send as it is
	enoughText      = 200      // characters that make a page a text page
	blankInk        = 0.0004   // share of a page
	inkPerCharacter = 0.00005
	inkOfALogo      = 0.012
	saveEvery       = 50 // pages
)

var (
	errMoved = errors.New("the document is not there; it was moved or deleted")
	errMore  = errors.New("more pages to recognize")

	recognized = []string{"mistral_ocr", "tesseract"} // sources of pages, as in app_mail_pages_read
)

// document is what a job knows about its document.
type document struct {
	id, tenant  model.ID
	status      model.DocStatus
	policy      model.AIPolicy
	title       string
	date        model.Date
	lang        string
	sender      string // correspondent
	category    model.ID
	mime        string
	source      model.SourceKind
	from        string // mail
	subject     string
	mailDate    model.Date
	filename    string
	hasEInvoice bool
	problem     string

	original       string // sha256
	archive        string
	archiveVersion int
	thumbVersion   int
	rendered       bool

	mailClosed bool // a document that came with the same mail is without AI

	auto       machine
	classify   bool
	classified bool
	reread     []int
	allPages   bool           // a person wants them
	pages      map[int]string // number → source, without the text of the mail it came with
	left       []leftOut
	lost       int

	decoding func() // ends the turn to decode an image, if this run has it
}

// none reports whether nothing of the document may go to an AI. A mail is all
// text of the mail. Of other documents only that part is closed, see mailClosed.
func (d *document) none() bool {
	return d.policy != model.AIStandard || d.mailClosed && d.mime == mimeMail
}

// load reads the document. With lock it stays as it is until the end of tx.
func load(ctx context.Context, tx pgx.Tx, id model.ID, lock bool) (*document, error) {
	d := &document{id: id, pages: map[int]string{}}
	if lock {
		if _, err := tx.Exec(ctx, `select 1 from documents where id = $1 for update`, id); err != nil {
			return nil, err
		}
	}
	var auto []byte
	var left []byte
	var date *string
	err := tx.QueryRow(ctx, `select d.tenant_id, d.status, d.ai_policy, d.title, d.doc_date::text, coalesce(d.lang, ''), coalesce(d.correspondent_name, ''),
			d.category_id, d.mime, d.source_kind, coalesce(d.source->>'from', ''), coalesce(d.source->>'subject', ''), coalesce(d.source->>'date', ''), coalesce(d.source->>'filename', ''),
			d.has_einvoice, coalesce(d.processing_error, ''), coalesce(d.original_sha256, ''),
			coalesce(i.auto, '{}'), coalesce(i.classify, true), i.classified_at is not null, coalesce(i.reread, '{}'), coalesce(i.all_pages, false),
			coalesce(i.left_out, '[]'), coalesce(i.lost, 0), app_mail_closed(d.id)
		from documents d left join document_ingest i on i.document_id = d.id where d.id = $1`, id).
		Scan(&d.tenant, &d.status, &d.policy, &d.title, &date, &d.lang, &d.sender, &d.category, &d.mime, &d.source, &d.from, &d.subject, &d.mailDate, &d.filename,
			&d.hasEInvoice, &d.problem, &d.original, &auto, &d.classify, &d.classified, &d.reread, &d.allPages, &left, &d.lost, &d.mailClosed)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errMoved // if it was deleted, the job is gone as well
	}
	if err != nil {
		return nil, err
	}
	if date != nil {
		d.date = model.Date(*date)
	}
	if err := errors.Join(json.Unmarshal(auto, &d.auto), json.Unmarshal(left, &d.left)); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select role, version, sha256 from document_files where document_id = $1 and role <> 'page_image' order by version`, id)
	if err != nil {
		return nil, err
	}
	var role, sha string
	var version int
	if _, err := pgx.ForEachRow(rows, []any{&role, &version, &sha}, func() error {
		switch model.FileRole(role) {
		case model.FileArchive:
			d.archive, d.archiveVersion = sha, version
		case model.FileThumbnail:
			d.thumbVersion = version
		case model.FileRendered:
			d.rendered = true
		case model.FileOriginal:
			d.original = sha
		}
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `select n, source from pages where document_id = $1 and (source <> 'mail' or $2 = $3)`, id, d.mime, mimeMail)
	if err != nil {
		return nil, err
	}
	var n int
	_, err = pgx.ForEachRow(rows, []any{&n, &sha}, func() error { d.pages[n] = sha; return nil })
	return d, err
}

func (s *service) load(ctx context.Context, id model.ID) (d *document, err error) {
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, err = load(ctx, tx, id, false)
		return err
	})
	return d, err
}

// fetch reads a stored file.
func (s *service) fetch(ctx context.Context, tenant model.ID, sha string) (*spooled, error) {
	f, err := s.app.Blobs.Open(ctx, tenant, sha)
	if err != nil {
		return nil, err
	}
	defer closeQuietly(f)
	return spool(s.app.Config.TempDir, f, 1<<40)
}

// content is what processing found in a file.
type content struct {
	file     *pdf.File // nil if there is no PDF
	fromScan bool      // made of pictures: there is no text layer to look for
	texts    []string  // of files without PDF
	source   string    // of texts
	rendered []byte
	invoice  *model.EInvoice
	step     string // where a problem was
	problem  string
	mail     *mailMessage
	dead     bool // the job has given up
	later    bool // there will be a PDF when Gotenberg works again

	protection model.Protection // of the original, if this run has looked
}

// process is the job that makes a file readable. It can stop and start again at
// any point: what is there already is not made again.
func (s *service) process(ctx context.Context, j jobs.Job) error {
	d, err := s.load(ctx, j.Document)
	if err != nil {
		return err
	}
	if d.status == model.StatusTrashed || d.original == "" {
		return nil // the sweep starts it again when it comes back
	}
	if d.lost >= maxLost {
		s.log.ErrorContext(ctx, "the server stopped twice while it processed this document, giving up", "document", d.id)
		return s.conclude(ctx, d.id, &content{step: model.StepProcess, problem: model.ProblemTooDemanding})
	}
	var turn func()
	if pdf.Decodes(d.mime) && d.archive == "" {
		done, err := decodingTurn(ctx) // before the place, which others need meanwhile
		if err != nil {
			return err
		}
		turn = sync.OnceFunc(done)
		defer turn()
	}
	end, err := s.begin(ctx, d)
	if err != nil {
		return err
	}
	defer end()
	start := time.Now()
	if d, err = s.openLeft(ctx, d); err != nil {
		return err
	}
	d.decoding = turn
	c, err := s.open(ctx, d)
	if c != nil {
		defer c.file.Close()
	}
	if err != nil {
		return err
	}
	if err := s.saveFiles(ctx, d, c); err != nil {
		return err
	}
	if c.problem != "" && c.file == nil && len(c.texts) == 0 {
		return s.conclude(ctx, d.id, c)
	}
	if c.file != nil {
		if err := s.readPages(ctx, d, c, start); err != nil {
			return err
		}
	} else if len(c.texts) > 0 && !slices.Contains(sources(d.pages), sourceImport) {
		pages := make([]storedPage, len(c.texts))
		for i, t := range c.texts {
			pages[i] = storedPage{n: i + 1, text: t, source: c.source}
		}
		if err := s.savePages(ctx, d, pages, nil, len(pages)); err != nil {
			return err
		}
	}
	return s.conclude(ctx, d.id, c)
}

func decodingTurn(ctx context.Context) (end func(), err error) {
	end, err = pdf.Turn(ctx, 3*time.Second)
	if errors.Is(err, pdf.ErrBusy) {
		err = jobs.RetryAfter(err, 5*time.Second)
	}
	return end, err
}

// begin waits for a place and notes that a run has begun. end takes the note
// back, unless the process is killed before. A document with such a note runs
// alone, so that the ones next to it are not blamed.
func (s *service) begin(ctx context.Context, d *document) (end func(), err error) {
	places := 1
	if d.lost > 0 {
		places = cap(s.running)
		select {
		case s.alone <- struct{}{}:
			defer func() { <-s.alone }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	free := func(n int) {
		for range n {
			<-s.running
		}
	}
	for i := range places {
		select {
		case s.running <- struct{}{}:
		case <-ctx.Done():
			free(i)
			return nil, ctx.Err()
		}
	}
	note := func(ctx context.Context, sql string) error {
		return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, sql, d.id)
			return err
		})
	}
	if err := note(ctx, `insert into document_ingest as i (document_id, lost) values ($1, 1) on conflict (document_id) do update set lost = i.lost + 1`); err != nil {
		free(places)
		return nil, err
	}
	return func() {
		defer free(places)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := note(ctx, `update document_ingest set lost = 0 where document_id = $1`); err != nil {
			s.log.WarnContext(ctx, "cannot note the end of a run", "document", d.id, "err", err)
		}
	}, nil
}

func sources(pages map[int]string) (out []string) {
	for _, s := range pages {
		out = append(out, s)
	}
	return out
}

// open finds or makes the PDF of the document, and reads files without one.
func (s *service) open(ctx context.Context, d *document) (*content, error) {
	defer metrics.Since(s.app.Metrics.StepDuration.WithLabelValues("open"), time.Now())
	c := &content{step: model.StepProcess}
	original, err := s.fetch(ctx, d.tenant, d.original)
	if err != nil {
		return nil, fmt.Errorf("read the original: %w", err)
	}
	defer original.close()
	k, _, err := s.sniff(ctx, original, d.filename, d.mime)
	if err != nil {
		return nil, err
	}
	c.fromScan = k == kindImage
	if d.archive != "" {
		done, err := s.openArchive(ctx, d, c, original)
		if done || err != nil {
			return c, err
		}
	}
	switch k {
	case kindPDF:
		passwords, err := s.app.PDFPasswords(ctx, d.tenant, d.from)
		if err != nil {
			s.log.ErrorContext(ctx, "cannot read the passwords", "tenant", d.tenant, "err", err)
		}
		if err := s.openPDF(ctx, c, original, passwords); err != nil {
			return nil, err
		}
	case kindImage:
		data, err := original.bytes()
		if err != nil {
			return nil, err
		}
		if pdf.Decodes(d.mime) && d.decoding == nil { // the PDF of before is gone
			if d.decoding, err = decodingTurn(ctx); err != nil {
				return nil, err
			}
		}
		made, err := produce(s.app.Config.TempDir, func(w io.Writer) error { return pdf.FromImage(ctx, w, data, d.mime) })
		if d.decoding != nil {
			d.decoding()
		}
		if err := s.openMade(ctx, c, made, err); err != nil {
			return nil, err
		}
	case kindOffice, kindLegacy:
		if err := s.openOffice(ctx, d, c, original, k); err != nil {
			return nil, err
		}
	case kindMail:
		end, err := s.largeTurn(ctx, original.size)
		defer end()
		if err != nil {
			return nil, err
		}
		if c.mail, err = s.readMail(original); err != nil {
			return nil, err
		}
		text := c.mail.origin.subject + "\n\n" + c.mail.body()
		if len(d.left) > 0 {
			text += "\n\n" + describe(nil, d.left, orElse(d.lang, s.locale(ctx, d.tenant)))
		}
		c.texts, c.source = paginate(strings.TrimSpace(text)), sourceMail
		c.rendered = c.mail.render(orElse(d.lang, orElse(guessLang(c.mail.body()), s.locale(ctx, d.tenant))))
		c.mail.parts = nil
	case kindHTML:
		doc := parseHTML(decodeHTML(original.head(maxTextFile), ""))
		if doc == nil {
			c.problem = model.ProblemUnsupported
			break
		}
		text := htmlText(doc)
		c.texts, c.source = paginate(text), sourceText
		c.rendered = page(orElse(guessLang(text), "de"), d.title, sanitize(doc, func(string) string { return "" }))
	case kindInvoice:
		data, err := original.bytes()
		if err != nil {
			return nil, err
		}
		s.invoice(ctx, d, c, data)
		if c.invoice == nil {
			c.texts, c.source = paginate(decodeText(data[:min(len(data), maxTextFile)])), sourceText
			break
		}
		if doc := parseHTML(string(c.rendered)); doc != nil {
			c.texts, c.source = paginate(htmlText(doc)), sourceInvoice
		}
	case kindText:
		c.texts, c.source = paginate(decodeText(original.head(maxTextFile))), sourceText
	case kindTNEF:
		end, err := s.largeTurn(ctx, original.size)
		defer end()
		if err != nil {
			return nil, err
		}
		data, err := original.bytes()
		if err != nil {
			return nil, err
		}
		_, body, _ := readTNEF(data)
		text := cleanText(body) + "\n\n" + describe(nil, d.left, orElse(d.lang, s.locale(ctx, d.tenant)))
		c.texts, c.source = paginate(strings.TrimSpace(text)), sourceText
	default:
		if len(d.left) > 0 {
			var names []string
			if k == kindZip {
				names = zipNames(original)
			}
			c.texts, c.source = paginate(describe(names, d.left, orElse(d.lang, s.locale(ctx, d.tenant)))), sourceText
		} else if len(d.pages) == 0 {
			c.problem = model.ProblemUnsupported
		}
	}
	if c.file != nil {
		return c, s.invoiceInPDF(ctx, d, c)
	}
	return c, nil
}

// openArchive uses the PDF that is there. done is false if it is damaged, as
// one from an import can be; then the original has to do.
func (s *service) openArchive(ctx context.Context, d *document, c *content, original *spooled) (done bool, err error) {
	src := original
	if d.archive != d.original {
		if src, err = s.fetch(ctx, d.tenant, d.archive); err != nil {
			return false, fmt.Errorf("read the archive file: %w", err)
		}
		defer src.close()
		c.fromScan = false // it may come from elsewhere and have a text layer
	}
	f, err := s.pdf.Open(src.reader())
	if err != nil {
		return false, err
	}
	if err := f.Prepare(ctx, nil); err != nil {
		f.Close()
		if ctx.Err() != nil || !errors.Is(err, pdf.ErrBroken) && !errors.Is(err, pdf.ErrEmpty) && !errors.Is(err, pdf.ErrEncrypted) {
			return false, err // a new one would undo what people did to the pages
		}
		s.log.WarnContext(ctx, "the archive file is damaged, making a new one", "document", d.id)
		d.archive = ""
		return false, nil
	}
	c.file, f.Changed = f, false
	return true, s.invoiceInPDF(ctx, d, c)
}

func (s *service) openPDF(ctx context.Context, c *content, src *spooled, passwords []string) error {
	f, err := s.pdf.Open(src.reader())
	if err != nil {
		return err
	}
	err = f.Prepare(ctx, passwords)
	if err == nil {
		c.file, c.protection = f, f.Protection
		return nil
	}
	f.Close()
	switch {
	case ctx.Err() != nil:
		return err
	case errors.Is(err, pdf.ErrEncrypted):
		c.step, c.problem = model.StepDecrypt, model.ProblemPDFEncrypted
	case errors.Is(err, pdf.ErrEmpty):
		c.problem = model.ProblemEmpty
	case errors.Is(err, pdf.ErrBroken):
		c.problem = model.ProblemPDFBroken
	default:
		return err // e.g. a missing program
	}
	return nil
}

// openMade opens a PDF that was made from something else.
func (s *service) openMade(ctx context.Context, c *content, made *spooled, err error) error {
	defer made.close()
	switch {
	case errors.Is(err, pdf.ErrUnsupported), errors.Is(err, errRefused):
		c.problem = model.ProblemUnsupported
	case errors.Is(err, pdf.ErrBroken):
		c.problem = model.ProblemPDFBroken
	case err != nil:
		return err
	default:
		if err := s.openPDF(ctx, c, made, nil); err != nil || c.file == nil {
			return err
		}
		c.file.Changed, c.protection = true, "" // the original is another file
	}
	return nil
}

// openOffice asks Gotenberg for a PDF. Until there is one, the text has to do;
// after a failure that can pass the sweep asks again.
func (s *service) openOffice(ctx context.Context, d *document, c *content, original *spooled, k kind) error {
	if s.app.Config.GotenbergURL != "" {
		err := s.convertOffice(ctx, d, c, original, k)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if c.file != nil {
			return nil
		}
		if err != nil {
			c.later = true
			s.log.WarnContext(ctx, "cannot make a PDF of an Office file, trying again later", "document", d.id, "err", err)
		}
	}
	c.problem = ""
	if k == kindOffice {
		text, err := officeText(original)
		if err != nil {
			c.problem = model.ProblemPDFBroken
			return nil //nolint:nilerr // the problem is stored
		}
		c.texts, c.source = paginate(text), sourceText
		return nil
	}
	c.problem = model.ProblemUnsupported
	if c.later {
		c.problem = model.ProblemProcessing
	}
	return nil
}

// convertOffice sets c.file. An error is one that may pass.
func (s *service) convertOffice(ctx context.Context, d *document, c *content, original *spooled, k kind) error {
	safe, err := withoutLinks(s.app.Config.TempDir, original, k, d.mime)
	if errors.Is(err, errLinks) {
		s.log.InfoContext(ctx, "an Office file that loads something from elsewhere is not converted", "document", d.id)
		return nil
	}
	if err != nil {
		return err
	}
	if safe != original {
		defer safe.close()
	}
	made, err := s.convert(ctx, safe, d.mime)
	return s.openMade(ctx, c, made, err)
}

func (s *service) invoiceInPDF(ctx context.Context, d *document, c *content) error {
	if d.hasEInvoice && d.rendered || c.fromScan {
		return nil
	}
	f, err := s.readFile(c.file)
	if err != nil {
		return err
	}
	found, err := s.app.Services.EInvoice().Detect(ctx, mimePDF, f)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil && !errors.Is(err, app.ErrUnavailable) {
		s.log.WarnContext(ctx, "cannot look for an e-invoice", "document", d.id, "err", err)
	}
	if found != nil {
		s.invoice(ctx, d, c, found.XML)
	}
	return nil
}

// invoice reads and renders an e-invoice. One that cannot be read is a document
// like any other.
func (s *service) invoice(ctx context.Context, d *document, c *content, xml []byte) {
	e := s.app.Services.EInvoice()
	inv, err := e.Parse(ctx, xml)
	if err != nil {
		s.log.WarnContext(ctx, "cannot read the e-invoice", "document", d.id, "err", err)
		return
	}
	lang := d.lang
	if lang == "" {
		var words []string
		for _, l := range inv.Lines {
			words = append(words, l.Name, l.Description)
		}
		lang = guessLang(strings.Join(append(words, append(inv.Notes, inv.PaymentNote)...), " "))
	}
	if lang == "" {
		lang = s.locale(ctx, d.tenant)
	}
	html, err := e.Render(inv, lang)
	if err != nil {
		s.log.WarnContext(ctx, "cannot render the e-invoice", "document", d.id, "err", err)
		return
	}
	c.invoice, c.rendered = inv, html
}

// locale is the language of the owner, or of somebody who manages the tenant.
func (s *service) locale(ctx context.Context, tenant model.ID) string {
	lang := "de"
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		err := tx.QueryRow(ctx, `select u.locale from memberships m join users u on u.id = m.user_id where m.tenant_id = $1 and m.state = 'active'
			order by m.role = 'admin' desc, m.created_at, u.id limit 1`, tenant).Scan(&lang)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}); err != nil {
		s.log.WarnContext(ctx, "cannot read the language of the owner", "err", err)
	}
	return lang
}

// saveFiles stores the PDF, the thumbnail and the rendered page as soon as they
// are there, so that people can look at the document while the rest goes on.
func (s *service) saveFiles(ctx context.Context, d *document, c *content) error {
	defer metrics.Since(s.app.Metrics.StepDuration.WithLabelValues("files"), time.Now())
	version := d.archiveVersion
	newArchive := c.file != nil && d.archive == ""
	if newArchive {
		version++
	}
	var thumb []byte
	var archive *os.File
	var err error
	if c.file != nil && d.thumbVersion != version {
		if thumb, err = c.file.Image(ctx, 1, thumbnailSize, 82); err != nil {
			if ctx.Err() != nil {
				return err
			}
			s.log.WarnContext(ctx, "cannot draw the first page", "document", d.id, "err", err)
		}
	}
	if newArchive && c.file.Changed {
		if archive, err = os.Open(c.file.Path()); err != nil {
			return err
		}
		defer closeQuietly(archive)
	}
	if !newArchive && thumb == nil && (c.rendered == nil || d.rendered) {
		return nil
	}
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := stillCurrent(ctx, tx, d); err != nil {
			return err
		}
		put := func(role model.FileRole, version int, data io.ReadSeeker, mime, name string) error {
			if _, err := data.Seek(0, io.SeekStart); err != nil { // the transaction can start over
				return err
			}
			ref, err := s.app.Blobs.Put(ctx, tx, d.tenant, data)
			if err != nil {
				return err
			}
			return addFile(ctx, tx, d.tenant, d.id, role, version, ref, mime, name)
		}
		if newArchive {
			if archive != nil {
				if err := put(model.FileArchive, version, archive, mimePDF, "archive.pdf"); err != nil {
					return err
				}
			} else if _, err := tx.Exec(ctx, `insert into document_files (tenant_id, document_id, role, version, sha256, mime, size, filename)
				select tenant_id, document_id, 'archive', $2, sha256, mime, size, filename from document_files
				where document_id = $1 and role = 'original' on conflict do nothing`, d.id, version); err != nil {
				return err
			}
		}
		if newArchive && c.protection != "" {
			if err := setProtection(ctx, tx, d.id, c.protection); err != nil {
				return err
			}
		}
		if thumb != nil {
			if _, err := tx.Exec(ctx, `delete from document_files where document_id = $1 and role = 'thumbnail'`, d.id); err != nil {
				return err
			}
			if err := put(model.FileThumbnail, version, bytes.NewReader(thumb), mimeJPEG, "thumbnail.jpg"); err != nil {
				return err
			}
		}
		if c.rendered != nil && !d.rendered {
			if err := put(model.FileRendered, 1, bytes.NewReader(c.rendered), mimeHTML, "rendered.html"); err != nil {
				return err
			}
		}
		if c.file != nil {
			if _, err := tx.Exec(ctx, `update documents set page_count = $2 where id = $1`, d.id, c.file.Pages); err != nil {
				return err
			}
		}
		return events.PublishDocument(ctx, tx, d.id)
	})
	if err == nil {
		d.archiveVersion = version
	}
	return err
}

// stillCurrent stops a job whose document has moved to another tenant, or whose
// pages were changed meanwhile. The job starts again then.
func stillCurrent(ctx context.Context, tx pgx.Tx, d *document) error {
	var tenant model.ID
	err := tx.QueryRow(ctx, `select tenant_id from documents where id = $1 for update`, d.id).Scan(&tenant)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && tenant != d.tenant {
		return errMoved
	}
	if err != nil {
		return err
	}
	var version int
	if err := tx.QueryRow(ctx, `select coalesce(max(version), 0) from document_files where document_id = $1 and role = 'archive'`, d.id).Scan(&version); err != nil {
		return err
	}
	if version != d.archiveVersion {
		return errMoved
	}
	return nil
}

// savePages stores the text of pages. local are those that the provider reads
// later, because AI may not be used now.
func (s *service) savePages(ctx context.Context, d *document, pages []storedPage, local []int, count int) error {
	numbers := make([]int, len(pages))
	for i, p := range pages {
		numbers[i] = p.n
	}
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := stillCurrent(ctx, tx, d); err != nil {
			return err
		}
		if err := parkNote(ctx, tx, d.id); err != nil {
			return err
		}
		if err := writePages(ctx, tx, d.id, pages); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from pages where document_id = $1 and n > $2 and n <> $3 and source <> 'import'`, d.id, count, parkedNote); err != nil {
			return err
		}
		if err := placeNote(ctx, tx, d.id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update document_ingest set reread = array(select unnest(reread) except select unnest($2::integer[] || $3::integer[]) order by 1),
				local_pages = array((select unnest(local_pages) except select unnest($2::integer[])) union select unnest($3::integer[]) order by 1)
			where document_id = $1`, d.id, numbers, append([]int{}, local...))
		return err
	})
}

// readPages fills in the text of all pages that have none or need a new one.
func (s *service) readPages(ctx context.Context, d *document, c *content, start time.Time) error {
	imported := slices.Contains(sources(d.pages), sourceImport)
	var need []int
	for n := 1; n <= c.file.Pages; n++ {
		source, known := d.pages[n]
		known = known && source != sourceText // of the time before there was a PDF
		if imported && len(d.reread) == 0 {   // its pages need not be those of the PDF
			break
		}
		if !known || slices.Contains(d.reread, n) {
			need = append(need, n)
		}
	}
	if len(need) == 0 {
		return nil
	}
	defer metrics.Since(s.app.Metrics.StepDuration.WithLabelValues("read"), time.Now())
	layer := make([]string, c.file.Pages)
	// The PDF of an import can have the text of an older recognition in it, and
	// now somebody wants a new one.
	stale := d.source == model.SourceImport && d.archive != d.original && len(d.reread) > 0
	if !c.fromScan && !stale {
		var err error
		if layer, err = c.file.Text(ctx); err != nil {
			return err
		}
	}
	lang := orElse(d.lang, guessLang(strings.Join(layer, "\n")))
	var done []storedPage
	var scans []int
	save := func() error {
		if len(done) == 0 {
			return nil
		}
		err := s.savePages(ctx, d, done, nil, c.file.Pages)
		done = nil
		return err
	}
	reading := time.Duration(0)                // by OCR, of all batches
	limited := byMail(d.source) && !d.allPages // anybody can send one, and each page costs something
	recognize := func() error {
		if limited {
			var err error
			if scans, err = s.affordable(ctx, d, c, scans); err != nil {
				return err
			}
		}
		if len(scans) == 0 {
			return nil
		}
		if err := s.setStep(ctx, d.id, model.StepOCR); err != nil {
			return err
		}
		start := time.Now()
		var local []int
		pages, err := s.recognize(ctx, d, c.file, scans, lang, d.none())
		if app.AIWaits(err) != "" {
			local = scans
			pages, err = s.readHere(ctx, d, c.file, scans, lang)
		}
		reading += time.Since(start)
		if err != nil {
			return s.ocrFailed(ctx, d, err)
		}
		for i, p := range pages {
			if old := layer[p.n-1]; readable(old) && len(strings.Fields(old)) > len(strings.Fields(p.text)) {
				pages[i] = storedPage{n: p.n, text: old, source: sourcePDF}
			}
		}
		scans = nil
		return s.savePages(ctx, d, pages, local, c.file.Pages)
	}
	defer func() {
		if reading > 0 {
			s.app.Metrics.StepDuration.WithLabelValues("ocr").Observe(reading.Seconds())
		}
	}()
	late, drawn := 0, 0
	for i, n := range need {
		text := layer[n-1]
		if !readable(text) || len(strings.Join(strings.Fields(text), "")) < enoughText {
			if drawn++; limited && drawn > s.limits.lookedAt {
				c.step, c.problem = model.StepProcess, model.ProblemPagesLeft
				break
			}
		}
		scan := c.fromScan && !limited
		if !scan {
			// A page with a text layer was read by OCR because of its look; when
			// asked again, the same decision counts.
			var err error
			scan, err = s.isScan(ctx, c.file, n, text, late < s.limits.inkTimeout)
			if errors.Is(err, pdf.ErrTimeout) && ctx.Err() == nil {
				if late++; late == s.limits.inkTimeout {
					s.log.WarnContext(ctx, "drawing the pages takes too long, only the text in the file counts", "document", d.id)
				}
				scan, err = c.fromScan, nil
			}
			scan = scan || c.fromScan && late >= s.limits.inkTimeout // never leave one out without a word
			if err != nil {
				return errors.Join(err, save())
			}
		}
		if scan {
			scans = append(scans, n)
		} else {
			if !readable(text) {
				text = ""
			}
			done = append(done, storedPage{n: n, text: text, source: sourcePDF})
		}
		// Whatever was found out is stored before the time is up, so every run
		// gets further than the one before.
		over := time.Since(start) > s.limits.jobBudget && i < len(need)-1
		if over || len(done) >= saveEvery {
			if err := save(); err != nil {
				return err
			}
		}
		if over || len(scans) >= s.limits.ocrBatch {
			if err := errors.Join(save(), recognize()); err != nil {
				return err
			}
		}
		if over && c.problem == model.ProblemPagesLeft { // they would be left out again
			break
		}
		if over || i < len(need)-1 && time.Since(start) > s.limits.jobBudget {
			return jobs.RetryAfter(errMore, 0)
		}
	}
	return errors.Join(save(), recognize())
}

// byMail tells of what strangers can send without anybody doing anything for it.
func byMail(k model.SourceKind) bool { return k == model.SourceMail || k == model.SourceSMTP }

// affordable returns the pages that may still be recognized of a mail. The others
// are not stored, so that they are read when somebody asks for all.
func (s *service) affordable(ctx context.Context, d *document, c *content, scans []int) (out []int, err error) {
	var read int
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select app_mail_pages_read($1)`, d.id).Scan(&read)
	}); err != nil {
		return nil, err
	}
	for _, n := range scans {
		if source := d.pages[n]; !slices.Contains(recognized, source) { // else it has been counted
			if read >= s.limits.mailPages {
				c.step, c.problem = model.StepProcess, model.ProblemPagesLeft
				continue
			}
			read++
		}
		out = append(out, n)
	}
	return out, nil
}

// isScan decides whether a page has to be looked at to be read: its text layer
// is missing, garbage, or much less than what one can see. Without look only the
// text counts.
func (s *service) isScan(ctx context.Context, f *pdf.File, n int, text string, look bool) (bool, error) {
	count := len(strings.Join(strings.Fields(text), ""))
	ok := readable(text)
	if ok && count >= enoughText {
		return false, nil
	}
	if !look {
		return false, nil
	}
	ink, err := f.Ink(ctx, n)
	if err != nil {
		if ctx.Err() != nil || !errors.Is(err, pdf.ErrBroken) {
			return false, err
		}
		return false, nil // nothing can be drawn, so there is nothing to recognize
	}
	if ink < blankInk {
		return false, nil
	}
	return count == 0 || !ok || ink > inkOfALogo+float64(count)*inkPerCharacter, nil
}

// recognize reads some pages with the configured provider, or here. The name of
// the file stays here.
func (s *service) recognize(ctx context.Context, d *document, f *pdf.File, pages []int, lang string, local bool) ([]storedPage, error) {
	refs := make([]pdf.PageRef, len(pages))
	for i, n := range pages {
		refs[i].N = n
	}
	data, err := f.Select(ctx, refs)
	if err != nil {
		return nil, err
	}
	mime := mimePDF
	if len(data) > maxOCRRequest {
		if len(pages) > 1 {
			half := len(pages) / 2
			a, err := s.recognize(ctx, d, f, pages[:half], lang, local)
			if err != nil {
				return nil, err
			}
			b, err := s.recognize(ctx, d, f, pages[half:], lang, local)
			return append(a, b...), err
		}
		if data, err = f.Image(ctx, pages[0], largeScan, 85); err != nil {
			return nil, err
		}
		mime = mimeJPEG
	}
	res, err := s.app.Services.AI().OCR(ctx, model.OCRRequest{
		Scope: model.AIScope{Docs: []model.ID{d.id}, Tenant: d.tenant}, Data: data, MIME: mime, Filename: "document", Lang: lang, Local: local, Pages: len(pages),
	})
	if err != nil {
		return nil, err
	}
	out := make([]storedPage, len(pages))
	for i, n := range pages {
		out[i] = storedPage{n: n, source: res.Source}
	}
	for _, p := range res.Pages {
		if p.N >= 1 && p.N <= len(out) {
			out[p.N-1].text, out[p.N-1].confidence = p.Text, p.Confidence
		}
	}
	return out, nil
}

// ocrFailed shows the document without its text. The job tries again.
func (s *service) ocrFailed(ctx context.Context, d *document, cause error) error {
	if ctx.Err() != nil {
		return cause
	}
	if errors.Is(cause, app.ErrAIBusy) {
		return cause
	}
	problem := model.ProblemAIUnavailable
	if d.none() || s.app.Config.OCRProvider == config.OCRTesseract && !errors.Is(cause, app.ErrAIOwnFailed) {
		problem = model.ProblemOCRFailed
	}
	if errors.Is(cause, app.ErrPolicyNone) { // in the trash by now
		return cause
	}
	if err := s.trouble(ctx, d.id, model.StepOCR, problem); err != nil {
		return errors.Join(cause, err)
	}
	if errors.Is(cause, app.ErrUnavailable) || errors.Is(cause, pdf.ErrBroken) {
		return jobs.Permanent(cause)
	}
	return cause
}

func (s *service) setStep(ctx context.Context, id model.ID, step string) error {
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update documents set processing_step = $2 where id = $1 and processing_step is distinct from $2`, id, step)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return events.PublishDocument(ctx, tx, id)
	})
}

// trouble notes a problem and puts the document into the inbox, where people
// see it. Repeating it is silent.
func (s *service) trouble(ctx context.Context, id model.ID, step, problem string) error {
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update documents set processing_step = $2, processing_error = $3, status = case status when 'processing' then 'inbox' else status end
			where id = $1 and (status = 'processing' or processing_step is distinct from $2 or processing_error is distinct from $3)`, id, step, problem)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		return events.PublishDocument(ctx, tx, id)
	})
}

func (s *service) readFile(f *pdf.File) ([]byte, error) {
	b, err := f.Bytes()
	if err != nil {
		return nil, fmt.Errorf("read the PDF: %w", err)
	}
	return b, nil
}
