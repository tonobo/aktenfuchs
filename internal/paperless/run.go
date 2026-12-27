package paperless

import (
	"context"
	"crypto/md5" //nolint:gosec // the checksum of older versions of paperless, no protection
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	channelName  = "paperless-ngx"
	defaultColor = "#a8a29e"
	codeTooLarge = "too_large" // of the ingest
	maxPage      = 500_000     // bytes, a longer text gets several pages
	linkID       = "link:"
)

type importer struct {
	app     *app.App
	source  *source
	mapping *mapping
	tenants []tenant
	plan    *plan
	out     io.Writer
	dryRun  bool
	limit   int   // documents, 0: all
	rate    int64 // bytes per minute, 0: no limit
	sleep   func(context.Context, time.Duration) error
	now     func() time.Time

	channels map[model.ID]model.ID
	done     map[string]earlier               // by id in paperless
	links    map[string]bool                  // made by an earlier run
	stored   map[string]bool                  // owner and checksum of what this run took in
	shared   map[model.ID]map[string][]tenant // tags that share, with whom
	used     map[model.ID]map[string]bool
	report   report
}

// earlier is a document that a run has taken over or begun with.
type earlier struct {
	tenant   model.ID
	sum      string
	finished bool
	kept     bool // the document is still there, and not in the trash
}

type report struct {
	perTenant map[model.ID]*tally
	names     map[model.ID]string
	lists     map[string][]int
	remarks   map[string][]int // like lists, about single fields
	linked    int
	unlinked  int
	left      int // because of the limit
	bytes     int64
}

type tally struct{ documents, none, inbox, shared, before int }

// What the report lists by number of the document. Whatever is not taken over as
// it is in paperless has its number in one of them, also in a dry run.
const (
	listMissing   = "The original is missing in the export, not imported"
	listFailed    = "Failed, start the import again to try once more"
	listTooLarge  = "Not imported: the file is larger than MAX_UPLOAD_MB allows. Raise that and start again"
	listTrashed   = "Not imported: the file lies in the trash of aktenfuchs. Restore it or delete it for good, and start again"
	listOther     = "Not imported: another document had this number in an earlier import. Is this the export of another paperless? Then give it a \"source\" of its own in the mapping"
	listElsewhere = "Imported before for somebody else than the mapping says now. They stay there, move them by hand"
	listVersion   = "Imported before, the newer version in paperless is not taken over"
	listGone      = "Imported before, and deleted, moved or put into the trash since. Not imported again"
	listChanged   = "The original does not match its checksum in paperless, imported as it is"
	listDuplicate = "The file was there already, title and tags of paperless are not used"
	listNoText    = "Without text in paperless, will be read again"
	listUsers     = "Single users had access in paperless, share again if necessary"
	listNoAI      = "Set to \"no AI\" now, was imported without that before"
	listLinks     = "Linked with a document that is not there or that the owner may not see, without that link"
)

var (
	listOrder = []string{listMissing, listFailed, listTooLarge, listTrashed, listOther, listElsewhere, listVersion, listGone, listChanged,
		listDuplicate, listNoAI, listNoText, listUsers, listLinks}
	// listsFailed need somebody to do something before the import is complete.
	listsFailed = []string{listFailed, listTooLarge, listTrashed, listOther}
)

func (im *importer) note(list string, id int) {
	im.report.lists[list] = append(im.report.lists[list], id)
}

