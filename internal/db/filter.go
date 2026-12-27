package db

import (
	"strconv"
	"strings"

	"aktenfuchs/internal/model"
)

// Args collects query parameters.
type Args []any

// Add appends v and returns its placeholder.
func (a *Args) Add(v any) string {
	*a = append(*a, v)
	return "$" + strconv.Itoa(len(*a))
}

// WithoutAI is true for documents that the AI which answers must not see: those
// without AI, mails of which a part is without AI, and those of AIClosed.
func WithoutAI(f model.DocumentFilter, args *Args) string {
	const none = "d.ai_policy = 'none' or d.mime = 'message/rfc822' and app_mail_closed(d.id)"
	if len(f.AIClosed) == 0 {
		return "(" + none + ")"
	}
	return "(" + none + " or d.tenant_id = any (" + args.Add(f.AIClosed) + "::uuid[]))"
}

// Shown is the condition for "documents d" in everything that lists, counts or
// sums: neither in the trash nor a part of a stack that the reader sees as a
// whole. Somebody with whom only a part was shared still sees that part.
const Shown = "(d.status <> 'trashed' and (d.part_of is null or " + Alone + "))"

// Alone is true for a part "d" of a stack that the reader does not see.
const Alone = "not exists (select 1 from documents whole where whole.id = d.part_of)"

// Status is that of "documents d" for the reader: they need not know that a
// document is part of something else that they do not see.
const Status = "case when d.part_of is not null and " + Alone + " then d.part_from else d.status end"

// DocumentWhere returns the condition for f on a query over "documents d". It
// is never empty. Row-level security applies on top.
func DocumentWhere(f model.DocumentFilter, args *Args) string {
	var c []string
	add := func(s ...string) { c = append(c, strings.Join(s, "")) }

	switch {
	case f.Status == model.StatusInbox: // what is being processed is on its way there
		add("(d.status in ('inbox', 'processing') or d.part_from = 'inbox' and ", Alone, ")")
	case f.Status == model.StatusFiled:
		add("(d.status = 'filed' or d.part_from = 'filed' and ", Alone, ")")
	case f.Status != "":
		add("d.status = ", args.Add(string(f.Status)))
	default:
		add(Shown)
	}
	if f.Tenant != "" {
		add("d.tenant_id = ", args.Add(f.Tenant), "::uuid")
	}
	for _, t := range f.Tags {
		add("exists (select 1 from document_tags ft where ft.document_id = d.id and ft.state = 'confirmed' and ft.tag_id = ", args.Add(t), "::uuid)")
	}
	if f.Correspondent != "" {
		p := args.Add(f.Correspondent)
		add("(d.correspondent_id = ", p, "::uuid or lower(d.correspondent_name) = (select lower(fc.name) from correspondents fc where fc.id = ", p, "::uuid))")
	}
	if f.Category != "" {
		p := args.Add(f.Category)
		add("(exists (select 1 from document_categories fo where fo.document_id = d.id and fo.category_id = ", p, "::uuid)",
			" or (not exists (select 1 from document_categories fo where fo.document_id = d.id)",
			" and (d.category_id = ", p, "::uuid or exists (select 1 from categories fc where fc.id = ", p,
			"::uuid and (fc.key = d.category_key or lower(fc.name) = lower(d.category_name))))))")
	}
	if f.From != "" {
		add("coalesce(d.doc_date, d.added_at::date) >= ", args.Add(string(f.From)), "::date")
	}
	if f.To != "" {
		add("coalesce(d.doc_date, d.added_at::date) <= ", args.Add(string(f.To)), "::date")
	}
	if f.AmountMin != "" || f.AmountMax != "" {
		s := "exists (select 1 from facts ff where ff.document_id = d.id and ff.key = 'gross'"
		if f.AmountMin != "" {
			s += " and ff.num >= " + args.Add(f.AmountMin) + "::numeric"
		}
		if f.AmountMax != "" {
			s += " and ff.num <= " + args.Add(f.AmountMax) + "::numeric"
		}
		add(s, ")")
	}
	if f.MIME != "" {
		add("starts_with(d.mime, ", args.Add(f.MIME), "::text)")
	}
	if f.Source != "" {
		add("d.source_kind = ", args.Add(string(f.Source)))
	}
	if f.Own {
		add("d.tenant_id = any ((select app_read_tenants())::uuid[])")
	}
	switch f.Shared {
	case model.SharedWithMe:
		add("d.tenant_id <> all ((select app_read_tenants())::uuid[])")
	case model.SharedByMe:
		add("d.tenant_id = any ((select app_read_tenants())::uuid[]) and exists (select 1 from document_grants fg where fg.document_id = d.id)")
	}
	if f.AI != "" {
		add("d.ai_policy = ", args.Add(string(f.AI)))
	}
	if f.ForAI {
		add("not ", WithoutAI(f, args))
	}
	if f.IDs != nil {
		add("d.id = any (", args.Add(f.IDs), "::uuid[])")
	}
	return "(" + strings.Join(c, " and ") + ")"
}
