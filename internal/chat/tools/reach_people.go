package tools

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

const noteUnknownPerson = "There is nobody with this id to share with. Look at list_people first."

// reachPerson is somebody who can get documents: a person, a business or a group.
type reachPerson struct {
	ID      model.ID
	Name    string
	Kind    model.TenantKind
	Managed bool // others look after the archive of this person
	Edits   bool // the caller edits there
	Reads   bool // the caller reads there, and sees the members
	NoAI    bool // as far as the caller may know
	Self    bool // the caller's own archive
	Members []string
	Invited []string
	Login   bool
	Twins   bool     // somebody else has the same name
	Common  []string // groups and businesses where both are
}

// reachPeople loads those of ids that the user interface offers, see GET /directory.
func (b *Box) reachPeople(ctx context.Context, ids []model.ID) (out []reachPerson, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		const members = `array(select n.name from memberships m join app_directory_users() n on n.id = m.user_id
			where m.tenant_id = t.id and m.user_id <> app_user() and m.user_id is distinct from t.user_id and m.state = '`
		rows, err := tx.Query(ctx, `with there as (select t.* from app_directory() t where (t.kind <> 'virtual' or t.id = any (app_read_tenants()))
				and (t.user_id is null or t.user_id in (select id from app_directory_users())))
			select t.id, t.name, t.kind, t.id in (select app_managed_people()), t.id = any (app_edit_tenants()), t.id = any (app_read_tenants()),
				coalesce((select x.ai_policy_default = 'none' from tenants x where x.id = t.id), false), coalesce(t.user_id = app_user(), false),
				`+members+`active' order by lower(n.name), n.id), `+members+`pending' order by lower(n.name), n.id), t.user_id is not null,
				exists (select 1 from there x where x.id <> t.id and lower(btrim(x.name)) = lower(btrim(t.name))),
				array(select g.name from memberships m join there g on g.id = m.tenant_id where m.user_id = t.user_id and m.state = 'active' and g.id <> t.id order by lower(g.name), g.id)
			from there t where t.id = any ($1::uuid[])
			order by lower(t.name), t.id`, ids)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reachPerson])
		return err
	})
	return out, err
}

// reachPerson finds the one that a call names. The note is the same whether the
// id is wrong or belongs to somebody whom the person may not know.
func (b *Box) reachPerson(ctx context.Context, text string) (reachPerson, string, error) {
	id, err := model.ParseID(strings.TrimSpace(text))
	if err != nil {
		return reachPerson{}, noteUnknownPerson, nil
	}
	list, err := b.reachPeople(ctx, []model.ID{id})
	if err != nil || len(list) == 0 {
		return reachPerson{}, noteUnknownPerson, err
	}
	return list[0], "", nil
}

// audience says who stands behind a name.
func (c Call) audience(p reachPerson) (out []string) {
	name := c.quote(p.Name)
	if p.Twins { // anybody can give an archive the name of somebody else
		out = append(out, c.say("Den Namen "+name+" gibt es mehrfach, gemeint ist hier ", "There is more than one "+name+", this is ")+c.which(p)+".")
	}
	switch {
	case len(p.Members) > 0:
		out = append(out, c.say("Zugriff bei "+name+" haben: ", "With access at "+name+": ")+c.reachNames(p.Members)+".")
	case p.Reads: // nobody else
	case p.Managed:
		out = append(out, c.say("Wer das Archiv von "+name+" mitverwaltet, sieht es auch.", "Whoever helps to manage the archive of "+name+" sees it, too."))
	case p.Kind != model.TenantPerson:
		out = append(out, c.say("Das gilt für alle, die bei "+name+" Zugriff haben.", "This goes for everybody with access at "+name+"."))
	}
	if len(p.Invited) > 0 {
		out = append(out, c.say("Sobald sie die Einladung annehmen, auch: ", "Once they accept the invitation, also: ")+c.reachNames(p.Invited)+".")
	}
	return out
}