func (im *importer) run(ctx context.Context) error {
	im.channels, im.done, im.links = map[model.ID]model.ID{}, map[string]earlier{}, map[string]bool{}
	im.used = map[model.ID]map[string]bool{}
	im.shared = map[model.ID]map[string][]tenant{}
	im.stored = map[string]bool{}
	im.report = report{perTenant: map[model.ID]*tally{}, names: map[model.ID]string{}, lists: map[string][]int{}, remarks: map[string][]int{}}
	items := map[*document]*item{}
	owner := map[string]model.ID{}
	for _, it := range im.plan.items {
		items[it.doc] = it
		owner[fmt.Sprint(it.doc.ID)] = it.to.id
		im.report.names[it.to.id] = it.to.name
	}
	for _, t := range im.tenants { // all of them: the mapping may have named others before
		if t.kind == model.TenantVirtual {
			continue
		}
		if err := im.before(ctx, t.id, owner); err != nil {
			return err
		}
	}
	for id := range im.report.names {
		im.report.perTenant[id] = &tally{}
		im.used[id] = map[string]bool{}
		if err := im.prepare(ctx, id); err != nil {
			return err
		}
	}

	start, count := im.now(), 0
	err := im.source.texts(func(d *document, text string) error {
		it := items[d]
		if it == nil {
			return nil
		}
		if im.limit > 0 && count >= im.limit {
			im.report.left++
			return nil
		}
		taken, err := im.document(ctx, it, text)
		if err != nil {
			return err
		}
		if !taken {
			return nil
		}
		if count++; count%100 == 0 {
			_, _ = fmt.Fprintf(im.out, "%d documents, %d MB\n", count, im.report.bytes/1e6)
		}
		if im.rate > 0 && !im.dryRun {
			due := time.Duration(float64(im.report.bytes) / float64(im.rate) * float64(time.Minute))
			if wait := due - im.now().Sub(start); wait > 0 {
				return im.sleep(ctx, wait)
			}
		}
		return ctx.Err()
	})
	if err != nil {
		return err
	}
	if !im.dryRun {
		if err := im.vocabulary(ctx); err != nil {
			return err
		}
	}
	return im.connect(ctx)
}

func as(ctx context.Context, tenant model.ID) context.Context {
	return tenancy.With(ctx, tenancy.TenantActor(tenant))
}

