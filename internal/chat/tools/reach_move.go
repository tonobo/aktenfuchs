package tools

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

const maxOffered = 20 // documents of one handover, each with its own message to the other side

// sharedOf reads the answer to a bulk share: what worked, and the new shares.
func sharedOf(answer []byte) (done, made []model.ID, err error) {
	var r model.BulkResult
	err = json.Unmarshal(answer, &r)
	return r.OK, r.ShareIDs, err
}

// along is what a new owner gets or ends that nobody would think of.
type reachAlong struct {
	Reminders bool       // of the old owner, they are deleted
	Bookings  bool       // links to a bank account, too
	Cut       bool       // pages were taken out that are still in the original
	Strange   []model.ID // documents that others than today will read
}

func (b *Box) reachAlong(ctx context.Context, docs []model.ID, to model.ID) (a reachAlong, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// Nobody knows who reads the archives of others, so there everybody is new.
		return tx.QueryRow(ctx, `select exists (select 1 from deadlines x join documents d on d.id = x.document_id and d.tenant_id = x.tenant_id where d.id = any ($1::uuid[]) and not x.derived),
				exists (select 1 from links where document_id = any ($1::uuid[]) and kind = 'firefly'),
				exists (select 1 from audit_log where document_id = any ($1::uuid[]) and action = $3),
				array(select d.id from documents d where d.id = any ($1::uuid[]) and (not $2::uuid = any (app_read_tenants()) or exists (
					select 1 from memberships m where m.tenant_id = $2::uuid and m.state = 'active' and not exists (
						select 1 from memberships o where o.tenant_id = d.tenant_id and o.user_id = m.user_id and o.state = 'active'))))`,
			docs, to, model.HistoryPagesChanged).Scan(&a.Reminders, &a.Bookings, &a.Cut, &a.Strange)
	})
	return a, err
}

// tell describes it. attached reports whether a mail could go along.
func (a reachAlong) tell(c Call, docs []model.Document, to reachPerson, withMail bool) (out []string, attached bool) {
	name := c.quote(to.Name)
	strange := slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool { return !slices.Contains(a.Strange, d.ID) })
	attached = slices.ContainsFunc(strange, func(d model.Document) bool {
		return d.MIME != reachMail && (d.Source.From != "" || d.Source.Subject != "" || d.Source.MessageID != "")
	})
	switch {
	case attached && withMail:
		out = append(out, c.say("Betreff und Text der E-Mail dazu gehen mit, die liest dann auch "+name+".", "Subject and text of the mail it came with go along, "+name+" can read them then."))
	case attached:
		out = append(out, c.say("Betreff und Text der E-Mail dazu gehen nicht mit.", "Subject and text of the mail it came with do not go along."))
	}
	out = append(out, c.wholeMail(strange)...)
	if a.Cut {
		out = append(out, reachCount(docs, c.say("Auch das Original geht mit, mit den Seiten, die gelöscht oder gedreht wurden.", "The original goes along, too, with the pages that were deleted or turned."),
			c.say("Auch die Originale gehen mit, mit den Seiten, die gelöscht oder gedreht wurden.", "The originals go along, too, with the pages that were deleted or turned.")))
	}
	if a.Reminders {
		out = append(out, c.say("Eigene Erinnerungen daran werden dabei gelöscht und kommen nicht wieder.", "Your own reminders of it are deleted then and do not come back."))
	}
	if a.Bookings {
		out = append(out, c.say("Verknüpfungen mit Buchungen in Firefly werden dabei gelöscht und kommen nicht wieder.", "Links to bookings in Firefly are deleted then and do not come back."))
	}
	return out, attached
}

// newOwner are the Facts of a move or an offer: who reads the documents then, and
// what is lost or goes along.
func (b *Box) newOwner(ctx context.Context, to reachPerson, a reachAlong) ([]string, error) {
	facts, err := b.sights(ctx, sight{Tenant: to.ID, Right: rightOwn})
	for what, there := range map[string]bool{"original": a.Cut, "reminders": a.Reminders, "bookings": a.Bookings} {
		if there {
			facts = append(facts, what)
		}
	}
	return sorted(facts), err
}

// offersEnd tells that offers are withdrawn, without the end of the sentence.
func (c Call) offersEnd(offers []reachOffer, forGood bool) string {
	var to []string
	for _, o := range offers {
		to = append(to, o.Name)
	}
	names := c.reachNames(to)
	if len(offers) == 1 {
		s := c.say("Die angebotene Übergabe an "+names+" wird zurückgezogen", "The handover offered to "+names+" is withdrawn")
		if forGood {
			s += c.say(" und kommt auch mit „Rückgängig“ nicht wieder", ", and undo does not bring it back")
		}
		return s
	}
	s := c.say("Die angebotenen Übergaben an "+names+" werden zurückgezogen", "The handovers offered to "+names+" are withdrawn")
	if forGood {
		s += c.say(" und kommen auch mit „Rückgängig“ nicht wieder", ", and undo does not bring them back")
	}
	return s
}

