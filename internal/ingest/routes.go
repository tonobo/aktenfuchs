package ingest

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/pdf"
	"aktenfuchs/internal/stacks"
	"aktenfuchs/internal/tenancy"
)

const (
	maxField  = 1000 // bytes of a form field
	maxRanges = 100
	maxMerge  = 100
)

func (s *service) routes() {
	s.app.Handle("POST /documents", s.upload, app.BodyLimit(0))
	s.app.Handle("POST /documents/{id}/reprocess", s.reprocess)
	s.app.Handle("POST /documents/{id}/unlock", s.unlock)
	s.app.Handle("POST /documents/{id}/pages", s.editPages)
	s.app.Handle("POST /documents/{id}/split", s.split)
	s.app.Handle("POST /documents/merge", s.merge)
}

// received is a file of an upload. Its fields may come after it.
type received struct {
	name, mime string
	file       *spooled
	problem    string
}

func (s *service) upload(w http.ResponseWriter, r *http.Request) error {
	r.Body = http.MaxBytesReader(w, r.Body, s.limits.request)
	form, err := r.MultipartReader()
	if err != nil {
		return httpx.ErrBadRequest.With("The body is not a multipart form.")
	}
	var files []received
	defer func() {
		for _, f := range files {
			f.file.close()
		}
	}()
	fields := map[string]string{}
	for {
		part, err := form.NextRawPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err == nil {
			err = s.receive(part, &files, fields)
		}
		if err != nil {
			return formError(err)
		}
	}
	req, err := uploadRequest(fields)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return httpx.Invalid("file", "required")
	}

	out := model.IngestResult{Items: make([]model.UploadResult, len(files))}
	var at []int
	for i, f := range files {
		out.Items[i] = model.UploadResult{Filename: f.name, Error: f.problem}
		if f.problem == "" {
			at = append(at, i)
			req.Files = append(req.Files, model.IngestFile{Name: f.name, MIME: f.mime, Data: f.file.reader()})
		}
	}
	// Also without a usable file: the tenant has to be right.
	res, err := s.Ingest(r.Context(), req)
	if err != nil {
		return err
	}
	for _, f := range files {
		if f.problem != "" {
			s.failed(req.Source.Kind, f.problem)
		}
	}
	failed := 0
	for i, item := range res.Items {
		out.Items[at[i]] = item
		if item.Error == codeInternal {
			failed++
		}
	}
	if failed == len(files) {
		if err := s.app.DB.Ping(r.Context()); err != nil { // the database went away in between
			return err
		}
		return errors.New("no file of the upload could be stored")
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) receive(part *multipart.Part, files *[]received, fields map[string]string) error {
	defer closeQuietly(part)
	if part.FormName() != "file" {
		b, err := io.ReadAll(io.LimitReader(part, maxField))
		if err == nil && len(fields) < 20 {
			fields[part.FormName()] = strings.TrimSpace(string(b))
		}
		return err
	}
	if len(*files) >= s.limits.files {
		return httpx.ErrTooLarge.With("There are more than %d files.", s.limits.files)
	}
	f := received{name: fileName(part.FileName()), mime: part.Header.Get("Content-Type")}
	var err error
	if f.file, err = spool(s.app.Config.TempDir, part, s.limits.file); errors.Is(err, errTooLarge) {
		f.problem, err = codeTooLarge, nil
	}
	if err == nil {
		*files = append(*files, f)
	}
	return err
}

// formError tells what the client did wrong from what went wrong here.
func formError(err error) error {
	var limit *http.MaxBytesError
	var known *httpx.Error
	var header textproto.ProtocolError
	switch {
	case errors.As(err, &limit):
		return httpx.ErrTooLarge
	case errors.As(err, &known):
		return err
	case errors.Is(err, io.ErrUnexpectedEOF), errors.As(err, &header), strings.HasPrefix(err.Error(), "malformed MIME"), strings.HasPrefix(err.Error(), "multipart:"):
		return httpx.ErrBadRequest.With("The form is not complete.")
	}
	return err
}

func uploadRequest(fields map[string]string) (r model.IngestRequest, err error) {
	if r.Tenant, err = model.ParseID(fields["tenantId"]); err != nil {
		return r, httpx.Invalid("tenantId", "required")
	}
	r.AIPolicy = model.AIPolicy(fields["aiPolicy"])
	if !slices.Contains([]model.AIPolicy{"", model.AIStandard, model.AINone}, r.AIPolicy) {
		return r, httpx.Invalid("aiPolicy", "invalid")
	}
	r.Source.Kind = model.SourceKind(orElse(fields["source"], string(model.SourceUpload)))
	if !byHand(r.Source.Kind) {
		return r, httpx.Invalid("source", "invalid")
	}
	return r, nil
}