// before reads what earlier runs did for a tenant.
func (im *importer) before(ctx context.Context, tenant model.ID, owner map[string]model.ID) error {
	return im.app.DB.Tx(as(ctx, tenant), func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select i.external_id, i.sha256, i.finished_at is not null, exists (select 1 from documents d
				where d.tenant_id = i.tenant_id and d.original_sha256 = i.sha256 and d.status <> 'trashed')
			from import_items i where i.tenant_id = $1 and i.source = $2`, tenant, im.mapping.Source)
		if err != nil {
			return err
		}
		var id string
		e := earlier{tenant: tenant}
		_, err = pgx.ForEachRow(rows, []any{&id, &e.sum, &e.finished, &e.kept}, func() error {
			if strings.HasPrefix(id, linkID) {
				im.links[id] = true
				return nil
			}
			// A stopped run and a new mapping can leave two. What is finished
			// counts, then what is with the owner of today.
			have, ok := im.done[id]
			if !ok || e.finished && !have.finished || e.finished == have.finished && tenant == owner[id] {
				im.done[id] = e
			}
			return nil
		})
		return err
	})
}

// prepare finds or makes the channel and reads which tags share.
func (im *importer) prepare(ctx context.Context, owner model.ID) error {
	return im.app.DB.Tx(as(ctx, owner), func(ctx context.Context, tx pgx.Tx) error {
		im.shared[owner] = map[string][]tenant{}
		rows, err := tx.Query(ctx, `select lower(t.name), s.target_tenant, coalesce(d.name, '?') from shares s join tags t on t.id = s.tag_id
			left join app_directory() d on d.id = s.target_tenant where s.owner_tenant = $1 and s.revoked_at is null order by 1, 3`, owner)
		if err != nil {
			return err
		}
		var tag string
		var with tenant
		if _, err := pgx.ForEachRow(rows, []any{&tag, &with.id, &with.name}, func() error {
			im.shared[owner][tag] = append(im.shared[owner][tag], with)
			return nil
		}); err != nil {
			return err
		}
		if im.dryRun {
			return nil
		}
		var channel model.ID
		err = tx.QueryRow(ctx, `select id from channels where tenant_id = $1 and kind = 'import' and name = $2 order by created_at limit 1`, owner, channelName).Scan(&channel)
		if errors.Is(err, pgx.ErrNoRows) {
			channel = model.NewID()
			_, err = tx.Exec(ctx, `insert into channels (id, tenant_id, kind, name) values ($1, $2, 'import', $3)`, channel, owner, channelName)
		}
		im.channels[owner] = channel
		return err
	})
}

// file is an original of the export with its checksums.
type file struct {
	size     int64
	sum      string
	matching bool
}

func (im *importer) check(name, want string) (f file, err error) {
	r, err := im.source.reader(name)
	if err != nil {
		return f, err
	}
	defer func() { _ = r.Close() }()
	h := sha256.New()
	var old hash.Hash
	w := io.Writer(h)
	if len(want) == 32 {
		old = md5.New() //nolint:gosec // see above
		w = io.MultiWriter(h, old)
	}
	if f.size, err = io.Copy(w, r); err != nil {
		return f, err
	}
	f.sum = hex.EncodeToString(h.Sum(nil))
	got := f.sum
	if old != nil {
		got = hex.EncodeToString(old.Sum(nil))
	}
	f.matching = want == "" || strings.EqualFold(got, want)
	return f, nil
}

// document takes over one document. It returns false if there was nothing to do.
func (im *importer) document(ctx context.Context, it *item, text string) (bool, error) {
	id := fmt.Sprint(it.doc.ID)
	before, known := im.done[id]
	d := it.doc.newest
	f, err := im.check(d.File, d.Checksum)
	missing := errors.Is(err, fs.ErrNotExist) || err == nil && f.size == 0
	if err != nil && !missing {
		return false, fmt.Errorf("document %d: %w", it.doc.ID, err)
	}
	if known && (before.finished || before.tenant != it.to.id && before.kept) {
		return false, im.again(ctx, it, before, missing || f.sum == before.sum)
	}
	if missing {
		im.note(listMissing, it.doc.ID)
		return false, nil
	}
	if f.size > im.app.Config.MaxUpload {
		im.note(listTooLarge, it.doc.ID)
		return false, nil
	}
	mine := known && before.tenant == it.to.id && before.sum == f.sum // a run stopped right after storing it
	there := false
	if !mine {
		// The file may have been there before this import. Then the document is
		// not ours, and a second run must know that.
		status, err := im.status(ctx, it.to.id, f.sum)
		if err != nil {
			return false, err
		}
		if status == string(model.StatusTrashed) {
			im.note(listTrashed, it.doc.ID)
			return false, im.tighten(ctx, it, earlier{tenant: it.to.id, sum: f.sum})
		}
		there = status != "" || im.stored[string(it.to.id)+f.sum]
	}
	if !im.dryRun {
		code, err := im.store(ctx, it, text, f, there)
		if err != nil {
			return false, err
		}
		if code != "" {
			im.note(map[bool]string{true: listTooLarge, false: listFailed}[code == codeTooLarge], it.doc.ID)
			return true, nil
		}
	}
	im.stored[string(it.to.id)+f.sum] = true
	im.done[id] = earlier{tenant: it.to.id, sum: f.sum, finished: true, kept: true}
	im.report.bytes += f.size
	if there {
		im.note(listDuplicate, it.doc.ID)
		return true, nil
	}
	im.count(it)
	if !f.matching {
		im.note(listChanged, it.doc.ID)
	}
	if strings.TrimSpace(text) == "" {
		im.note(listNoText, it.doc.ID)
	}
	if it.doc.users > 0 {
		im.note(listUsers, it.doc.ID)
	}
	for _, r := range it.remarks {
		im.report.remarks[r] = append(im.report.remarks[r], it.doc.ID)
	}
	return true, nil
}

// again tells what became of a document that an earlier run has taken over. It
// is never imported a second time.
func (im *importer) again(ctx context.Context, it *item, before earlier, same bool) error {
	if !same && it.doc.newest == it.doc {
		im.note(listOther, it.doc.ID) // and the rules of this one must not reach that one
		return nil
	}
	im.report.perTenant[it.to.id].before++
	if !same {
		im.note(listVersion, it.doc.ID)
	}
	moved := false
	if before.tenant != it.to.id {
		status, err := im.status(ctx, it.to.id, before.sum)
		if err != nil {
			return err
		}
		moved = status != "" && status != string(model.StatusTrashed)
	}
	switch {
	case moved: // by hand, as the report said
	case !before.kept:
		im.note(listGone, it.doc.ID)
	case before.tenant != it.to.id:
		im.note(listElsewhere, it.doc.ID)
	}
	return im.tighten(ctx, it, before)
}

// status of the document with this file, empty if the owner does not have it.
func (im *importer) status(ctx context.Context, owner model.ID, sum string) (status string, err error) {
	err = im.app.DB.Tx(as(ctx, owner), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select status from documents where tenant_id = $1 and original_sha256 = $2`, owner, sum).Scan(&status)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return status, err
}

