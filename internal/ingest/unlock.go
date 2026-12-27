package ingest

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/db"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/pdf"
)

const (
	unlockTime  = 20 * time.Second // for the other documents of a request
	unlockMax   = 200
	maxPassword = 1000
	looksAtOnce = 200 // originals per tenant and round
)

// passwordsOf reads the passwords of a tenant when the first locked archive needs
// them.
func (s *service) passwordsOf(ctx context.Context, tenant model.ID) func(from string) []string {
	known := map[string][]string{}
	return func(from string) []string {
		list, ok := known[from]
		if !ok {
			var err error
			if list, err = s.app.PDFPasswords(ctx, tenant, from); err != nil {
				s.log.ErrorContext(ctx, "cannot read the passwords", "tenant", tenant, "err", err)
			}
			known[from] = list
		}
		return list
	}
}

func setProtection(ctx context.Context, tx pgx.Tx, id model.ID, p model.Protection) error {
	_, err := tx.Exec(ctx, `update document_files set protection = $2 where document_id = $1 and role = 'original' and protection is distinct from $2`, id, string(p))
	return err
}

// lookAtOriginals finds out which originals are protected, where that was not
// noted: those of the time before, and of imports. Without a copy of our own there
// was nothing to remove.
func (s *service) lookAtOriginals(ctx context.Context, tenant model.ID) error {
	type unknown struct {
		ID  model.ID
		SHA string
	}
	var list []unknown
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select o.document_id, o.sha256 from document_files o where o.tenant_id = $1 and o.role = 'original' and o.protection is null
				and o.mime = 'application/pdf' and exists (select 1 from document_files a where a.document_id = o.document_id and a.role = 'archive' and a.sha256 <> o.sha256)
			order by o.document_id limit $2`, tenant, looksAtOnce)
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[unknown])
		return err
	}); err != nil {
		return err
	}
	for _, u := range list {
		p, err := s.protectionOf(ctx, tenant, u.SHA)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil { // it may work the next time; the check of all files tells about damage
			s.log.WarnContext(ctx, "cannot look at an original", "document", u.ID, "err", err)
			continue
		}
		if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return setProtection(ctx, tx, u.ID, p) }); err != nil {
			return err
		}
	}
	return nil
}

func (s *service) protectionOf(ctx context.Context, tenant model.ID, sha string) (model.Protection, error) {
	src, err := s.fetch(ctx, tenant, sha)
	if err != nil {
		return "", err
	}
	defer src.close()
	f, err := s.pdf.Open(src.reader())
	if err != nil {
		return "", err
	}
	defer f.Close()
	return f.Protected(ctx)
}

func waits(d *document) bool {
	return d.problem == model.ProblemPDFEncrypted || d.locked()
}

// locked reports whether a part of a mail or archive waits for a password.
func (d *document) locked() bool {
	return slices.ContainsFunc(d.left, func(l leftOut) bool { return l.Reason == leftEncrypted })
}

// unlock tries a password on a document, and if it fits, on all others of the
// owner that wait for one. The password is never written down, unless the person
// wants that; then it is sealed. No AI sees anything here: the readable copy is
// stored, and the usual job goes on with it.
func (s *service) unlock(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Password string `json:"password"`
		Remember bool   `json:"remember"`
	}](r)
	if err != nil {
		return err
	}
	if in.Password == "" {
		return httpx.Invalid("password", "required")
	}
	if len(in.Password) > maxPassword {
		return httpx.Invalid("password", "too_long")
	}
	var d *document
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, err = owned(ctx, tx, id, false)
		return err
	}); err != nil {
		return err
	}
	if !waits(d) {
		return httpx.ErrConflict.With("The document does not wait for a password.")
	}
	ok, err := s.tryPassword(ctx, d, in.Password)
	if errors.Is(err, errMoved) {
		return httpx.ErrConflict.With("The document has changed at the same time.")
	}
	if err != nil {
		return err
	}
	if !ok {
		return httpx.Invalid("password", "wrong")
	}
	if in.Remember {
		if err := s.remember(ctx, d, in.Password); err != nil {
			return err
		}
	}
	out := model.Unlocked{}
	if out.Others, err = s.tryOthers(ctx, d, in.Password); err != nil {
		// What was asked for is done. The others still wait and say so.
		s.log.WarnContext(ctx, "cannot try a password on the other documents", "tenant", d.tenant, "err", err)
	}
	if out.Document, err = s.app.Services.Documents().Get(ctx, id); err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) remember(ctx context.Context, d *document, password string) error {
	known, err := s.app.PDFPasswords(ctx, d.tenant, d.from)
	if err != nil {
		return err
	}
	if slices.Contains(known, password) {
		return nil
	}
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		p := model.PDFPassword{TenantID: d.tenant, Label: oneLine(orElse(d.sender, orElse(d.from, d.title)), 100)}
		return s.app.AddPassword(ctx, tx, &p, password)
	})
}

func (s *service) tryOthers(ctx context.Context, first *document, password string) (opened int, err error) {
	ctx, cancel := context.WithTimeout(ctx, unlockTime)
	defer cancel()
	var ids []model.ID
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id from documents where tenant_id = $1 and id <> $2 and status <> 'trashed'
			and processing_error in ('pdf_encrypted', 'left_encrypted') order by added_at desc limit $3`, first.tenant, first.id, unlockMax)
		if err != nil {
			return err
		}
		ids, err = pgx.CollectRows(rows, pgx.RowTo[model.ID])
		return err
	}); err != nil {
		return 0, err
	}
	var errs []error
	for _, id := range ids {
		if ctx.Err() != nil {
			return opened, errors.Join(append(errs, ctx.Err())...)
		}
		ok, err := false, error(nil)
		if d, e := s.load(ctx, id); e != nil {
			err = e
		} else if waits(d) {
			ok, err = s.tryPassword(ctx, d, password)
		}
		if err != nil && !errors.Is(err, errMoved) {
			errs = append(errs, err)
		}
		if ok {
			opened++
		}
	}
	return opened, errors.Join(errs...)
}

