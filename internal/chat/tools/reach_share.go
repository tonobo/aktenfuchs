package tools

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const reachMail = "message/rfc822"

func aboutShare(*Vocabulary, Scope) *model.ToolDef {
	return define(ShareDocuments, "Shares documents with somebody, changes or ends that, or gives documents to a new owner. list_people says with whom.", []string{"action", "document_ids"}, object{
		"action": oneOfArg("share; permission changes what somebody may do with documents that are shared already; unshare ends a share; "+
			"move gives documents at once to another archive that the person looks after; handover offers them to somebody else, who has to accept; withdraw takes such an offer back",
			"share", "permission", "unshare", "move", "handover", "withdraw"),
		"document_ids": documentsArg(),
		"person_id":    textArg("id from list_people: with whom, or the new owner. Not for withdraw. For unshare leave it out to end all shares, or the one by which the person got a document of somebody else"),
		"permission":   oneOfArg("for share and permission: read, or edit to let them change title, date, sender and values, too; default read", "read", "edit"),
		"with_mail":    object{"type": "boolean", "description": "for move and handover: the new owner also gets subject and text of the mail that a document came with; only if the person wants that"},
	})
}

type shareArgs struct {
	Action     string           `json:"action"`
	Documents  []string         `json:"document_ids"`
	Person     string           `json:"person_id"`
	Permission model.Permission `json:"permission"`
	WithMail   bool             `json:"with_mail"`
}

func planShare(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a shareArgs
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if a.Permission != "" && a.Permission != model.PermissionRead && a.Permission != model.PermissionEdit {
		return Plan{}, "permission must be read or edit.", nil
	}
	switch a.Action {
	case "unshare":
		return b.planUnshare(ctx, c, a)
	case "withdraw":
		return b.planWithdraw(ctx, c, a)
	case "share", "permission", "move", "handover":
	default:
		return Plan{}, noteAction("share", "permission", "unshare", "move", "handover", "withdraw"), nil
	}
	docs, note, err := b.reachOwn(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	to, note, err := b.reachPerson(ctx, a.Person)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	switch a.Action {
	case "share":
		return b.planNewShare(ctx, c, a, docs, to)
	case "permission":
		return b.planPermission(ctx, c, a, docs, to)
	case "move":
		return b.planMove(ctx, c, a, docs, to)
	}
	return b.planHandover(ctx, c, a, docs, to)
}

func (b *Box) planNewShare(ctx context.Context, c Call, a shareArgs, docs []model.Document, to reachPerson) (Plan, string, error) {
	if to.Self {
		return Plan{}, "This is the person's own archive. Choose somebody else.", nil
	}
	if a.Permission == "" {
		a.Permission = model.PermissionRead
	}
	shares, err := b.reachShares(ctx, sharesTogether, idsOf(docs))
	if err != nil {
		return Plan{}, "", err
	}
	had := map[model.ID]reachShare{}
	for _, s := range shares {
		if !s.part() && s.Target == to.ID {
			had[s.Document] = s
		}
	}
	// The route would give more to those who can only read so far, and not say so.
	var fresh, raised []model.Document
	for _, d := range docs {
		s, ok := had[d.ID]
		switch {
		case d.TenantID == to.ID:
		case !ok:
			fresh = append(fresh, d)
		case s.Permission == model.PermissionRead && a.Permission == model.PermissionEdit:
			raised = append(raised, d)
		}
	}
	changed := slices.Concat(fresh, raised)
	if len(changed) == 0 {
		return Plan{}, "They have these documents already. Nothing would change.", nil
	}
	p := Plan{Op: "share", Reach: ReachAsk, Documents: idsOf(changed), Calls: []app.Request{
		bulk(idsOf(changed), "share", object{"tenantId": to.ID, "permission": a.Permission}),
	}}
	var text []string
	if len(fresh) > 0 {
		text = append(text, c.titles(fresh)+reachCount(fresh, c.say(" wird mit ", " is shared with "), c.say(" werden mit ", " are shared with "))+c.quote(to.Name)+
			c.say(" geteilt, ", ", ")+c.right(a.Permission)+".")
	}
	if len(raised) > 0 {
		text = append(text, c.raises(raised, to))
	}
	if p.Facts, err = b.sights(ctx, sight{Tenant: to.ID, Right: string(a.Permission)}); err != nil {
		return Plan{}, "", err
	}
	p.Summary = strings.Join(slices.Concat(text, c.audience(to), c.wholeMail(changed)), " ")
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		done, made, err := sharedOf(answers[0])
		if err != nil {
			return nil, err
		}
		var out []app.Request
		for _, id := range made { // never a share from before
			out = append(out, request("DELETE", "/shares/"+string(id), nil))
		}
		for _, d := range raised {
			if slices.Contains(done, d.ID) {
				out = append(out, reachPermit(had[d.ID].ID, model.PermissionRead))
			}
		}
		return out, nil
	}
	return p, "", nil
}

