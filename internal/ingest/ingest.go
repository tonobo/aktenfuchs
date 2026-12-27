package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/blob"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/documents/lock"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	storeTries   = 5
	codeInternal = "internal" // may work later
	codeTooLarge = "too_large"
	codeOffice   = "office_encrypted"
)

// errAgain means that somebody else stored the same mail at this moment.
var errAgain = errors.New("ingest: stored at the same time")

// target is where documents go and what the way in decides about them.
type target struct {
	tenant      model.ID
	channel     model.ID // may be empty
	channelName string
	policy      model.AIPolicy
	whole       model.ID                                                   // the mail or archive that is taken apart later; may be empty
	tagged      bool                                                       // the channel sets tags
	tags        []model.ID                                                 // these; read when they are needed
	verify      func(ctx context.Context, tx pgx.Tx) error                 // may be nil; runs before anything is stored
	stored      func(ctx context.Context, tx pgx.Tx, added []stored) error // may be nil; the last thing in the transaction
}

// item is a document to be made.
type item struct {
	file    *spooled
	sha     string // of file, set by storeAll
	name    string
	kind    kind
	mime    string
	mail    *mailOrigin // of the mail it came with
	from    string      // sender of the mail that an archive is in
	mailKey string      // recognizes a mail that is a document itself
	mails   []string    // the keys of the mails it came in
	missing bool        // the mail only has a link to the attachment
	link    *model.Link
	pages   []storedPage // known text, from a split or merge
	suggest []model.ID   // tags to suggest
	related []model.ID   // documents it was made from
	parts   []model.ID   // it is a stack of these
	notes   []mailNote   // texts of the mails it came with, the outer one first
	holds   int          // the number that the parts of this mail or archive have for it
	within  []int        // such numbers
	left    []leftOut    // of a mail or archive: what did not become a document
	quiet   bool         // made by a person from others: nobody is told, nothing filed by itself
}

type mailNote struct {
	of   int // the number of the mail
	text string
}

func (it item) note() string {
	texts := make([]string, len(it.notes))
	for i, n := range it.notes {
		texts[i] = n.text
	}
	return strings.Join(texts, "\n\n")
}

type mailOrigin struct {
	from, subject, id string
	date              model.Date // empty if there is none, or a wrong one
}

type storedPage struct {
	n            int
	text, source string
	confidence   *float64
	private      bool // text of the mail that the document came with; the database decides
}

// Ingest implements app.Ingestor.
func (s *service) Ingest(ctx context.Context, r model.IngestRequest) (model.IngestResult, error) {
	var res model.IngestResult
	if r.Source.Kind == "" {
		r.Source.Kind = model.SourceUpload
	}
	t, err := s.target(ctx, r)
	if err != nil {
		return res, err
	}
	res.Items = make([]model.UploadResult, len(r.Files))
	for i, f := range r.Files {
		out, err := s.ingestFile(ctx, t, r, f)
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			// Never the name of the file: it is content.
			s.log.ErrorContext(ctx, "cannot take in a file", "tenant", t.tenant, "source", r.Source.Kind, "err", err)
			out = model.UploadResult{Error: codeInternal}
		}
		switch {
		case out.Error != "":
			s.failed(r.Source.Kind, out.Error)
		case out.DuplicateOf != "":
			s.app.Metrics.Duplicates.Inc()
		}
		out.Filename = f.Name
		res.Items[i] = out
	}
	return res, nil
}

// failed counts a file that was not taken in. code is one of UploadResult.
func (s *service) failed(source model.SourceKind, code string) {
	s.app.Metrics.IngestRefusals.WithLabelValues(code).Inc()
	s.app.Metrics.IngestFailures.WithLabelValues(string(source)).Inc()
}