// tryPassword opens what is locked of a document and queues its processing.
func (s *service) tryPassword(ctx context.Context, d *document, password string) (bool, error) {
	if d.problem != model.ProblemPDFEncrypted {
		ok, err := s.openLocked(ctx, d, func(string) []string { return []string{password} })
		if err != nil || !ok {
			return false, err
		}
		return true, s.goOn(ctx, d)
	}
	original, err := s.fetch(ctx, d.tenant, d.original)
	if err != nil {
		return false, err
	}
	defer original.close()
	f, err := s.pdf.Open(original.reader())
	if err != nil {
		return false, err
	}
	defer f.Close()
	switch err := f.Prepare(ctx, []string{password}); {
	case errors.Is(err, pdf.ErrEncrypted):
		return false, nil
	case errors.Is(err, pdf.ErrBroken) && ctx.Err() == nil:
		return true, s.trouble(ctx, d.id, model.StepProcess, model.ProblemPDFBroken)
	case errors.Is(err, pdf.ErrEmpty):
		return true, s.trouble(ctx, d.id, model.StepProcess, model.ProblemEmpty)
	case err != nil:
		return false, err
	}
	if err := s.saveFiles(ctx, d, &content{file: f, protection: f.Protection}); err != nil {
		return false, err
	}
	return true, s.goOn(ctx, d)
}

// goOn lets the usual job do the rest.
func (s *service) goOn(ctx context.Context, d *document) error {
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.Reprocess(ctx, tx, d.id, model.ReprocessOptions{}); err != nil {
			return err
		}
		return events.Audit(ctx, tx, d.tenant, d.id, model.HistoryUnlocked, nil)
	})
}

// openLeft tries the known passwords on the locked parts of a mail or archive.
func (s *service) openLeft(ctx context.Context, d *document) (*document, error) {
	if !d.locked() {
		return d, nil
	}
	ok, err := s.openLocked(ctx, d, s.passwordsOf(ctx, d.tenant))
	if err != nil || !ok {
		return d, err
	}
	return s.load(ctx, d.id)
}