func (c Call) right(p model.Permission) string {
	if p == model.PermissionEdit {
		return c.say("zum Lesen und zum Ändern von Titel, Datum, Absender und Angaben", "to read, and to change title, date, sender and values")
	}
	return c.say("nur zum Lesen", "only to read")
}

func (c Call) raises(docs []model.Document, to reachPerson) string {
	return c.quote(to.Name) + c.say(" darf bisher nur lesen und danach auch Titel, Datum, Absender und Angaben ändern: ", " can only read so far, and may then change title, date, sender and values, too: ") + c.titles(docs) + "."
}

// wholeMail warns of what nobody sees on the page of a document that is a mail.
func (c Call) wholeMail(docs []model.Document) []string {
	mails := slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool { return d.MIME != reachMail })
	if len(mails) == 0 {
		return nil
	}
	return []string{c.titles(mails) + reachCount(mails, c.say(" ist eine E-Mail und geht", " is a mail and goes along"), c.say(" sind E-Mails und gehen", " are mails and go along")) +
		c.say(" ganz mit, mit allen Kopfzeilen, auch Bcc, und allen Anhängen.", " as a whole, with all headers, also Bcc, and all attachments.")}
}

func reachPermit(share model.ID, p model.Permission) app.Request {
	return request("PATCH", "/shares/"+string(share), object{"permission": p})
}

func (b *Box) planPermission(ctx context.Context, c Call, a shareArgs, docs []model.Document, to reachPerson) (Plan, string, error) {
	if a.Permission == "" {
		return Plan{}, "Say which permission: read or edit.", nil
	}
	shares, err := b.reachShares(ctx, sharesTogether, idsOf(docs))
	if err != nil {
		return Plan{}, "", err
	}
	shares = slices.DeleteFunc(shares, func(s reachShare) bool { return s.Target != to.ID })
	shared := func(d model.Document, only bool) bool {
		return slices.ContainsFunc(shares, func(s reachShare) bool { return s.Document == d.ID && (!only || s.Permission != a.Permission) })
	}
	if without := reachIDs(docs, func(d model.Document) bool { return !shared(d, false) }); without != "" {
		return Plan{}, "These documents are not shared directly with them. Leave them out, or use action share: " + without + ".", nil
	}
	docs = slices.DeleteFunc(docs, func(d model.Document) bool { return !shared(d, true) })
	p := Plan{Op: "permission", Reach: ReachAsk, Documents: idsOf(docs)}
	var changed []reachShare
	for _, s := range shares {
		if !s.part() && s.Permission != a.Permission {
			changed = append(changed, s)
			p.Calls = append(p.Calls, reachPermit(s.ID, a.Permission))
		}
	}
	if len(docs) == 0 {
		return Plan{}, "", nil // nothing would change
	}
	if a.Permission == model.PermissionRead {
		p.Reach = ReachWide
		p.Summary = c.quote(to.Name) + c.say(" darf nur noch lesen und nicht mehr ändern: ", " may only read and no longer change: ") + c.titles(docs) + "."
	} else {
		p.Summary = c.raises(docs, to)
		if p.Facts, err = b.sights(ctx, sight{Tenant: to.ID, Right: string(a.Permission)}); err != nil {
			return Plan{}, "", err
		}
	}
	p.Summary = strings.Join(append([]string{p.Summary}, c.audience(to)...), " ")
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		var out []app.Request
		for _, s := range changed[:min(len(answers), len(changed))] {
			out = append(out, reachPermit(s.ID, s.Permission))
			// Taking a right on a stack takes it on the parts, too; giving it does not.
			for _, x := range shares {
				if x.part() && x.Whole == s.Document && x.Permission == model.PermissionEdit && a.Permission == model.PermissionRead {
					out = append(out, reachPermit(x.ID, x.Permission))
				}
			}
		}
		return out, nil
	}
	return p, "", nil
}