// target finds the tenant and combines the AI policies of channel and tenant.
// The stricter one wins, except that a person who uploads can decide otherwise.
func (s *service) target(ctx context.Context, r model.IngestRequest) (target, error) {
	var t target
	var channelPolicy, tenantPolicy model.AIPolicy
	err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var tags []model.ID
		if err := tx.QueryRow(ctx, `select c.tenant_id, c.id, c.name, c.ai_policy, t.ai_policy_default, c.default_tag_ids
			from channels c join tenants t on t.id = c.tenant_id
			where case when $1::uuid is null then c.kind = 'upload' and c.tenant_id = $2::uuid
				else c.id = $1 and ($2 is null or c.tenant_id = $2) end`, r.Channel, r.Tenant).
			Scan(&t.tenant, &t.channel, &t.channelName, &channelPolicy, &tenantPolicy, &tags); err != nil {
			return err
		}
		t.tagged = len(tags) > 0
		return nil
	})
	if err != nil {
		return t, err
	}
	if a, _ := tenancy.For(ctx); !a.CanEdit(t.tenant) {
		return t, httpx.ErrForbidden
	}
	t.policy = model.AIStandard
	if r.AIPolicy == model.AINone || !choseAI(r) && (channelPolicy == model.AINone || tenantPolicy == model.AINone) {
		t.policy = model.AINone
	}
	return t, nil
}

// choseAI reports whether a person has decided for the AI, whatever the archive says.
func choseAI(r model.IngestRequest) bool { return r.AIPolicy == model.AIStandard && r.Channel == "" }

// stricter looks at the policies again. Reading a file takes a while, and
// somebody may have switched the AI off since target.
func (t *target) stricter(ctx context.Context, tx pgx.Tx) error {
	var none bool
	err := tx.QueryRow(ctx, `select c.ai_policy = 'none' or t.ai_policy_default = 'none'
		from channels c join tenants t on t.id = c.tenant_id where c.id = $1`, t.channel).Scan(&none)
	if none {
		t.policy = model.AINone
	}
	return err
}

// ingestFile stores what is in one file: all of its documents or none.
func (s *service) ingestFile(ctx context.Context, t target, r model.IngestRequest, f model.IngestFile) (out model.UploadResult, err error) {
	limit := s.limits.file
	if byMail(r.Source.Kind) {
		limit = s.limits.mail
	}
	raw, err := spool(s.app.Config.TempDir, f.Data, limit)
	if errors.Is(err, errTooLarge) {
		return model.UploadResult{Error: codeTooLarge}, nil
	}
	if err != nil {
		return out, fmt.Errorf("read the file: %w", err)
	}
	defer raw.close()
	if raw.size == 0 {
		return model.UploadResult{Error: model.ProblemEmpty}, nil
	}
	s.app.Metrics.IngestBytes.WithLabelValues(string(r.Source.Kind)).Observe(float64(raw.size))
	name := fileName(f.Name)
	kind, mimeType, err := s.sniff(ctx, raw, name, f.MIME)
	if err != nil {
		return out, err
	}
	if raw.size > s.limits.file && kind != kindMail {
		return model.UploadResult{Error: codeTooLarge}, nil
	}
	first := item{file: raw, name: withExtension(name, mimeType), kind: kind, mime: mimeType}

	items := []item{first}
	var spares []item
	switch {
	case r.Preset != nil: // one file is one document
		if kind == kindMail {
			end, err := s.largeTurn(ctx, raw.size)
			if err != nil {
				return out, err
			}
			m, err := s.readMail(raw)
			end()
			if err != nil {
				return out, err
			}
			items[0].mail, items[0].mailKey = &m.origin, m.key()
		}
	case mimeType == mimeLocked:
		return model.UploadResult{Error: codeOffice}, nil
	case kind == kindUnsupported:
		return model.UploadResult{Error: model.ProblemUnsupported}, nil
	default:
		x := s.unpack(s.passwordsOf(ctx, t.tenant))
		defer x.close()
		if items, err = x.top(ctx, first); errors.Is(err, errTooLarge) {
			return model.UploadResult{Error: codeTooLarge}, nil
		} else if err != nil {
			return out, err
		}
		if len(items) == 0 { // an archive without anything we can read
			return model.UploadResult{Error: model.ProblemUnsupported}, nil
		}
		spares = x.spares
	}

	var preset *storedPreset
	if r.Preset != nil {
		if preset, err = s.readPreset(r.Preset); err != nil {
			return out, err
		}
		defer preset.archive.close()
	}
	if !choseAI(r) {
		t.verify = t.stricter
	}
	added, err := s.storeAll(ctx, &t, r, items, spares, preset)
	if err != nil {
		return out, err
	}
	for _, d := range added {
		if d.fresh {
			out.Made = append(out.Made, d.id)
		} else {
			out.Known = append(out.Known, d.id)
		}
	}
	if len(out.Made) > 0 {
		out.DocumentID = out.Made[0]
	} else {
		out.DuplicateOf = added[0].id
		if r.Source.Kind != model.SourceImport { // people are led to what they see, the document that this one is a part of
			if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
				return tx.QueryRow(ctx, `select coalesce(app_whole($1), $1)`, out.DuplicateOf).Scan(&out.DuplicateOf)
			}); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// retried runs fn in a transaction and starts over when it collides with
// another one.
func (s *service) retried(ctx context.Context, fn func(ctx context.Context, tx pgx.Tx) error) (err error) {
	for i := range storeTries {
		err = s.app.DB.Tx(ctx, fn)
		if !errors.Is(err, errAgain) && !db.IsCode(err, "40P01", "40001") {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(i+1)*20*time.Millisecond + rand.N(20*time.Millisecond)): //nolint:gosec // jitter
		}
	}
	return err
}