func byHand(k model.SourceKind) bool {
	return slices.Contains([]model.SourceKind{model.SourceUpload, model.SourceShareTarget, model.SourceCamera}, k)
}

// owned loads a document that the caller may change as an owner.
func owned(ctx context.Context, tx pgx.Tx, id model.ID, lock bool) (*document, error) {
	d, err := load(ctx, tx, id, lock)
	if errors.Is(err, errMoved) {
		return nil, httpx.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if a, _ := tenancy.For(ctx); !a.CanEdit(d.tenant) {
		return nil, httpx.ErrForbidden
	}
	switch d.status {
	case model.StatusTrashed:
		return nil, httpx.ErrConflict.With("The document is in the trash.")
	case model.StatusPart:
		return nil, httpx.ErrPartOfStack
	}
	return d, nil
}

func (s *service) answer(w http.ResponseWriter, r *http.Request, id model.ID) error {
	d, err := s.app.Services.Documents().Get(r.Context(), id)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, d)
}

func (s *service) reprocess(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		d, err := owned(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if err := s.Reprocess(ctx, tx, id, model.ReprocessOptions{OCR: true}); err != nil {
			return err
		}
		return events.Audit(ctx, tx, d.tenant, id, model.HistoryReprocessed, nil)
	}); err != nil {
		return err
	}
	return s.answer(w, r, id)
}

// source is a document whose pages go somewhere else.
type source struct {
	*document
	pdf     *pdf.File
	texts   []storedPage
	note    string // text of the mail it came with
	tags    []model.ID
	channel model.ID
	from    model.Source
}

func noteOf(text string) []mailNote {
	if text == "" {
		return nil
	}
	return []mailNote{{text: text}}
}

// openSource reads a document and its current PDF.
func (s *service) openSource(ctx context.Context, id model.ID, field string) (*source, error) {
	src := &source{}
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if src.document, err = owned(ctx, tx, id, false); err != nil {
			return err
		}
		if src.texts, err = readPages(ctx, tx, id); err != nil {
			return err
		}
		src.texts, src.note = splitNote(src.texts)
		if err := tx.QueryRow(ctx, `select channel_id, coalesce(source->>'messageId', ''),
				array(select tag_id from document_tags t where t.document_id = d.id and t.tenant_id = d.tenant_id and t.state = 'confirmed')
			from documents d where id = $1`, id).Scan(&src.channel, &src.from.MessageID, &src.tags); err != nil {
			return err
		}
		src.from.Kind, src.from.From, src.from.Subject, src.from.Date = src.source, src.document.from, src.subject, src.mailDate
		return nil
	}); err != nil {
		return nil, err
	}
	if src.archive == "" {
		return nil, httpx.Invalid(field, "no_pdf")
	}
	f, err := s.fetch(ctx, src.tenant, src.archive)
	if err != nil {
		return nil, err
	}
	defer f.close()
	if src.pdf, err = s.pdf.Open(f.reader()); err != nil {
		return nil, err
	}
	if err := src.pdf.Prepare(ctx, nil); err != nil {
		src.pdf.Close()
		return nil, err
	}
	return src, nil
}

type pageOp struct {
	Page   int  `json:"page"`
	Rotate int  `json:"rotate"`
	Delete bool `json:"delete"`
}

// plan returns the pages that remain.
func plan(ops []pageOp, count int) ([]pdf.PageRef, error) {
	byPage := map[int]pageOp{}
	for _, op := range ops {
		_, twice := byPage[op.Page]
		if op.Page < 1 || op.Page > count || twice || !slices.Contains([]int{0, 90, 180, 270}, op.Rotate) || op.Rotate == 0 && !op.Delete {
			return nil, httpx.Invalid("ops", "invalid")
		}
		byPage[op.Page] = op
	}
	var refs []pdf.PageRef
	for n := 1; n <= count; n++ {
		if op := byPage[n]; !op.Delete {
			refs = append(refs, pdf.PageRef{N: n, Rotate: op.Rotate})
		}
	}
	if len(ops) == 0 || len(refs) == 0 {
		return nil, httpx.Invalid("ops", "invalid")
	}
	return refs, nil
}

