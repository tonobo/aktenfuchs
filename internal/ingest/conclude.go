package ingest

import (
	"context"
	"errors"
	"net/mail"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/duplicates"
	"aktenfuchs/internal/events"
	"aktenfuchs/internal/ingest/clean"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/pdf"
	"aktenfuchs/internal/stacks"
)

const (
	sweepEvery = 10 * time.Minute
	sweepMax   = 200 // documents per tenant and round
	maxTries   = 10  // after giving up

	resumeEvery  = time.Minute // what waits for the permission or the cap
	resumeAtOnce = 10          // documents of a tenant on their way at a time

	// auto filing with "confident" wants at least this
	confidentEnough = 0.85
)

func (s *service) jobs() {
	r := s.app.Jobs
	r.Handle(jobProcess, jobs.HandlerOpts{Concurrency: processAtOnce, Timeout: time.Hour, OnDead: s.processDead}, s.process)
	r.Handle(jobClassify, jobs.HandlerOpts{Concurrency: max(1, min(classifyAtOnce, s.app.Config.JobWorkers-processAtOnce)), AsksAI: true, OnDead: s.classifyDead}, s.classify)
	r.Handle(jobEmbed, jobs.HandlerOpts{Concurrency: embedAtOnce, AsksAI: true, OnDead: s.embedDead}, s.embed)
	r.Every("ingest.sweep", sweepEvery, s.sweep)
	r.Every("ingest.resume", resumeEvery, s.resume)
}

// optional ignores that another module is missing.
func optional(err error) error {
	if errors.Is(err, app.ErrUnavailable) {
		return nil
	}
	return err
}

func (s *service) deadlines(ctx context.Context, tx pgx.Tx, id model.ID) error {
	return optional(s.app.Services.Deadlines().Derive(ctx, tx, id))
}