// hashed sets the sha of each item.
func hashed(list []item) error {
	for i, it := range list {
		h := sha256.New()
		if _, err := io.Copy(h, it.file.reader()); err != nil {
			return err
		}
		list[i].sha = hex.EncodeToString(h.Sum(nil))
	}
	return nil
}

// storeAll stores the items in one transaction, and those of the spares that
// are needed.
func (s *service) storeAll(ctx context.Context, t *target, r model.IngestRequest, all, spares []item, p *storedPreset) (added []stored, err error) {
	var hashes, mails []string
	var related []model.ID
	for _, list := range [][]item{all, spares} {
		if err := hashed(list); err != nil {
			return nil, err
		}
		for _, it := range list {
			hashes, mails = append(hashes, it.sha), append(mails, it.mailKey)
			related = append(append(related, it.related...), it.parts...)
		}
	}
	err = s.retried(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// In the order of package lock: the policy, the documents that are there
		// already, then all tags.
		if err := lock.Intake(ctx, tx, t.tenant); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `select id from documents where tenant_id = $1 and original_sha256 = any ($2::text[])
			union select document_id from ingest_mails where tenant_id = $1 and mail_key = any ($3::text[])
			union select unnest($4::uuid[])`, t.tenant, hashes, mails, related)
		if err != nil {
			return err
		}
		known, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
		if err != nil {
			return err
		}
		if err := lock.Documents(ctx, tx, known...); err != nil {
			return err
		}
		if t.verify != nil {
			if err := t.verify(ctx, tx); err != nil {
				return err
			}
		}
		if err := lockTagsOf(ctx, tx, t, all, p); err != nil {
			return err
		}
		items, fresh, err := choose(ctx, tx, t.tenant, all, spares)
		if err != nil {
			return err
		}
		added = make([]stored, 0, len(items))
		for i, it := range items {
			d, err := s.store(ctx, tx, *t, r, it, p)
			if err != nil {
				return err
			}
			if fresh[i] && !d.fresh && len(spares) > 0 { // somebody was faster, and a text may have no place now
				return errAgain
			}
			if err := joinMails(ctx, tx, d.id, it, append(slices.Concat(it.related, it.parts), t.whole)); err != nil {
				return err
			}
			added = append(added, d)
		}
		if err := rememberMails(ctx, tx, t.tenant, items, spares, added); err != nil {
			return err
		}
		if err := linkParts(ctx, tx, items, added); err != nil || t.stored == nil {
			return err
		}
		return t.stored(ctx, tx, added)
	})
	if err != nil {
		return nil, err
	}
	for _, d := range added {
		if d.fresh {
			s.app.Metrics.Ingested.WithLabelValues(string(r.Source.Kind)).Inc()
		}
	}
	return added, nil
}