func (b *Box) planUnshare(ctx context.Context, c Call, a shareArgs) (Plan, string, error) {
	docs, note, err := b.targets(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	actor, _ := tenancy.For(ctx)
	foreign := slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool { return actor.CanEdit(d.TenantID) })
	if len(foreign) == len(docs) {
		return b.planLeave(ctx, c, docs)
	}
	if note := notOwn(ctx, docs); note != "" {
		return Plan{}, note, nil
	}
	shares, err := b.reachShares(ctx, sharesTogether, idsOf(docs))
	if err != nil {
		return Plan{}, "", err
	}
	if strings.TrimSpace(a.Person) != "" {
		id, err := model.ParseID(strings.TrimSpace(a.Person))
		if err != nil {
			return Plan{}, noteUnknownPerson, nil
		}
		shares = slices.DeleteFunc(shares, func(s reachShare) bool { return s.Target != id })
		if len(shares) == 0 {
			if _, note, err := b.reachPerson(ctx, a.Person); err != nil || note != "" {
				return Plan{}, note, err
			}
		}
	}
	direct := slices.DeleteFunc(slices.Clone(shares), reachShare.part)
	if len(direct) == 0 {
		return Plan{}, "These documents are not shared directly with them. What comes through a shared tag or channel can only be ended in the settings, under sharing.", nil
	}
	docs = slices.DeleteFunc(docs, func(d model.Document) bool {
		return !slices.ContainsFunc(direct, func(s reachShare) bool { return s.Document == d.ID })
	})
	p := Plan{Op: "unshare", Reach: ReachWide, Documents: idsOf(docs)}
	var text []string
	for _, group := range byTarget(direct) {
		of := slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool {
			return !slices.ContainsFunc(group, func(s reachShare) bool { return s.Document == d.ID })
		})
		text = append(text, c.titles(of)+reachCount(of, c.say(" ist nicht mehr mit ", " is no longer shared with "), c.say(" sind nicht mehr mit ", " are no longer shared with "))+c.quote(group[0].Name)+c.say(" geteilt.", "."))
		var still []model.Document
		for _, d := range of {
			if slices.ContainsFunc(d.Access.SharedVia, func(v model.SharedVia) bool {
				return v.TargetTenantID == group[0].Target && !slices.ContainsFunc(direct, func(s reachShare) bool { return s.ID == v.ShareID })
			}) {
				still = append(still, d)
			}
		}
		if len(still) > 0 {
			text = append(text, c.quote(group[0].Name)+c.say(" sieht wegen eines geteilten Tags oder Eingangs aber weiterhin: ", " still sees, because of a shared tag or channel: ")+c.titles(still)+".")
		}
	}
	p.Summary = strings.Join(text, " ")
	for _, s := range direct {
		p.Calls = append(p.Calls, request("DELETE", "/shares/"+string(s.ID), nil))
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		ended := direct[:min(len(answers), len(direct))]
		return shareAgain(slices.DeleteFunc(slices.Clone(shares), func(s reachShare) bool {
			return !slices.ContainsFunc(ended, func(e reachShare) bool { return e.Document == s.Whole && e.Target == s.Target })
		})), nil
	}
	return p, "", nil
}

func byTarget(shares []reachShare) (out [][]reachShare) {
	for _, s := range shares {
		i := slices.IndexFunc(out, func(g []reachShare) bool { return g[0].Target == s.Target })
		if i < 0 {
			out = append(out, []reachShare{s})
			continue
		}
		out[i] = append(out[i], s)
	}
	return out
}

// planLeave ends shares that the person has got. Only the owner can make them
// again.
func (b *Box) planLeave(ctx context.Context, c Call, docs []model.Document) (Plan, string, error) {
	type got struct {
		ID, Document model.ID
		Group        string // empty for the person alone
	}
	var list []got
	if err := b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select s.id, s.document_id, case when t.user_id is distinct from app_user() then t.name else '' end from shares s join tenants t on t.id = s.target_tenant
			where s.document_id = any ($1::uuid[]) and s.revoked_at is null and s.target_tenant = any (app_edit_tenants())
			order by array_position($1::uuid[], s.document_id), lower(t.name), s.id`, idsOf(docs))
		if err != nil {
			return err
		}
		list, err = pgx.CollectRows(rows, pgx.RowToStructByPos[got])
		return err
	}); err != nil {
		return Plan{}, "", err
	}
	if without := reachIDs(docs, func(d model.Document) bool {
		return !slices.ContainsFunc(list, func(g got) bool { return g.Document == d.ID })
	}); without != "" {
		return Plan{}, "These documents belong to others, and the person cannot end how they are shared. Leave them out: " + without + ".", nil
	}
	p := Plan{Op: "unshare", Reach: ReachAsk, Documents: idsOf(docs)}
	var groups, owners []string
	for _, g := range list {
		p.Calls = append(p.Calls, request("DELETE", "/shares/"+string(g.ID), nil))
		if g.Group != "" {
			groups = append(groups, g.Group)
		}
	}
	for _, d := range docs {
		owners = append(owners, d.TenantName)
	}
	p.Summary = reachCount(docs, c.say("Die Freigabe für dich endet: ", "The share with you ends: "), c.say("Die Freigaben für dich enden: ", "The shares with you end: ")) + c.titles(docs) + "."
	if len(groups) > 0 {
		p.Summary += c.say(" Das gilt für alle in ", " This goes for everybody in ") + c.reachNames(groups) + "."
	}
	p.Summary += c.say(" Rückgängig machen kannst du das nicht. Neu teilen kann das nur: ", " You cannot undo this. Only the owner can share again: ") + c.reachNames(owners) + "."
	return p, "", nil
}