// conclude ends the job "process": it cuts the text into chunks, fills in what
// can be found out here, and hands over to the AI or into the inbox.
func (s *service) conclude(ctx context.Context, id model.ID, c *content) error {
	defer metrics.Since(s.app.Metrics.StepDuration.WithLabelValues("conclude"), time.Now())
	asks := false
	before := c
	var found content // the function can run twice
	err := s.retried(ctx, func(ctx context.Context, tx pgx.Tx) error {
		asks = false
		c := &found
		*c = *before
		d, err := load(ctx, tx, id, true)
		if err != nil {
			return err
		}
		if err := placeNote(ctx, tx, id); err != nil {
			return err
		}
		pages, err := readPages(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := writeChunks(ctx, tx, d.tenant, id, chunksOf(pages)); err != nil {
			return err
		}
		own := withoutPrivate(pages)
		text := joinPages(own)
		if err := s.fillLocally(ctx, tx, d, c, text); err != nil {
			return err
		}
		if c.file == nil && len(own) > 0 && !slices.Contains(sources(d.pages), sourceImport) {
			if _, err := tx.Exec(ctx, `update documents set page_count = $2 where id = $1`, id, len(own)); err != nil {
				return err
			}
		}
		var local bool
		if err := tx.QueryRow(ctx, `select coalesce((select local_pages <> '{}' from document_ingest where document_id = $1), false)`, id).Scan(&local); err != nil {
			return err
		}
		if c.problem == "" && unread(own) && !local {
			c.step, c.problem = model.StepOCR, model.ProblemOCRFailed
		}
		if c.problem == "" {
			if _, err := tx.Exec(ctx, `update document_ingest set tries = 0, tried_at = null where document_id = $1 and tries > 0`, id); err != nil {
				return err
			}
			if len(d.left) > 0 {
				c.step, c.problem = model.StepProcess, leftProblem(d.left)
			}
		}
		if _, err := tx.Exec(ctx, `update document_ingest set unconverted = case when $2 then unconverted + 1 else 0 end,
			unconverted_at = case when $2 then now() end where document_id = $1 and ($2 or unconverted > 0) and not $3`,
			id, c.later, c.problem == model.ProblemTooDemanding || c.dead); err != nil {
			return err
		}

		has, embeds, err := s.tenantAI(ctx, tx, d.tenant)
		if err != nil {
			return err
		}
		useful := has && !d.none() && d.status != model.StatusTrashed && d.status != model.StatusPart
		asks = useful && d.classify && !d.classified && strings.TrimSpace(text) != ""
		missing := false
		if useful && embeds {
			if err := tx.QueryRow(ctx, `select exists (select 1 from chunks c join documents d on d.id = c.document_id where c.document_id = $1 and c.embedding is null and `+embeddable+`)`, id).Scan(&missing); err != nil {
				return err
			}
		}
		local = local && !d.none() && d.status != model.StatusTrashed && d.status != model.StatusPart
		waits := ""
		if asks || missing || local {
			if waits, err = refusal(ctx, tx, d.tenant); err != nil {
				return err
			}
			if local && waits == "" { // there is room again, but the text is not the final one
				waits = app.WaitsCap
			}
		}
		if waits != "" {
			if c.problem == "" && (asks || local) {
				c.step, c.problem = model.StepClassify, waitingProblem(waits)
			}
			asks, missing = false, false
		}
		if err := setWaiting(ctx, tx, id, waits); err != nil {
			return err
		}
		if err := stacks.Later(ctx, tx, d.tenant); err != nil {
			return err
		}
		if err := duplicates.Later(ctx, tx, d.tenant, id); err != nil {
			return err
		}
		step, problem := "", ""
		switch {
		case c.problem != "":
			step, problem = c.step, c.problem
		case asks:
			step = model.StepClassify
		}
		// With text to ask about, the document waits for the answer unless a
		// problem has to be seen.
		wait := asks && problem == ""
		if _, err := tx.Exec(ctx, `update documents set processing_step = nullif($2, ''), processing_error = nullif($3, ''),
			status = case when status = 'processing' and not $4 then 'inbox' else status end where id = $1`, id, step, problem, wait); err != nil {
			return err
		}
		if asks {
			if err := enqueue(ctx, tx, jobClassify, d.tenant, id); err != nil {
				return err
			}
		}
		if missing {
			if err := enqueue(ctx, tx, jobEmbed, d.tenant, id); err != nil {
				return err
			}
		}
		return events.PublishDocument(ctx, tx, id)
	})
	if err != nil || asks {
		return err
	}
	return s.arrive(ctx, id, false)
}

func readPages(ctx context.Context, tx pgx.Tx, id model.ID) ([]storedPage, error) {
	rows, err := tx.Query(ctx, `select n, text, source, confidence, owner_only from pages where document_id = $1 order by n`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (p storedPage, err error) {
		return p, r.Scan(&p.n, &p.text, &p.source, &p.confidence, &p.private)
	})
}

// withoutPrivate returns the pages that a recipient of a share reads, too. All
// that is found out about a document comes from them, because title, facts, tags
// and deadlines are there for everybody who sees it.
func withoutPrivate(pages []storedPage) []storedPage {
	return slices.DeleteFunc(slices.Clone(pages), func(p storedPage) bool { return p.private })
}

func joinPages(pages []storedPage) string {
	texts := make([]string, len(pages))
	for i, p := range pages {
		texts[i] = p.text
	}
	return strings.Join(texts, "\n\n")
}

// unread reports that recognition failed on every page. A page that is just
// empty has no confidence; one that failed has 0.
func unread(pages []storedPage) bool {
	return len(pages) > 0 && !slices.ContainsFunc(pages, func(p storedPage) bool {
		return p.text != "" || p.confidence == nil || *p.confidence > 0
	})
}

// fillLocally sets the fields that need no AI. It is the whole result for
// documents without AI and a start for the others.
func (s *service) fillLocally(ctx context.Context, tx pgx.Tx, d *document, c *content, text string) error {
	before := d.lang
	set := func(field string, current *string, value string, by int) {
		if value != "" && d.auto.may(field, *current, by) {
			*current = value
			d.auto.note(field, value, by)
		}
	}
	set(fieldLang, &d.lang, guessLang(text), fromLocal)
	lang := orElse(d.lang, "de")
	date := string(d.date)

	subject := d.subject
	if c.mail != nil { // a mail within a mail has its own
		subject = c.mail.origin.subject
		set(fieldDate, &date, string(c.mail.origin.date), fromKnown)
	}
	set(fieldDate, &date, string(d.mailDate), fromMail)
	set(fieldTitle, &d.title, fallbackTitle(d.filename, subject, text), fromLocal)
	set(fieldDate, &date, string(guessDate(text, time.Now())), fromLocal)

	ibans := ibansIn(text)
	if inv := c.invoice; inv != nil {
		if inv.IBAN != "" && !slices.Contains(ibans, clean.IBAN(inv.IBAN)) {
			ibans = append(ibans, clean.IBAN(inv.IBAN))
		}
	}
	known, err := knownSender(ctx, tx, d.tenant, ibans, mailDomains(d.from))
	if err != nil {
		return err
	}
	if inv := c.invoice; inv != nil {
		if err := s.fillInvoice(ctx, tx, d, inv, lang, &date, known, set); err != nil {
			return err
		}
	} else {
		set(fieldCorrespondent, &d.sender, known, fromKnown)
	}
	if _, err := tx.Exec(ctx, `update documents set title = $2, doc_date = nullif($3, '')::date, lang = nullif($4, ''), correspondent_name = nullif($5, ''),
			has_einvoice = has_einvoice or $6, updated_at = case when $7 then now() else updated_at end where id = $1`,
		d.id, d.title, date, d.lang, d.sender, c.invoice != nil, before != d.lang); err != nil {
		return err
	}
	return saveMachine(ctx, tx, d)
}

func (s *service) fillInvoice(ctx context.Context, tx pgx.Tx, d *document, inv *model.EInvoice, lang string, date *string, known string,
	set func(field string, current *string, value string, by int)) error {
	seller := oneLine(inv.Seller.Name, 200)
	set(fieldCorrespondent, &d.sender, orElse(known, seller), fromEInvoice)
	if clean.Plausible(inv.IssueDate, 1990, time.Now().Year()+1) {
		set(fieldDate, date, string(inv.IssueDate), fromEInvoice)
	}
	word := map[bool][2]string{false: {"Rechnung", "Invoice"}, true: {"Gutschrift", "Credit note"}}[inv.CreditNote]
	title := word[0]
	if lang == "en" {
		title = word[1]
	}
	if n := oneLine(inv.Number, 60); n != "" {
		title += " " + n
	}
	if seller != "" {
		title += " – " + seller
	}
	set(fieldTitle, &d.title, oneLine(title, maxTitle), fromLocal) // the AI knows what it is about
	if d.hasEInvoice {
		return nil // a person may have changed the facts since
	}
	for _, f := range s.app.Services.EInvoice().Facts(inv) {
		if f, ok := clean.Fact(f, ""); ok {
			f.Source = model.FactFromEInvoice
			if err := writeFact(ctx, tx, d.id, f); err != nil {
				return err
			}
			d.auto.noteFact(f.Key)
		}
	}
	return s.deadlines(ctx, tx, d.id)
}

func (m *machine) noteFact(key string) {
	if !slices.Contains(m.Facts, key) {
		m.Facts = append(m.Facts, key)
	}
}

func saveMachine(ctx context.Context, tx pgx.Tx, d *document) error {
	_, err := tx.Exec(ctx, `insert into document_ingest (document_id, auto) values ($1, $2::jsonb)
		on conflict (document_id) do update set auto = excluded.auto`, d.id, db.JSON(d.auto))
	return err
}

// mailDomains returns the domain of a sender and the ones above it.
func mailDomains(from string) (out []string) {
	address := from
	if a, err := mail.ParseAddress(from); err == nil {
		address = a.Address
	}
	_, domain, ok := strings.Cut(strings.ToLower(strings.Trim(address, "<> ")), "@")
	if !ok {
		return nil
	}
	for strings.Contains(domain, ".") {
		out = append(out, domain)
		_, domain, _ = strings.Cut(domain, ".")
	}
	return out
}

// knownSender finds the one correspondent that has an IBAN of the document, or
// else the domain of the mail.
func knownSender(ctx context.Context, tx pgx.Tx, tenant model.ID, ibans, domains []string) (string, error) {
	for _, q := range []struct {
		sql    string
		values []string
	}{
		{`select name from correspondents c where tenant_id = $1 and exists (select 1 from unnest(c.ibans) x
			where upper(regexp_replace(x, '\s', '', 'g')) = any ($2::text[])) limit 2`, ibans},
		{`select name from correspondents c where tenant_id = $1 and exists (select 1 from unnest(c.email_domains) x
			where ltrim(lower(btrim(x)), '@') = any ($2::text[])) limit 2`, domains},
	} {
		if len(q.values) == 0 {
			continue
		}
		rows, err := tx.Query(ctx, q.sql, tenant, q.values)
		if err != nil {
			return "", err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return "", err
		}
		if len(names) == 1 {
			return names[0], nil
		}
	}
	return "", nil
}

// arrive is the end of the way in, once per document: it is filed if the
// channel says so, or people are told that it waits. confident is what the AI
// thinks of its answer.
func (s *service) arrive(ctx context.Context, id model.ID, confident bool) (err error) {
	var d *document
	auto := string(model.AutoFileOff)
	arrived := false
	var took *float64 // nil if the id holds no time
	begin := func(ctx context.Context, tx pgx.Tx) (first bool, err error) {
		if d, err = load(ctx, tx, id, true); err != nil {
			return false, err
		}
		if d.status != model.StatusInbox {
			return false, nil
		}
		if err := tx.QueryRow(ctx, `select case when app_ordered($1) is not null then 'always'
			else coalesce((select c.auto_file from documents d join channels c on c.id = d.channel_id where d.id = $1), 'off') end`, id). // chosen by a person
			Scan(&auto); err != nil {
			return false, err
		}
		// The id holds the time it was made; added_at can come from elsewhere.
		err = tx.QueryRow(ctx, `insert into document_ingest as i (document_id, arrived_at) values ($1, now())
			on conflict (document_id) do update set arrived_at = now() where i.arrived_at is null
			returning extract(epoch from now() - uuid_extract_timestamp(document_id))::float8`, id).Scan(&took)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		arrived = err == nil
		return arrived, err
	}
	defer func() {
		if err == nil && arrived && took != nil {
			s.app.Metrics.Ready.WithLabelValues(string(d.source)).Observe(max(0, *took))
		}
	}()
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		first, err := begin(ctx, tx)
		if err != nil || !first {
			return err
		}
		// A person has filed all that it was made of, so the answer of the AI decides
		// nothing. It is for once: who takes it out again means it.
		if tag, err := tx.Exec(ctx, `update document_ingest set file_after = false where document_id = $1 and file_after`, id); err != nil {
			return err
		} else if tag.RowsAffected() > 0 {
			return s.app.Services.Documents().File(ctx, tx, id, true)
		}
		// Without the permission it is as if there were no AI.
		if auto == string(model.AutoFileAlways) && (d.problem == "" || d.problem == model.ProblemAINotAllowed) ||
			auto == string(model.AutoFileConfident) && confident && d.problem == "" {
			return s.app.Services.Documents().File(ctx, tx, id, true)
		}
		return s.waits(ctx, tx, d, auto)
	})
	if err == nil || ctx.Err() != nil || errors.Is(err, errMoved) {
		return err
	}
	s.log.ErrorContext(ctx, "cannot file a document by itself", "document", id, "err", err)
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		first, err := begin(ctx, tx)
		if err != nil || !first {
			return err
		}
		return s.waits(ctx, tx, d, auto)
	})
}