func (s *service) editPages(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Ops []pageOp `json:"ops"`
		// Version of the file whose pages the sender means. They have other numbers in another one.
		Version *int `json:"version"`
	}](r)
	if err != nil {
		return err
	}
	src, err := s.openSource(ctx, id, "ops")
	if err != nil {
		return err
	}
	defer src.pdf.Close()
	if in.Version != nil && *in.Version != src.archiveVersion {
		return httpx.ErrConflict.With("The pages have been changed since then.")
	}
	refs, err := plan(in.Ops, src.pdf.Pages)
	if err != nil {
		return err
	}
	made, err := src.pdf.Select(ctx, refs)
	if err != nil {
		return err
	}
	if err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		d, err := owned(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if d.archiveVersion != src.archiveVersion || d.tenant != src.tenant {
			return httpx.ErrConflict.With("Somebody has changed the pages at the same time.")
		}
		ref, err := s.app.Blobs.Put(ctx, tx, d.tenant, inMemory(made).reader())
		if err != nil {
			return err
		}
		if err := addFile(ctx, tx, d.tenant, id, model.FileArchive, d.archiveVersion+1, ref, mimePDF, "archive.pdf"); err != nil {
			return err
		}
		texts, err := readPages(ctx, tx, id)
		if err != nil {
			return err
		}
		texts, note := splitNote(texts)
		kept := withNote(movePages(texts, refs, 0), note)
		if _, err := tx.Exec(ctx, `delete from pages where document_id = $1`, id); err != nil {
			return err
		}
		if err := writePages(ctx, tx, id, kept); err != nil {
			return err
		}
		again := []int{} // not null
		for i, ref := range refs {
			if ref.Rotate != 0 || slices.Contains(d.reread, ref.N) {
				again = append(again, i+1)
			}
		}
		if _, err := tx.Exec(ctx, `insert into document_ingest (document_id, reread) values ($1, $2::integer[])
			on conflict (document_id) do update set reread = excluded.reread, tries = 0, tried_at = null`, id, again); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update documents set page_count = $2, processing_step = 'process', processing_error = null, updated_at = now() where id = $1`, id, len(refs)); err != nil {
			return err
		}
		if err := enqueue(ctx, tx, jobProcess, d.tenant, id); err != nil {
			return err
		}
		if err := events.Audit(ctx, tx, d.tenant, id, model.HistoryPagesChanged, map[string]any{"pages": len(refs)}); err != nil {
			return err
		}
		return events.PublishDocument(ctx, tx, id)
	}); err != nil {
		return err
	}
	return s.answer(w, r, id)
}

// movePages gives the texts of the chosen pages their new numbers.
func movePages(texts []storedPage, refs []pdf.PageRef, offset int) (out []storedPage) {
	for i, ref := range refs {
		at := slices.IndexFunc(texts, func(p storedPage) bool { return p.n == ref.N })
		if at >= 0 {
			p := texts[at]
			p.n = offset + i + 1
			out = append(out, p)
		}
	}
	return out
}

type madeDocuments struct {
	IDs []model.ID `json:"ids"`
}

func (s *service) split(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Ranges [][2]int `json:"ranges"`
	}](r)
	if err != nil {
		return err
	}
	if len(in.Ranges) == 0 || len(in.Ranges) > maxRanges {
		return httpx.Invalid("ranges", "invalid")
	}
	src, err := s.openSource(ctx, id, "ranges")
	if err != nil {
		return err
	}
	defer src.pdf.Close()
	var items []item
	for _, part := range in.Ranges {
		if part[0] < 1 || part[1] < part[0] || part[1] > src.pdf.Pages {
			return httpx.Invalid("ranges", "invalid")
		}
		var refs []pdf.PageRef
		for n := part[0]; n <= part[1]; n++ {
			refs = append(refs, pdf.PageRef{N: n})
		}
		made, err := src.pdf.Select(ctx, refs)
		if err != nil {
			return err
		}
		pages := strconv.Itoa(part[0])
		if part[1] > part[0] {
			pages += "-" + strconv.Itoa(part[1])
		}
		stem := strings.TrimSuffix(src.filename, path.Ext(src.filename))
		items = append(items, item{
			file: inMemory(made), name: fileName(orElse(stem, "document") + " (" + pages + ").pdf"), kind: kindPDF, mime: mimePDF,
			pages: movePages(src.texts, refs, 0), notes: noteOf(src.note), suggest: src.tags, related: []model.ID{id}, quiet: true,
		})
	}
	ids, err := s.derive(ctx, []*source{src}, items, func(ctx context.Context, tx pgx.Tx, added []stored) error {
		var made []model.ID
		for _, d := range added {
			made = append(made, d.id)
		}
		return stacks.Refuse(ctx, tx, made) // a person has just taken them apart
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, madeDocuments{IDs: ids})
}

func (s *service) merge(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		IDs []model.ID `json:"ids"`
	}](r)
	if err != nil {
		return err
	}
	id, err := s.Join(r.Context(), app.JoinRequest{IDs: in.IDs})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, madeDocuments{IDs: []model.ID{id}})
}

// Join implements app.Ingestor. It makes a stack: one document, and the given
// ones stand behind it.
func (s *service) Join(ctx context.Context, r app.JoinRequest) (model.ID, error) {
	ids := r.IDs
	if len(ids) < 2 || len(ids) > maxMerge {
		return "", httpx.Invalid("ids", "invalid")
	}
	var list []*source
	defer func() {
		for _, src := range list {
			src.pdf.Close()
		}
	}()
	it := item{kind: kindPDF, mime: mimePDF, quiet: true}
	var others []*pdf.File
	count := 0
	for i, id := range ids {
		if slices.Contains(ids[:i], id) {
			return "", httpx.Invalid("ids", "invalid")
		}
		src, err := s.openSource(ctx, id, "ids")
		if err != nil {
			return "", err
		}
		list = append(list, src)
		if src.tenant != list[0].tenant {
			return "", httpx.Invalid("ids", "different_owners")
		}
		if i > 0 {
			others = append(others, src.pdf)
		}
		var refs []pdf.PageRef
		for n := range src.pdf.Pages {
			refs = append(refs, pdf.PageRef{N: n + 1})
		}
		it.pages = append(it.pages, movePages(src.texts, refs, count)...)
		count += src.pdf.Pages
		if !strings.Contains(it.note(), src.note) {
			it.notes = append(it.notes, noteOf(src.note)...)
		}
		it.parts = append(it.parts, id)
		it.suggest = append(it.suggest, src.tags...)
	}
	made, err := list[0].pdf.Merge(ctx, others...)
	if err != nil {
		return "", err
	}
	// The same pages joined twice are two stacks: what became of the first one, whom
	// it was shared with included, is no business of the second. Readers allow for
	// something behind the end of the file.
	made = append(made, "% "+string(model.NewID())+"\n"...)
	it.file, it.name = inMemory(made), withExtension(orElse(list[0].filename, "document"), mimePDF)
	whole, err := s.derive(ctx, list, []item{it}, func(ctx context.Context, tx pgx.Tx, added []stored) error {
		if r.Check != nil {
			if err := r.Check(ctx, tx); err != nil {
				return err
			}
		}
		if err := s.stack(ctx, tx, added[0], ids); err != nil || r.Then == nil {
			return err
		}
		return r.Then(ctx, tx, added[0].id)
	})
	if err != nil {
		return "", err
	}
	return whole[0], nil
}

// derive stores documents made from others. They belong to the same tenant,
// and if one source is kept from the AI, so are they.
func (s *service) derive(ctx context.Context, from []*source, items []item, then func(ctx context.Context, tx pgx.Tx, added []stored) error) (ids []model.ID, err error) {
	first := from[0]
	t := target{tenant: first.tenant, channel: first.channel, policy: model.AIStandard, stored: then}
	origin := first.from
	for _, src := range from {
		if src.none() {
			t.policy = model.AINone
		}
		if src.channel != first.channel {
			t.channel = ""
		}
		if src.from != first.from {
			origin = model.Source{Kind: model.SourceUpload}
		}
	}
	// Until now somebody may have decided against the AI.
	t.verify = func(ctx context.Context, tx pgx.Tx) error {
		if t.channel != "" {
			if err := tx.QueryRow(ctx, `select name from channels where id = $1`, t.channel).Scan(&t.channelName); err != nil {
				return err
			}
		}
		var ids []model.ID
		for _, src := range from {
			ids = append(ids, src.id)
		}
		if _, err := tx.Exec(ctx, `select app_lock_documents($1::uuid[], true)`, ids); err != nil {
			return err
		}
		for _, src := range from {
			var policy model.AIPolicy
			var tenant model.ID
			var version int
			err := tx.QueryRow(ctx, `select ai_policy, tenant_id, coalesce((select max(version) from document_files where document_id = d.id and role = 'archive'), 0)
				from documents d where id = $1`, src.id).Scan(&policy, &tenant, &version)
			if errors.Is(err, pgx.ErrNoRows) || err == nil && (tenant != t.tenant || policy != src.policy || version != src.archiveVersion) {
				return httpx.ErrConflict.With("Somebody has changed a document at the same time.")
			}
			if err != nil {
				return err
			}
		}
		return nil
	}
	added, err := s.storeAll(ctx, &t, model.IngestRequest{Source: origin}, items, nil, nil)
	if err != nil {
		return nil, err
	}
	for _, d := range added {
		ids = append(ids, d.id)
	}
	return ids, nil
}