// which tells somebody from others with the same name.
func (c Call) which(p reachPerson) (s string) {
	switch {
	case p.Self:
		return c.say("dein eigenes Archiv", "your own archive")
	case p.Kind == model.TenantVirtual:
		return c.say("die Gruppe", "the group")
	case p.Kind == model.TenantBusiness:
		return c.say("das Gewerbe", "the business")
	case !p.Login && p.Edits:
		return c.say("das Archiv ohne eigene Anmeldung, das du mitverwaltest", "the archive without a login of its own that you help to manage")
	case !p.Login:
		return c.say("ein Archiv, das andere führen, ohne eigene Anmeldung", "an archive that others look after, without a login of its own")
	}
	s = c.say("die Person mit eigener Anmeldung", "the person with a login of their own")
	if len(p.Common) > 0 {
		s += c.say(", mit dir in ", ", with you in ") + c.reachNames(p.Common)
	}
	return s
}

func (c Call) reachNames(names []string) string {
	var out []string
	for _, n := range names {
		if q := c.quote(n); !slices.Contains(out, q) {
			out = append(out, q)
		}
	}
	return strings.Join(out, ", ")
}

// reachShare is an active share of a document, or of a part behind it.
type reachShare struct {
	ID         model.ID
	Document   model.ID
	Whole      model.ID // the document that the call names
	Target     model.ID
	Name       string
	Permission model.Permission
}

func (s reachShare) part() bool { return s.Document != s.Whole }

const (
	// Shares of documents, and of their parts those that end together with them:
	// see app_stack_unshared.
	sharesTogether = `with recursive x as (
		select s.id, s.document_id, s.document_id as whole, s.target_tenant, s.permission from shares s where s.document_id = any ($1::uuid[]) and s.revoked_at is null
		union all select s.id, s.document_id, x.whole, s.target_tenant, s.permission from x join documents p on p.part_of = x.document_id
			join shares s on s.document_id = p.id and s.target_tenant = x.target_tenant and s.revoked_at is null
			where not exists (select 1 from documents q where q.part_of = x.document_id and not exists (
				select 1 from shares y where y.document_id = q.id and y.target_tenant = x.target_tenant and y.revoked_at is null)))`
	// All shares of documents and their parts, which end with a move.
	sharesAll = `with recursive d as (select id, id as whole from documents where id = any ($1::uuid[])
			union all select p.id, d.whole from d join documents p on p.part_of = d.id),
		x as (select s.id, s.document_id, d.whole, s.target_tenant, s.permission from d join shares s on s.document_id = d.id and s.revoked_at is null)`
)

func (b *Box) reachShares(ctx context.Context, which string, docs []model.ID) (out []reachShare, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, which+` select x.id, x.document_id, x.whole, x.target_tenant, coalesce(t.name, ''), x.permission
			from x left join app_directory() t on t.id = x.target_tenant
			order by x.document_id <> x.whole, array_position($1::uuid[], x.whole), lower(t.name), x.id`, docs)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reachShare])
		return err
	})
	return out, err
}

func shareNames(shares []reachShare) (names []string) {
	for _, s := range shares {
		names = append(names, s.Name)
	}
	return names
}

// shareAgain makes ended shares anew: many at once where the route can do it,
// which it cannot for parts.
func shareAgain(shares []reachShare) (out []app.Request) {
	type group struct {
		target     model.ID
		permission model.Permission
	}
	var order []group
	ids := map[group][]model.ID{}
	for _, s := range shares {
		if s.part() {
			continue
		}
		g := group{s.Target, s.Permission}
		if ids[g] == nil {
			order = append(order, g)
		}
		ids[g] = append(ids[g], s.Document)
	}
	for _, g := range order {
		out = append(out, bulk(ids[g], "share", object{"tenantId": g.target, "permission": g.permission}))
	}
	for _, s := range shares {
		if s.part() {
			out = append(out, request("POST", "/shares", object{"subject": model.ShareOfDocument, "subjectId": s.Document, "targetTenantId": s.Target, "permission": s.Permission}))
		}
	}
	return out
}

// reachOffer is an open handover that the person's side has offered.
type reachOffer struct {
	ID       model.ID
	Document model.ID
	Target   model.ID
	Name     string
	WithMail bool
}

func (b *Box) reachOffers(ctx context.Context, docs []model.ID) (out []reachOffer, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select h.id, h.document_id, h.to_tenant, coalesce(t.name, ''), h.with_mail
			from handovers h left join app_directory() t on t.id = h.to_tenant
			where h.document_id = any ($1::uuid[]) and h.state = 'open' and h.from_tenant = any (app_edit_tenants()) order by array_position($1::uuid[], h.document_id)`, docs)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, pgx.RowToStructByPos[reachOffer])
		return err
	})
	return out, err
}