// waits tells people about a document in the inbox. Whoever has just uploaded
// it knows.
func (s *service) waits(ctx context.Context, tx pgx.Tx, d *document, auto string) error {
	if auto == string(model.AutoFileConfident) && d.problem == "" {
		if _, err := tx.Exec(ctx, `insert into document_suggestions (document_id, kind, reason) values ($1, 'auto_file_skipped', $2) on conflict do nothing`,
			d.id, model.ReasonLowConfidence); err != nil {
			return err
		}
		if err := events.PublishDocument(ctx, tx, d.id); err != nil {
			return err
		}
	}
	unreadable := slices.Contains([]string{model.ProblemPDFBroken, model.ProblemPDFEncrypted, model.ProblemEmpty, model.ProblemUnsupported}, d.problem)
	if d.source == model.SourceImport || byHand(d.source) && !unreadable {
		return nil
	}
	var count int
	if err := tx.QueryRow(ctx, `select count(*) from documents where tenant_id = $1 and status in ('inbox', 'processing')`, d.tenant).Scan(&count); err != nil {
		return err
	}
	n := model.Notification{Kind: model.NotifyInbox, Tenant: d.tenant, Document: d.id, Href: "/inbox", DedupeKey: "inbox:" + string(d.tenant),
		Params: map[string]any{"title": d.title, "count": count}}
	if unreadable {
		n.Kind, n.Href, n.DedupeKey = model.NotifyFailed, "/documents/"+string(d.id), "failed:"+string(d.id)
		n.Params = map[string]any{"title": d.title}
	}
	return optional(s.app.Services.Notifier().Notify(ctx, tx, n))
}