// store hands the document over and remembers that. code says why it was refused.
func (im *importer) store(ctx context.Context, it *item, text string, f file, there bool) (code string, err error) {
	ctx = as(ctx, it.to.id)
	remember := func(ctx context.Context, tx pgx.Tx, finished bool) error {
		_, err := tx.Exec(ctx, `insert into import_items (tenant_id, source, external_id, sha256, finished_at) values ($1, $2, $3, $4, case when $5 then now() end)
			on conflict (tenant_id, source, external_id) do update set sha256 = excluded.sha256, finished_at = excluded.finished_at`,
			it.to.id, im.mapping.Source, fmt.Sprint(it.doc.ID), f.sum, finished)
		return err
	}
	if !there {
		if err := im.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error { return remember(ctx, tx, false) }); err != nil {
			return "", err
		}
	}
	doc, code, err := im.ingest(ctx, it, text)
	if err != nil || code != "" {
		return code, err
	}
	return "", im.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if !there {
			if err := im.share(ctx, tx, doc, it); err != nil {
				return err
			}
		}
		return remember(ctx, tx, true)
	})
}

func (im *importer) count(it *item) {
	t := im.report.perTenant[it.to.id]
	t.documents++
	if it.none {
		t.none++
	}
	if it.inbox {
		t.inbox++
	}
	if len(it.shares) > 0 {
		t.shared++
	}
	for _, name := range it.tags {
		im.used[it.to.id][name] = true
	}
}

// ingest hands the file over. code says why the file was refused.
func (im *importer) ingest(ctx context.Context, it *item, text string) (doc model.ID, code string, err error) {
	d := it.doc.newest
	r, err := im.source.reader(d.File)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = r.Close() }()
	preset := &model.Preset{
		Title: it.title, DocDate: it.date, Correspondent: it.correspondent, Tags: it.tags, Category: it.category, Facts: it.facts,
		Links: it.links, Pages: pages(text), Filed: !it.inbox, Classify: im.mapping.Classify && !it.none,
	}
	name := or(d.Filename, path.Base(d.File))
	if d.Archive != "" && !strings.HasSuffix(strings.ToLower(d.File), ".pdf") {
		// Of an Office file, for example. Of a PDF we make our own.
		if a, err := im.source.reader(d.Archive); err == nil {
			defer func() { _ = a.Close() }()
			preset.ArchivePDF = a
		}
	}
	req := model.IngestRequest{
		Channel: im.channels[it.to.id], Tenant: it.to.id, Files: []model.IngestFile{{Name: name, Data: r}},
		Source: model.Source{Kind: model.SourceImport, From: it.mail}, Preset: preset,
	}
	if it.none {
		req.AIPolicy = model.AINone
	}
	if at, ok := parseTime(it.doc.Added, im.mapping.zone); ok {
		req.AddedAt = at
	}
	res, err := im.app.Services.Ingestor().Ingest(ctx, req)
	if err != nil {
		return "", "", err
	}
	if len(res.Items) != 1 {
		return "", "", fmt.Errorf("one file gave %d results", len(res.Items))
	}
	out := res.Items[0]
	return model.ID(or(string(out.DocumentID), string(out.DuplicateOf))), out.Error, nil
}