// openLocked takes the documents out of a mail or archive that were locked, with
// the rules that hold for it today: without AI, they are without AI, too.
func (s *service) openLocked(ctx context.Context, d *document, passwords func(from string) []string) (bool, error) {
	raw, err := s.fetch(ctx, d.tenant, d.original)
	if err != nil {
		return false, err
	}
	defer raw.close()
	whole := item{file: raw, name: d.filename, mime: d.mime, from: d.from}
	if whole.kind, _, err = s.sniff(ctx, raw, d.filename, d.mime); err != nil {
		return false, err
	}
	if !slices.Contains([]kind{kindMail, kindZip, kindTNEF}, whole.kind) {
		return false, nil
	}
	x := s.unpack(passwords)
	defer x.close()
	items, err := x.top(ctx, whole)
	if errors.Is(err, errTooLarge) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	// The mail or archive is a document already. Its text is there and nowhere else.
	self := func(it item) bool { return it.file == raw }
	number, left := 0, []leftOut{}
	for _, it := range slices.Concat(items, x.spares) {
		if self(it) {
			number, left = it.holds, append(left, it.left...)
		}
	}
	items, spares := slices.DeleteFunc(items, self), slices.DeleteFunc(x.spares, self)
	if len(items) == 0 || slices.Equal(left, d.left) {
		return false, nil
	}
	for i := range items {
		items[i].notes = slices.DeleteFunc(items[i].notes, func(n mailNote) bool { return n.of == number })
	}
	if err := s.storeParts(ctx, d, items, spares); err != nil {
		return false, err
	}
	return true, s.retried(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := load(ctx, tx, d.id, true); err != nil {
			return err
		}
		shas := make([]string, len(items))
		for i, it := range items {
			shas[i] = it.sha
		}
		if _, err := tx.Exec(ctx, `insert into links (document_id, kind, target_document_id) select $1::uuid, 'document', o.id
			from documents o where o.tenant_id = $2 and o.original_sha256 = any ($3::text[]) and o.id <> $1
				and not exists (select 1 from links l where l.document_id = $1 and l.target_document_id = o.id)`, d.id, d.tenant, shas); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update document_ingest set left_out = $2::jsonb where document_id = $1`, d.id, db.JSON(left))
		return err
	})
}

// storeParts stores the parts that are not there yet.
func (s *service) storeParts(ctx context.Context, d *document, items, spares []item) error {
	t := target{tenant: d.tenant, policy: d.policy, whole: d.id}
	source := model.Source{Kind: d.source, From: d.from, Subject: d.subject, Date: d.mailDate}
	var known []string
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var closed bool
		if err := tx.QueryRow(ctx, `select d.channel_id, coalesce(c.name, ''), coalesce(cardinality(c.default_tag_ids), 0) > 0, coalesce(d.source->>'messageId', ''), d.ai_policy = 'none'
			from documents d left join channels c on c.id = d.channel_id where d.id = $1`, d.id).Scan(&t.channel, &t.channelName, &t.tagged, &source.MessageID, &closed); err != nil {
			return err
		}
		if err := hashed(items); err != nil {
			return err
		}
		shas := make([]string, len(items))
		for i, it := range items {
			shas[i] = it.sha
		}
		rows, err := tx.Query(ctx, `select original_sha256, id from documents where tenant_id = $1 and original_sha256 = any ($2::text[]) order by id`, d.tenant, shas)
		if err != nil {
			return err
		}
		type part struct {
			SHA string
			ID  model.ID
		}
		there, err := pgx.CollectRows(rows, pgx.RowToStructByPos[part])
		if err != nil {
			return err
		}
		for _, p := range there { // they came with this mail, too
			known = append(known, p.SHA)
			if p.ID == d.id {
				continue
			}
			if closed { // somebody has said so about the whole
				if err := s.app.Services.Documents().SetAIPolicy(ctx, tx, p.ID, model.AINone); err != nil {
					return err
				}
			}
			if err := joinMails(ctx, tx, p.ID, items[slices.Index(shas, p.SHA)], []model.ID{d.id}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	fresh := slices.DeleteFunc(slices.Clone(items), func(it item) bool { return slices.Contains(known, it.sha) })
	if len(fresh) == 0 {
		return nil
	}
	t.verify = func(ctx context.Context, tx pgx.Tx) error { // what holds for it at this moment
		var policy string
		err := tx.QueryRow(ctx, `select ai_policy from documents where id = $1 and tenant_id = $2 for update`, d.id, d.tenant).Scan(&policy)
		if errors.Is(err, pgx.ErrNoRows) {
			return errMoved
		}
		t.policy = model.AIPolicy(policy)
		return err
	}
	_, err := s.storeAll(ctx, &t, model.IngestRequest{Tenant: d.tenant, Channel: t.channel, Source: source}, fresh, spares, nil)
	return err
}