// gaveUp counts, so that the sweep tries again with growing pauses.
func (s *service) gaveUp(ctx context.Context, id model.ID) error {
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into document_ingest as i (document_id, tries, tried_at) values ($1, 1, now())
			on conflict (document_id) do update set tries = i.tries + 1, tried_at = now()`, id)
		return err
	})
}

// gaveUpNearly leaves the sweep one more try.
func (s *service) gaveUpNearly(ctx context.Context, id model.ID) error {
	if err := s.gaveUp(ctx, id); err != nil {
		return err
	}
	return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update document_ingest set tries = greatest(tries, $2) where document_id = $1`, id, maxTries-1)
		return err
	})
}

// processDead shows what there is of a document that cannot be processed.
func (s *service) processDead(ctx context.Context, j jobs.Job, cause error) error {
	d, err := s.load(ctx, j.Document)
	if err != nil {
		return err
	}
	if err := s.gaveUp(ctx, d.id); err != nil {
		return err
	}
	c := &content{step: model.StepOCR, problem: d.problem, dead: true}
	switch {
	case c.problem == model.ProblemAIUnavailable, c.problem == model.ProblemOCRFailed:
	case errors.Is(cause, pdf.ErrBroken):
		c.step, c.problem = model.StepProcess, model.ProblemPDFBroken
	default: // e.g. a full disk; the sweep tries again
		c.step, c.problem = model.StepProcess, model.ProblemProcessing
	}
	return s.conclude(ctx, d.id, c)
}