// pages splits the text where paperless kept the ends of pages.
func pages(text string) (list []string) {
	text = strings.ReplaceAll(strings.ToValidUTF8(text, ""), "\x00", "")
	if strings.TrimSpace(text) == "" {
		return nil // then it is recognized
	}
	for _, page := range strings.Split(text, "\f") {
		for len(page) > maxPage {
			cut := strings.LastIndexAny(page[:maxPage], " \n")
			for cut = max(cut, maxPage/2); !utf8.RuneStart(page[cut]); cut-- {
			}
			list = append(list, page[:cut])
			page = page[cut:]
		}
		list = append(list, page)
	}
	for len(list) > 1 && strings.TrimSpace(list[len(list)-1]) == "" {
		list = list[:len(list)-1]
	}
	return list
}

// share gives groups what they had. The triggers of shares do the rest. Nobody
// is notified of thousands of old documents.
func (im *importer) share(ctx context.Context, tx pgx.Tx, doc model.ID, it *item) error {
	for with, permission := range it.shares {
		tag, err := tx.Exec(ctx, `insert into shares (owner_tenant, document_id, target_tenant, permission) values ($1, $2, $3, $4) on conflict do nothing`,
			it.to.id, doc, with.id, string(permission))
		if err != nil {
			return err
		}
		if tag.RowsAffected() > 0 {
			if err := events.Audit(ctx, tx, it.to.id, doc, model.HistoryShared, map[string]any{"to": with.name, "permission": string(permission)}); err != nil {
				return err
			}
		}
	}
	return nil
}

// tighten applies a rule for "no AI" that was added after an earlier import.
func (im *importer) tighten(ctx context.Context, it *item, e earlier) error {
	if !it.none {
		return nil
	}
	return im.app.DB.Tx(as(ctx, e.tenant), func(ctx context.Context, tx pgx.Tx) error {
		var doc model.ID
		err := tx.QueryRow(ctx, `select id from documents where tenant_id = $1 and original_sha256 = $2 and ai_policy <> 'none'`, e.tenant, e.sum).Scan(&doc)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		im.note(listNoAI, it.doc.ID)
		if im.dryRun {
			return nil
		}
		return im.app.Services.Documents().SetAIPolicy(ctx, tx, doc, model.AINone)
	})
}