// choose adds the spares that have to be kept, because otherwise their text would
// be nowhere, or only the trash would have something of the mail. A printer that
// sends a scan twice with the same words makes no new document. fresh tells
// which items will be new documents.
func choose(ctx context.Context, tx pgx.Tx, tenant model.ID, all, spares []item) (items []item, fresh []bool, err error) {
	var hashes, keys []string
	for _, it := range slices.Concat(all, spares) {
		hashes, keys = append(hashes, it.sha), append(keys, it.mailKey)
	}
	rows, err := tx.Query(ctx, `select original_sha256, true from documents where tenant_id = $1 and original_sha256 = any ($2::text[])
		union all select m.mail_key, d.mime = $4 from ingest_mails m join documents d on d.id = m.document_id
			where m.tenant_id = $1 and m.mail_key = any ($3::text[])`, tenant, hashes, keys, mimeMail)
	if err != nil {
		return nil, nil, err
	}
	known := map[string]bool{} // by hash and by key; true: as a document of its own
	var id string
	var own bool
	if _, err := pgx.ForEachRow(rows, []any{&id, &own}, func() error { known[id] = own; return nil }); err != nil {
		return nil, nil, err
	}
	seen := map[string]bool{}
	add := func(it item) {
		isNew := true
		for _, id := range []string{it.sha, it.mailKey} {
			if _, old := known[id]; id != "" && (old || seen[id]) {
				isNew = false
			}
		}
		seen[it.sha], seen[it.mailKey] = true, true
		items, fresh = append(items, it), append(fresh, isNew)
	}
	for _, it := range all {
		add(it)
	}
	for _, whole := range spares {
		own, old := known[whole.mailKey]
		if !old {
			own, old = known[whole.sha]
		}
		visible, lost := false, false
		for i, part := range items {
			switch {
			case !slices.Contains(part.within, whole.holds):
			case fresh[i], slices.ContainsFunc(items[:i], func(o item) bool { return o.sha == part.sha && carries(o, whole) }):
				visible = true
			default:
				text := ""
				if n := slices.IndexFunc(part.notes, func(n mailNote) bool { return n.of == whole.holds }); n >= 0 {
					text = part.notes[n].text
				}
				there, has, err := said(ctx, tx, tenant, part, text)
				if err != nil {
					return nil, nil, err
				}
				visible, lost = visible || there, lost || !has
			}
		}
		if own || !old && (!visible || lost) {
			add(whole)
		}
	}
	// The text of a mail that is a document is nowhere else.
	for i := range items {
		items[i].notes = slices.DeleteFunc(slices.Clone(items[i].notes), func(n mailNote) bool {
			return n.of != 0 && slices.ContainsFunc(items, func(it item) bool { return it.holds == n.of })
		})
	}
	return items, fresh, nil
}

// said reports whether a known document is outside the trash, and whether it, or
// a mail that was kept because of it, has the text of a mail already.
func said(ctx context.Context, tx pgx.Tx, tenant model.ID, it item, text string) (there, has bool, err error) {
	err = tx.QueryRow(ctx, `with known as (
			select id from documents where tenant_id = $1 and status <> 'trashed' and (original_sha256 = $2
				or id in (select document_id from ingest_mails where tenant_id = $1 and mail_key = $3)))
		select exists (select 1 from known), $4::text = '' or exists (select 1 from pages p where p.source = 'mail'
			and strpos(E'\n\n' || p.text || E'\n\n', E'\n\n' || $4::text || E'\n\n') > 0
			and (p.document_id in (select id from known) or p.document_id in (select l.document_id from links l join documents m on m.id = l.document_id
				where l.target_document_id in (select id from known) and m.mime = $5 and m.status <> 'trashed')))`,
		tenant, it.sha, it.mailKey, clipText(cleanText(text)), mimeMail).Scan(&there, &has)
	return there, has, err
}

func carries(part, whole item) bool {
	return slices.ContainsFunc(part.notes, func(n mailNote) bool { return n.of == whole.holds })
}