func (s *service) classifyDead(ctx context.Context, j jobs.Job, cause error) error {
	gaveUp := s.gaveUp
	if errors.Is(cause, app.ErrAIUseless) { // another day, but only once
		gaveUp = s.gaveUpNearly
	}
	return errors.Join(gaveUp(ctx, j.Document), s.trouble(ctx, j.Document, model.StepClassify, model.ProblemAIUnavailable), s.arrive(ctx, j.Document, false))
}

func (s *service) embedDead(ctx context.Context, j jobs.Job, _ error) error {
	if err := s.gaveUp(ctx, j.Document); err != nil {
		return err
	}
	d, err := s.load(ctx, j.Document)
	if err != nil || d.problem != "" || d.status == model.StatusProcessing {
		return err
	}
	return s.trouble(ctx, d.id, model.StepEmbed, model.ProblemAIUnavailable)
}

// sweep finds documents that got stuck and starts their next step: after a long
// outage of a provider, with a new PDF password, back from the trash, or when
// AI was set up later.
func (s *service) sweep(ctx context.Context) error {
	return s.app.EachTenant(ctx, func(ctx context.Context, tenant model.ID) error {
		if err := s.lookAtOriginals(ctx, tenant); err != nil {
			return err
		}
		return s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
			has, embeds, err := s.tenantAI(ctx, tx, tenant)
			if err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `
				with idle as (
					select d.*, i.tries, i.classify, i.classified_at, i.tried_at, i.waits_since, coalesce(i.unconverted, 0) as i_unconverted,
						$5 and i.unconverted between 1 and $3 and i.unconverted_at < now() - make_interval(mins => least(10 * power(2, i.unconverted - 1), 1440)::int) as convert,
						coalesce(i.tries, 0) < $3 and coalesce(i.tried_at < now() - make_interval(hours => least(power(2, i.tries), 24)::int), true) as due
					from documents d left join document_ingest i on i.document_id = d.id
					where d.tenant_id = $1 and d.status not in ('trashed', 'part') and d.original_sha256 is not null
						and not exists (select 1 from jobs j where j.document_id = d.id and j.kind in ('process', 'classify', 'embed') and j.state in ('queued', 'running')))
				select id, case
						when processing_error = 'pdf_encrypted' then case when exists (select 1 from pdf_passwords p where p.tenant_id = $1
							and p.created_at > coalesce((select max(j.updated_at) from jobs j where j.document_id = idle.id and j.kind = 'process'), idle.added_at)) then 'process' end
						when processing_error = 'left_encrypted' and exists (select 1 from pdf_passwords p where p.tenant_id = $1
							and p.created_at > coalesce((select max(j.updated_at) from jobs j where j.document_id = idle.id and j.kind = 'process'), idle.added_at)) then 'process'
						when convert then 'process'
						when waits_since is not null then null -- see resume
						when not due then null
						when status = 'processing' and processing_step is distinct from 'classify' and added_at < now() - interval '5 minutes'
							or processing_step = 'ocr' and processing_error is not null
							or processing_error = 'processing_failed' and i_unconverted = 0 then 'process'
						when not $2 or ai_policy <> 'standard' or mime = 'message/rfc822' and app_mail_closed(id) or not exists (select 1 from chunks c where c.document_id = idle.id) then null
						when coalesce(classify, false) and classified_at is null and (status = 'processing' or status = 'inbox' or processing_error = 'ai_unavailable') then 'classify'
						when $6 and exists (select 1 from chunks c join documents d on d.id = c.document_id where d.id = idle.id and c.embedding is null and `+embeddable+`) then 'embed'
					end as next
				from idle order by next nulls last, added_at desc limit $4`, tenant, has, maxTries, sweepMax, s.app.Config.GotenbergURL != "", embeds)
			if err != nil {
				return err
			}
			type work struct {
				ID   model.ID
				Next *string
			}
			list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[work])
			if err != nil {
				return err
			}
			for _, w := range list {
				if w.Next == nil {
					break
				}
				if err := s.again(ctx, tx, *w.Next, tenant, w.ID); err != nil {
					return err
				}
			}
			return nil
		})
	})
}

// again revives the dead job of a document, so that no old failure stays on the
// list, or queues a new one.
func (s *service) again(ctx context.Context, tx pgx.Tx, kind string, tenant, id model.ID) error {
	tag, err := tx.Exec(ctx, `update jobs set state = 'queued', attempts = 0, run_at = now(), updated_at = now()
		where id = (select id from jobs where document_id = $1 and kind = $2 and state = 'dead' order by updated_at desc limit 1)`, id, kind)
	if err != nil || tag.RowsAffected() > 0 {
		return err
	}
	return enqueue(ctx, tx, kind, tenant, id)
}