func (b *Box) planMove(ctx context.Context, c Call, a shareArgs, docs []model.Document, to reachPerson) (Plan, string, error) {
	switch {
	case to.Kind == model.TenantVirtual:
		return Plan{}, "A group cannot own documents. Share them with it instead.", nil
	case !to.Edits:
		return Plan{}, "The person cannot put documents there. Use action handover to offer them.", nil
	}
	docs = slices.DeleteFunc(docs, func(d model.Document) bool { return d.TenantID == to.ID })
	if len(docs) == 0 {
		return Plan{}, "These documents are there already.", nil
	}
	ids := idsOf(docs)
	shares, err := b.reachShares(ctx, sharesAll, ids)
	if err != nil {
		return Plan{}, "", err
	}
	offers, err := b.reachOffers(ctx, ids)
	if err != nil {
		return Plan{}, "", err
	}
	more, err := b.reachAlong(ctx, ids, to.ID)
	if err != nil {
		return Plan{}, "", err
	}
	text := []string{c.titles(docs) + reachCount(docs, c.say(" gehört dann ", " then belongs to "), c.say(" gehören dann ", " then belong to ")) + c.quote(to.Name) +
		c.say(" und zieht sofort dorthin um. Du hast dort weiter Zugriff.", " and moves there at once. You keep your access there.")}
	if len(docs) > 1 {
		text[0] = strings.Replace(strings.Replace(text[0], " und zieht ", " und ziehen ", 1), " and moves ", " and move ", 1)
	}
	text = append(text, c.audience(to)...)
	if len(shares) > 0 {
		text = append(text, reachCount(docs, c.say("Es wird nicht mehr geteilt mit: ", "No longer shared with: "), c.say("Sie werden nicht mehr geteilt mit: ", "No longer shared with: "))+c.reachNames(shareNames(shares))+".")
	}
	if len(offers) > 0 {
		text = append(text, c.offersEnd(offers, true)+".")
	}
	told, attached := more.tell(c, docs, to, a.WithMail)
	text = append(text, told...)
	if to.NoAI {
		text = append(text, c.quote(to.Name)+reachCount(docs, c.say(" ist ohne KI, deshalb sehe ich es danach nicht mehr.", " is without AI, so I cannot see it any more afterwards."), c.say(" ist ohne KI, deshalb sehe ich sie danach nicht mehr.", " is without AI, so I cannot see them any more afterwards.")))
	}
	p := Plan{Op: "move", Reach: ReachAsk, Documents: ids, Summary: strings.Join(text, " "),
		Calls: []app.Request{bulk(ids, "move", object{"tenantId": to.ID, "withMail": a.WithMail && attached})}}
	if p.Facts, err = b.newOwner(ctx, to, more); err != nil {
		return Plan{}, "", err
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		moved, err := doneOf(answers[0])
		if err != nil {
			return nil, err
		}
		back := slices.DeleteFunc(slices.Clone(docs), func(d model.Document) bool { return !slices.Contains(moved, d.ID) })
		return reachMoveBack(back, slices.DeleteFunc(slices.Clone(shares), func(s reachShare) bool { return !slices.Contains(moved, s.Whole) }), to.NoAI), nil
	}
	return p, "", nil
}

// reachMoveBack brings documents back to their owners. A move ends shares, makes
// suggestions of tags that share, leaves out a category that the new owner does
// not have, and closes documents in an archive without AI.
func reachMoveBack(docs []model.Document, shares []reachShare, closed bool) (out []app.Request) {
	var owners, tags []model.ID
	owned, tagged := map[model.ID][]model.ID{}, map[model.ID][]model.ID{}
	for _, d := range docs {
		if owned[d.TenantID] == nil {
			owners = append(owners, d.TenantID)
		}
		owned[d.TenantID] = append(owned[d.TenantID], d.ID)
		for _, t := range d.Tags {
			if tagged[t.ID] == nil {
				tags = append(tags, t.ID)
			}
			tagged[t.ID] = append(tagged[t.ID], d.ID)
		}
	}
	for _, t := range owners {
		out = append(out, bulk(owned[t], "move", object{"tenantId": t, "withMail": true}))
	}
	if closed && len(docs) > 0 {
		out = append(out, bulk(idsOf(docs), "aiPolicy", object{"aiPolicy": model.AIStandard}))
	}
	for _, t := range tags {
		out = append(out, bulk(tagged[t], "addTags", object{"tagIds": []model.ID{t}}))
	}
	// Last, because it ends here if the person has chosen another category since.
	out = append(out, shareAgain(shares)...)
	for _, d := range docs {
		if d.Category != nil && d.Category.ID != nil && d.Category.Key == nil {
			out = append(out, request("PATCH", "/documents/"+string(d.ID), object{"categoryId": *d.Category.ID, "was": object{"categoryId": nil}}))
		}
	}
	return out
}