// rememberMails notes which mails went into their parts, so that they are known
// when they come again.
func rememberMails(ctx context.Context, tx pgx.Tx, tenant model.ID, items, spares []item, added []stored) error {
	for _, whole := range spares {
		if whole.mailKey == "" || slices.ContainsFunc(items, func(it item) bool { return it.holds == whole.holds }) {
			continue
		}
		for i, part := range items {
			if !added[i].fresh || !slices.Contains(part.within, whole.holds) {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into ingest_mails (tenant_id, mail_key, document_id) values ($1, $2, $3) on conflict do nothing`,
				tenant, whole.mailKey, added[i].id); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// joinMails notes the mails that a document came with, also if it was there
// before: one document without AI keeps the text of the mail away from the AI.
// from are documents that it comes from, and that came with a mail themselves.
func joinMails(ctx context.Context, tx pgx.Tx, id model.ID, it item, from []model.ID) error {
	keys := slices.Clone(it.mails)
	if it.mailKey != "" {
		keys = append(keys, it.mailKey)
	}
	from = slices.DeleteFunc(from, func(id model.ID) bool { return id == "" })
	if len(keys)+len(from) == 0 {
		return nil
	}
	_, err := tx.Exec(ctx, `select app_join_mails($1::uuid, $2::text[], $3::uuid[])`, id, append([]string{}, keys...), append([]model.ID{}, from...))
	return err
}

// lockTagsOf holds every tag that the documents will get.
func lockTagsOf(ctx context.Context, tx pgx.Tx, t *target, items []item, p *storedPreset) error {
	t.tags = nil
	if t.tagged {
		rows, err := tx.Query(ctx, `select t.id from tags t join channels c on c.tenant_id = t.tenant_id and t.id = any (c.default_tag_ids) where c.id = $1`, t.channel)
		if err != nil {
			return err
		}
		if t.tags, err = pgx.CollectRows(rows, pgx.RowTo[model.ID]); err != nil {
			return err
		}
	}
	ids := slices.Clone(t.tags)
	for _, it := range items {
		ids = append(ids, it.suggest...)
	}
	if p != nil {
		p.tags = nil
		for _, name := range p.Tags {
			if name = oneLine(name, clean.MaxTag); name == "" {
				continue
			}
			id, err := findTag(ctx, tx, t.tenant, name)
			if err != nil {
				return err
			}
			p.tags = append(p.tags, id)
		}
		ids = append(ids, p.tags...)
	}
	locked, err := lockTags(ctx, tx, t.tenant, ids)
	if err == nil && slices.ContainsFunc(t.tags, func(id model.ID) bool { return !slices.Contains(locked, id) }) {
		return errAgain // merged with another one at this moment
	}
	return err
}

// linkParts connects a mail or archive that was kept with what was in it.
func linkParts(ctx context.Context, tx pgx.Tx, items []item, added []stored) error {
	for i, whole := range items {
		if whole.holds == 0 {
			continue
		}
		for j, part := range items {
			if added[j].id == added[i].id || !slices.Contains(part.within, whole.holds) {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into links (document_id, kind, target_document_id) select $1::uuid, 'document', $2::uuid
				where not exists (select 1 from links where document_id = $1 and target_document_id = $2)`, added[i].id, added[j].id); err != nil {
				return err
			}
		}
	}
	return nil
}

type stored struct {
	id    model.ID
	fresh bool // false: the tenant had it already
}