// vocabulary gives new tags the color and the parent they had.
func (im *importer) vocabulary(ctx context.Context) error {
	for tenant, used := range im.used {
		err := im.app.DB.Tx(as(ctx, tenant), func(ctx context.Context, tx pgx.Tx) error {
			for _, name := range slices.Sorted(maps.Keys(used)) {
				tag, ok := im.plan.vocabulary[name]
				if !ok {
					continue
				}
				if color := strings.ToLower(tag.Color); len(color) == 7 && color[0] == '#' && strings.Trim(color[1:], "0123456789abcdef") == "" {
					if _, err := tx.Exec(ctx, `update tags set color = $3 where tenant_id = $1 and lower(name) = lower($2) and color = $4`,
						tenant, name, color, defaultColor); err != nil {
						return err
					}
				}
				if tag.Parent == nil {
					continue
				}
				p := planner{source: im.source, m: im.mapping}
				parent := p.tagName(im.source.tags[*tag.Parent])
				if parent == "" || strings.EqualFold(parent, name) {
					continue
				}
				if _, err := tx.Exec(ctx, `insert into tags (tenant_id, name) values ($1, $2) on conflict do nothing`, tenant, parent); err != nil {
					return err
				}
				// Not if it would make a circle.
				if _, err := tx.Exec(ctx, `with recursive p as (select id from tags where tenant_id = $1 and lower(name) = lower($3)),
						up as (select id, parent_id from tags where tenant_id = $1 and id = (select id from p)
							union select t.id, t.parent_id from tags t join up on t.id = up.parent_id)
					update tags set parent_id = (select id from p) where tenant_id = $1 and lower(name) = lower($2) and parent_id is null
						and id not in (select id from up)`, tenant, name, parent); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// connect links documents with each other when both are there. Every link is
// made once, so that one that somebody deletes stays away.
func (im *importer) connect(ctx context.Context) error {
	items := make(map[int]*item, len(im.plan.items))
	for _, it := range im.plan.items {
		items[it.doc.ID] = it
	}
	for _, it := range im.plan.items {
		from, ok := im.done[fmt.Sprint(it.doc.ID)]
		if !ok || !from.finished {
			continue
		}
		for _, other := range it.documents {
			key := fmt.Sprintf("%s%d-%d", linkID, min(it.doc.ID, other), max(it.doc.ID, other))
			if im.links[key] || other == it.doc.ID {
				continue
			}
			to, linked := im.done[fmt.Sprint(other)]
			if linked = linked && to.finished; linked {
				im.links[key] = true
				if im.dryRun {
					linked = from.kept && to.kept && (from.tenant != to.tenant || from.sum != to.sum) && im.sees(from.tenant, to.tenant, items[other])
				} else {
					var err error
					if linked, err = im.link(ctx, from, to, key); err != nil {
						return fmt.Errorf("link from document %d to %d: %w", it.doc.ID, other, err)
					}
				}
			}
			if linked {
				im.report.linked++
				continue
			}
			im.report.unlinked++
			if have := im.report.lists[listLinks]; len(have) == 0 || have[len(have)-1] != it.doc.ID {
				im.note(listLinks, it.doc.ID)
			}
		}
	}
	return nil
}

// sees reports whether somebody will see a document of the import. it may be nil.
func (im *importer) sees(who, owner model.ID, it *item) bool {
	is := func(t tenant) bool { return t.id == who }
	if who == owner {
		return true
	}
	return it != nil && (slices.ContainsFunc(slices.Collect(maps.Keys(it.shares)), is) ||
		slices.ContainsFunc(it.tags, func(tag string) bool { return slices.ContainsFunc(im.shared[owner][strings.ToLower(tag)], is) }))
}

func (im *importer) link(ctx context.Context, from, to earlier, key string) (linked bool, err error) {
	find := func(e earlier) (id model.ID, err error) {
		err = im.app.DB.Tx(as(ctx, e.tenant), func(ctx context.Context, tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select id from documents where tenant_id = $1 and original_sha256 = $2 and status <> 'trashed'`, e.tenant, e.sum).Scan(&id)
		})
		if errors.Is(err, pgx.ErrNoRows) { // deleted or given away
			err = nil
		}
		return id, err
	}
	source, err := find(from)
	if err != nil || source == "" {
		return false, err
	}
	target, err := find(to)
	if err != nil || target == "" {
		return false, err
	}
	err = im.app.DB.Tx(as(ctx, from.tenant), func(ctx context.Context, tx pgx.Tx) error {
		if err := im.app.Services.Documents().AddLink(ctx, tx, source, model.Link{Kind: model.LinkDocument, TargetID: string(target)}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into import_items (tenant_id, source, external_id, sha256, finished_at) values ($1, $2, $3, $4, now()) on conflict do nothing`,
			from.tenant, im.mapping.Source, key, from.sum)
		return err
	})
	var refused *httpx.Error
	if errors.As(err, &refused) { // the owner of one may not see the other
		return false, nil
	}
	return err == nil, err
}