func (b *Box) planHandover(ctx context.Context, c Call, a shareArgs, docs []model.Document, to reachPerson) (Plan, string, error) {
	switch {
	case to.Kind == model.TenantVirtual:
		return Plan{}, "A group cannot own documents. Share them with it instead.", nil
	case to.Edits:
		return Plan{}, "The person looks after that archive. Use action move, nobody has to accept.", nil
	case len(docs) > maxOffered:
		return Plan{}, "At most " + strconv.Itoa(maxOffered) + " documents can be offered at once.", nil
	}
	ids := idsOf(docs)
	offers, err := b.reachOffers(ctx, ids)
	if err != nil {
		return Plan{}, "", err
	}
	if offered := reachIDs(docs, func(d model.Document) bool {
		return slices.ContainsFunc(offers, func(o reachOffer) bool { return o.Document == d.ID })
	}); offered != "" {
		return Plan{}, "These documents are on offer already. Use action withdraw first, or leave them out: " + offered + ".", nil
	}
	shares, err := b.reachShares(ctx, sharesAll, ids)
	if err != nil {
		return Plan{}, "", err
	}
	more, err := b.reachAlong(ctx, ids, to.ID)
	if err != nil {
		return Plan{}, "", err
	}
	name := c.quote(to.Name)
	text := []string{
		name + reachCount(docs, c.say(" bekommt angeboten und sieht schon jetzt den Titel: ", " is offered, and sees the title already now: "), c.say(" bekommt angeboten und sieht schon jetzt die Titel: ", " is offered, and sees the titles already now: ")) + c.titles(docs) + ".",
		c.say("Bis zur Annahme bleibt alles, wie es ist. Danach gehört alles davon "+name+", ", "Until this is accepted everything stays as it is. After that all of it belongs to "+name+", "),
	}
	if to.Reads {
		text[1] += reachCount(docs, c.say("und du kannst es dort nur noch lesen.", "and you can only read it there."), c.say("und du kannst sie dort nur noch lesen.", "and you can only read them there."))
	} else {
		text[1] += c.say("und du behältst keinen Zugriff.", "and you keep no access.")
	}
	text = append(text, c.audience(to)...)
	if len(shares) > 0 {
		text = append(text, reachCount(docs, c.say("Mit der Annahme wird es nicht mehr geteilt mit: ", "Once accepted, no longer shared with: "), c.say("Mit der Annahme werden sie nicht mehr geteilt mit: ", "Once accepted, no longer shared with: "))+c.reachNames(shareNames(shares))+".")
	}
	told, attached := more.tell(c, docs, to, a.WithMail)
	p := Plan{Op: "handover", Reach: ReachAsk, Documents: ids, Summary: strings.Join(append(text, told...), " ")}
	if p.Facts, err = b.newOwner(ctx, to, more); err != nil {
		return Plan{}, "", err
	}
	for _, d := range docs {
		p.Calls = append(p.Calls, reachOfferTo(d.ID, to.ID, a.WithMail && attached))
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		var out []app.Request
		for _, answer := range answers {
			var h model.Handover
			if err := json.Unmarshal(answer, &h); err != nil {
				return out, err
			}
			out = append(out, request("DELETE", "/handovers/"+string(h.ID), nil))
		}
		return out, nil
	}
	return p, "", nil
}

func reachOfferTo(document, to model.ID, withMail bool) app.Request {
	return request("POST", "/documents/"+string(document)+"/handover", object{"tenantId": to, "withMail": withMail})
}

func (b *Box) planWithdraw(ctx context.Context, c Call, a shareArgs) (Plan, string, error) {
	docs, note, err := b.reachOwn(ctx, c.Scope, a.Documents)
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	offers, err := b.reachOffers(ctx, idsOf(docs))
	if err != nil {
		return Plan{}, "", err
	}
	if len(offers) == 0 {
		return Plan{}, "None of these documents is on offer to somebody.", nil
	}
	docs = slices.DeleteFunc(docs, func(d model.Document) bool {
		return !slices.ContainsFunc(offers, func(o reachOffer) bool { return o.Document == d.ID })
	})
	p := Plan{Op: "withdraw", Reach: ReachWide, Documents: idsOf(docs)}
	for _, o := range offers {
		p.Calls = append(p.Calls, request("DELETE", "/handovers/"+string(o.ID), nil))
	}
	p.Summary = c.offersEnd(offers, false) + reachCount(docs, c.say(", es bleibt, wo es ist: ", ", it stays where it is: "), c.say(", sie bleiben, wo sie sind: ", ", they stay where they are: ")) + c.titles(docs) + "."
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		var out []app.Request
		for _, o := range offers[:min(len(answers), len(offers))] {
			out = append(out, reachOfferTo(o.Document, o.Target, o.WithMail))
		}
		return out, nil
	}
	return p, "", nil
}