// store writes one document with everything that belongs to it, or notes
// another arrival of one that exists.
func (s *service) store(ctx context.Context, tx pgx.Tx, t target, r model.IngestRequest, it item, p *storedPreset) (stored, error) {
	source := r.Source
	source.ChannelName = t.channelName
	if it.mail != nil {
		source.From = orElse(source.From, it.mail.from)
		source.Subject = orElse(source.Subject, it.mail.subject)
		source.MessageID = orElse(source.MessageID, it.mail.id)
		source.Date = model.Date(orElse(string(source.Date), string(it.mail.date)))
	}
	source.From, source.Subject, source.MessageID = oneLine(source.From, 300), oneLine(source.Subject, 500), oneLine(source.MessageID, 500)

	if it.mailKey != "" && p == nil { // an import keeps what was two documents
		var id model.ID
		err := tx.QueryRow(ctx, `select document_id from ingest_mails where tenant_id = $1 and mail_key = $2`, t.tenant, it.mailKey).Scan(&id)
		if err == nil {
			// The same file repairs what is damaged of the stored one.
			var sha string
			if err := tx.QueryRow(ctx, `select coalesce(original_sha256, '') from documents where id = $1`, id).Scan(&sha); err != nil {
				return stored{}, err
			}
			if sha == it.sha {
				if ref, err := s.app.Blobs.Put(ctx, tx, t.tenant, it.file.reader()); err != nil {
					return stored{}, err
				} else if err := repaired(ctx, tx, t.tenant, id, ref); err != nil {
					return stored{}, err
				}
			}
			return stored{id: id}, s.arriveAgain(ctx, tx, t, id, source)
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return stored{}, err
		}
	}
	ref, err := s.app.Blobs.Put(ctx, tx, t.tenant, it.file.reader())
	if err != nil {
		return stored{}, err
	}

	actor, _ := tenancy.For(ctx)
	id := model.NewID()
	title := fallbackTitle(it.name, source.Subject, "")
	auto := machine{}
	status := model.StatusProcessing
	var addedAt *time.Time
	if !r.AddedAt.IsZero() {
		addedAt = &r.AddedAt
	}
	var date model.Date
	var lang string
	var category model.ID
	if p != nil {
		date, lang = p.DocDate, p.Lang
		if p.Filed {
			status = model.StatusFiled
		}
		if category, err = findCategory(ctx, tx, t.tenant, p.Category); err != nil {
			return stored{}, err
		}
	}
	if p != nil && p.Title != "" {
		title = p.Title
	} else {
		auto.note(fieldTitle, title, fromLocal)
	}
	origin := db.JSON(originOf(source, it.name))
	err = tx.QueryRow(ctx, `insert into documents (id, tenant_id, channel_id, ai_policy, title, doc_date, lang, status, filed_at,
			added_at, created_by, mime, size, original_sha256, category_id, source_kind, source, processing_step, missing_attachment, page_count)
		values ($1, $2, $3, $4, $5, $6::date, nullif($7, ''), $8, case when $8 = 'filed' then now() end,
			coalesce($9::timestamptz, now()), $10::uuid, $11, $12, $13, $14::uuid, $15, $16::jsonb, 'process', $17, $18)
		on conflict (tenant_id, original_sha256) where original_sha256 is not null do nothing returning id`,
		id, t.tenant, t.channel, string(t.policy), title, date.Ptr(), lang, string(status),
		addedAt, actor.UserID, it.mime, ref.Size, ref.SHA256, category, string(source.Kind), origin, it.missing, len(it.pages)).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := tx.QueryRow(ctx, `select id from documents where tenant_id = $1 and original_sha256 = $2`, t.tenant, ref.SHA256).Scan(&id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				err = errAgain // deleted at this moment
			}
			return stored{}, err
		}
		if err := repaired(ctx, tx, t.tenant, id, ref); err != nil {
			return stored{}, err
		}
		return stored{id: id}, s.arriveAgain(ctx, tx, t, id, source)
	}
	if err != nil {
		return stored{}, err
	}
	if it.mailKey != "" {
		tag, err := tx.Exec(ctx, `insert into ingest_mails (tenant_id, mail_key, document_id) values ($1, $2, $3) on conflict do nothing`, t.tenant, it.mailKey, id)
		if err != nil {
			return stored{}, err
		}
		if tag.RowsAffected() == 0 && p == nil {
			return stored{}, errAgain
		}
	}
	if err := addFile(ctx, tx, t.tenant, id, model.FileOriginal, 1, ref, it.mime, it.name); err != nil {
		return stored{}, err
	}
	links := it.links(source)
	for _, step := range []struct {
		sql  string
		args []any
	}{
		{`insert into document_origins (document_id, channel_id, source_kind, source) values ($1, $2, $3, $4::jsonb)`,
			[]any{id, t.channel, string(source.Kind), origin}},
		{`insert into document_ingest (document_id, auto, classify, arrived_at, left_out) values ($1, $2::jsonb, $3, case when $4 then now() end, $5::jsonb)`,
			[]any{id, db.JSON(auto), p == nil || p.Classify, p != nil || it.quiet, db.JSON(append([]leftOut{}, it.left...))}},
		{`insert into document_tags (tenant_id, document_id, tag_id, state, source)
			select tenant_id, $2::uuid, id, 'confirmed', 'channel' from tags where tenant_id = $1 and id = any ($3::uuid[]) on conflict do nothing`, []any{t.tenant, id, t.tags}},
		{`insert into document_tags (tenant_id, document_id, tag_id, state, source)
			select tenant_id, $2::uuid, id, 'suggested', 'user' from tags where tenant_id = $1 and id = any ($3::uuid[]) on conflict do nothing`, []any{t.tenant, id, it.suggest}},
	} {
		if _, err := tx.Exec(ctx, step.sql, step.args...); err != nil {
			return stored{}, err
		}
	}
	if err := writePages(ctx, tx, id, withNote(it.pages, it.note())); err != nil {
		return stored{}, err
	}
	if p != nil {
		if err := s.storePreset(ctx, tx, t, id, p); err != nil {
			return stored{}, err
		}
		links = append(links, p.Links...)
	}
	if err := addLinks(ctx, tx, id, links); err != nil {
		return stored{}, err
	}
	if err := events.Audit(ctx, tx, t.tenant, id, model.HistoryCreated, map[string]any{"source": string(source.Kind)}); err != nil {
		return stored{}, err
	}
	if err := enqueue(ctx, tx, jobProcess, t.tenant, id); err != nil {
		return stored{}, err
	}
	return stored{id: id, fresh: true}, events.PublishDocument(ctx, tx, id)
}

// repaired starts the processing again if it failed because of damage that is
// gone now.
func repaired(ctx context.Context, tx pgx.Tx, tenant, id model.ID, ref blob.Ref) error {
	if !ref.Repaired {
		return nil
	}
	tag, err := tx.Exec(ctx, `update documents set processing_step = 'process', processing_error = null
		where id = $1 and status <> 'trashed' and processing_error is not null`, id)
	if err != nil || tag.RowsAffected() == 0 {
		return err
	}
	return enqueue(ctx, tx, jobProcess, tenant, id)
}

func (it item) links(source model.Source) (links []model.Link) {
	if source.MessageID != "" {
		links = append(links, model.Link{Kind: model.LinkMail, TargetID: source.MessageID, Title: source.Subject})
	}
	if it.link != nil {
		links = append(links, *it.link)
	}
	for _, d := range it.related {
		links = append(links, model.Link{Kind: model.LinkDocument, TargetID: string(d)})
	}
	return links
}

// enqueue queues one of our jobs. There is at most one waiting per document
// and kind, and it does not start while another one runs.
func enqueue(ctx context.Context, tx pgx.Tx, kind string, tenant, document model.ID) error {
	return jobs.Enqueue(ctx, tx, jobs.Spec{Kind: kind, Tenant: tenant, Document: document, DedupeKey: string(document)})
}

// arriveAgain notes that a file came once more. The stricter policy wins, and
// what the other channel would have shared becomes a suggestion.
func (s *service) arriveAgain(ctx context.Context, tx pgx.Tx, t target, id model.ID, source model.Source) error {
	var status, from, policy string
	var channel model.ID
	err := tx.QueryRow(ctx, `select status, coalesce(trashed_from, 'inbox'), ai_policy, channel_id from documents where id = $1 for update`, id).
		Scan(&status, &from, &policy, &channel)
	if errors.Is(err, pgx.ErrNoRows) {
		return errAgain
	}
	if err != nil {
		return err
	}
	// The same mail fetched twice is one arrival.
	tag, err := tx.Exec(ctx, `insert into document_origins (document_id, channel_id, source_kind, source)
		select $1::uuid, $2::uuid, $3, $4::jsonb where $5 = '' or not exists (select 1 from document_origins o
			where o.document_id = $1 and o.channel_id is not distinct from $2 and o.source->>'messageId' = $5)`,
		id, t.channel, string(source.Kind), db.JSON(originOf(source, "")), source.MessageID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() > 0 {
		if err := events.Audit(ctx, tx, t.tenant, id, model.HistoryOriginAdded, map[string]any{"source": string(source.Kind)}); err != nil {
			return err
		}
	}
	if t.policy == model.AINone && policy != string(model.AINone) {
		if _, err := tx.Exec(ctx, `update documents set ai_policy = 'none', updated_at = now() where id = $1`, id); err != nil {
			return err
		}
		if err := events.Audit(ctx, tx, t.tenant, id, model.HistoryPolicyChanged, map[string]any{"policy": string(model.AINone)}); err != nil {
			return err
		}
	}
	if t.channel != "" && t.channel != channel && status != string(model.StatusTrashed) {
		if _, err := tx.Exec(ctx, `insert into document_suggestions (document_id, kind, target_tenant, reason)
			select distinct $1::uuid, 'share', s.target_tenant, $3 from shares s where s.channel_id = $2 and s.revoked_at is null
				and not exists (select 1 from document_grants g where g.document_id = $1 and g.target_tenant = s.target_tenant)
			on conflict do nothing`, id, t.channel, model.ReasonOtherChannel); err != nil {
			return err
		}
	}
	// Whoever uploads a file that lies in the trash wants it back. A mailbox or
	// an import that brings it again does not.
	if status == string(model.StatusTrashed) && byHand(source.Kind) {
		if _, err := tx.Exec(ctx, `update documents set status = $2, trashed_from = null, trashed_at = null, updated_at = now() where id = $1`, id, from); err != nil {
			return err
		}
		if err := events.Audit(ctx, tx, t.tenant, id, model.HistoryRestored, nil); err != nil {
			return err
		}
		if from == string(model.StatusProcessing) {
			if err := enqueue(ctx, tx, jobProcess, t.tenant, id); err != nil {
				return err
			}
		}
	}
	if status == string(model.StatusPart) && byHand(source.Kind) { // and one that lies there as a part
		if _, err := tx.Exec(ctx, `select app_lock_documents(array[app_whole($1)])`, id); err != nil {
			return err
		}
		var whole model.ID
		err := tx.QueryRow(ctx, `select id from documents where id = app_whole($1) and status = 'trashed'`, id).Scan(&whole)
		if err == nil {
			err = s.app.Services.Documents().Restore(ctx, tx, whole)
		}
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
	}
	return events.PublishDocument(ctx, tx, id)
}

// Reprocess implements app.Ingestor. Without OCR only what is derived is made
// again: PDF, thumbnail, chunks and vectors, and the AI is asked if it never
// was. With OCR the text is read again and the AI is asked again. What people
// have entered stays in any case. The caller writes the history.
func (s *service) Reprocess(ctx context.Context, tx pgx.Tx, document model.ID, o model.ReprocessOptions) error {
	var tenant model.ID
	if err := tx.QueryRow(ctx, `select tenant_id from documents where id = $1`, document).Scan(&tenant); err != nil {
		return err
	}
	if a, _ := tenancy.For(ctx); !a.CanEdit(tenant) {
		return httpx.ErrForbidden
	}
	if o.OCR {
		if err := s.mayReread(ctx, tx, document, tenant); err != nil {
			return err
		}
	}
	// Whoever asks for it starts from the beginning.
	if _, err := tx.Exec(ctx, `update jobs set outages = 0 where document_id = $1 and state = 'queued'`, document); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into document_ingest as i (document_id, all_pages) values ($1, $2)
		on conflict (document_id) do update set tries = 0, tried_at = null, lost = 0, unconverted = 0, unconverted_at = null, classify = i.classify or $2,
			all_pages = i.all_pages or $2, classified_at = case when $2 then null else i.classified_at end`, document, o.OCR); err != nil {
		return err
	}
	if o.OCR { // if only pages are missing, those that were paid for are fine
		if _, err := tx.Exec(ctx, `update document_ingest set reread = array(select n from pages
			where document_id = $1 and source in ('mistral_ocr', 'tesseract', 'import') order by n)
			where document_id = $1 and not exists (select 1 from documents where id = $1 and processing_error = $2)`, document, model.ProblemPagesLeft); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `update documents set processing_step = 'process', processing_error = null where id = $1`, document); err != nil {
		return err
	}
	if err := enqueue(ctx, tx, jobProcess, tenant, document); err != nil {
		return err
	}
	return events.PublishDocument(ctx, tx, document)
}

// mayReread stops people who may edit an archive, but neither administrate it
// nor use AI: to read documents again costs whoever pays for the archive.
func (s *service) mayReread(ctx context.Context, tx pgx.Tx, document, tenant model.ID) error {
	has, _, err := s.tenantAI(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if !has && s.app.Config.MistralAPIKey == "" {
		return nil
	}
	var ok bool
	if err := tx.QueryRow(ctx, `select app_ai_may_order($2) or ai_policy <> 'standard' from documents where id = $1`, document, tenant).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return app.ErrAINotAllowed
	}
	return nil
}

// originOf is what documents.source holds.
func originOf(s model.Source, name string) map[string]string {
	out := map[string]string{}
	for k, v := range map[string]string{"channelName": s.ChannelName, "from": s.From, "subject": s.Subject, "messageId": s.MessageID, "mailKey": s.MailKey, "date": string(s.Date), "filename": name} {
		if v != "" {
			out[k] = v
		}
	}
	return out
}

func orElse(s, other string) string {
	if strings.TrimSpace(s) != "" {
		return s
	}
	return other
}
