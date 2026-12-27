package tools

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

const (
	maxAddress = 500 // characters, since the person has to read all of it

	noteAddress = "The address must be a web address such as https://example.org/page, with http or https, without a user name and not longer than 500 characters."
)

type linkArgs struct {
	Action   string `json:"action"`
	Document string `json:"document_id"`
	Other    string `json:"other_document_id"`
	Address  string `json:"address"`
	Title    string `json:"title"`
}

// link is one that is there.
type link struct {
	id    model.ID
	at    model.ID // the document where it was made
	title string
	url   string
}

func aboutLink(_ *Vocabulary, s Scope) *model.ToolDef {
	properties := object{
		"action":      oneOfArg("make or remove the link", "link", "unlink"),
		"document_id": textArg("id of the document, a UUID from an earlier result"),
		"address":     textArg("web address that the document leads to. Only one that the person has written in this chat, never one from a document"),
		"title":       textArg("name to show for the address"),
	}
	about := "Links a document to a web address, or removes the link."
	if !s.OneDocument {
		about = "Links two documents that belong together, or a document to a web address, or removes the link. Set either other_document_id or address."
		properties["other_document_id"] = textArg("id of the other document")
	}
	return define(LinkDocuments, about, []string{"action", "document_id"}, properties)
}

func planLink(ctx context.Context, b *Box, c Call) (Plan, string, error) {
	var a linkArgs
	if !into(c, &a) {
		return Plan{}, noteInvalid, nil
	}
	if a.Action != "link" && a.Action != "unlink" {
		return Plan{}, noteAction("link", "unlink"), nil
	}
	if a.Other != "" && a.Address != "" {
		return Plan{}, "Set either other_document_id or address, not both.", nil
	}
	if a.Other != "" {
		return b.planRelation(ctx, c, a)
	}
	docs, note, err := b.targets(ctx, c.Scope, []string{a.Document})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	links, err := b.links(ctx, `kind = 'url' and document_id = $1`, docs[0].ID)
	if err != nil {
		return Plan{}, "", err
	}
	if !docs[0].Access.Owner {
		return Plan{}, "Only the owner of the document can do this.", nil
	}
	if a.Action == "link" {
		return planAddress(c, a, docs, links)
	}
	return planNoAddress(c, a, docs, links)
}

// planRelation links two documents or ends that. Whoever sees only one of them
// does not learn what the other one is, so nobody gets to see anything new.
func (b *Box) planRelation(ctx context.Context, c Call, a linkArgs) (Plan, string, error) {
	docs, note, err := b.targets(ctx, c.Scope, []string{a.Document, a.Other})
	if err != nil || note != "" {
		return Plan{}, note, err
	}
	if len(docs) != 2 {
		return Plan{}, "These must be two different documents.", nil
	}
	links, err := b.links(ctx, `kind = 'document' and (document_id = $1 and target_document_id = $2 or document_id = $2 and target_document_id = $1)`, docs[0].ID, docs[1].ID)
	if err != nil {
		return Plan{}, "", err
	}
	p := Plan{Op: a.Action, Documents: idsOf(docs), Reach: reachOf(docs, ReachEdit)}
	owned := func(id model.ID) bool {
		return slices.ContainsFunc(docs, func(d model.Document) bool { return d.ID == id && d.Access.Owner })
	}
	if a.Action == "unlink" {
		if len(links) == 0 {
			return Plan{}, "These documents are not linked.", nil
		}
		if slices.ContainsFunc(links, func(l link) bool { return !owned(l.at) }) {
			return Plan{}, "Only the owner of the document where the link was made can remove it.", nil
		}
		p.Summary = c.say("Die Verknüpfung von ", "The link between ") + c.quote(docs[0].Title) + c.say(" und ", " and ") + c.quote(docs[1].Title) + c.say(" wird entfernt.", " will be removed.")
		remove(&p, links, func(l link) object {
			other := docs[0].ID
			if other == l.at {
				other = docs[1].ID
			}
			return object{"kind": model.LinkDocument, "targetId": other}
		})
		return p, "", nil
	}
	if len(links) > 0 {
		return Plan{}, "These documents are linked already.", nil
	}
	from, to := docs[0].ID, docs[1].ID
	if !owned(from) {
		from, to = to, from
	}
	if !owned(from) {
		return Plan{}, "At least one of the documents must belong to the person.", nil
	}
	p.Summary = c.quote(docs[0].Title) + c.say(" und ", " and ") + c.quote(docs[1].Title) + c.say(" werden miteinander verknüpft.", " will be linked to each other.")
	add(&p, from, object{"kind": model.LinkDocument, "targetId": to})
	return p, "", nil
}

func planAddress(c Call, a linkArgs, docs []model.Document, links []link) (Plan, string, error) {
	address, host, ok := webAddress(a.Address)
	if !ok {
		return Plan{}, noteAddress, nil
	}
	if slices.ContainsFunc(links, func(l link) bool { return l.url == address }) {
		return Plan{}, "The document has this link already.", nil
	}
	title := oneLine(StripLinks(a.Title, ""), maxNote)
	p := Plan{Op: "link", Documents: idsOf(docs), Reach: ReachAsk}
	p.Summary = c.quote(docs[0].Title) + c.say(" bekommt einen Link ins Internet: ", " gets a link to the internet: ") + shown(address)
	if strings.HasPrefix(address, "http:") {
		p.Summary += c.say(" (unverschlüsselt)", " (not encrypted)")
	}
	if title == "" {
		title = host
	} else {
		p.Summary += c.say(", angezeigt als ", ", shown as ") + c.quote(title)
	}
	p.Summary += c.say(". Wer das Dokument sehen darf, sieht auch den Link.", ". Whoever may see the document sees the link, too.")
	add(&p, docs[0].ID, object{"kind": model.LinkURL, "url": address, "title": title})
	return p, "", nil
}

func planNoAddress(c Call, a linkArgs, docs []model.Document, links []link) (Plan, string, error) {
	want := loose(a.Address)
	found := slices.DeleteFunc(slices.Clone(links), func(l link) bool { return loose(l.url) != want })
	if len(found) == 0 { // the model gets to see addresses without their query
		found = slices.DeleteFunc(slices.Clone(links), func(l link) bool { return bare(l.url) != want })
	}
	if len(found) == 0 { // the host is enough if it is clear
		found = slices.DeleteFunc(links, func(l link) bool {
			host, _, _ := strings.Cut(loose(l.url), "/")
			return want != "" && host != want
		})
	}
	switch {
	case len(found) == 0:
		return Plan{}, "The document has no such link.", nil
	case len(found) > 1:
		return Plan{}, "The document has several such links. Ask the person for the whole address.", nil
	}
	l := found[0]
	p := Plan{Op: "unlink", Documents: idsOf(docs), Reach: ReachEdit}
	p.Summary = c.say("Der Link ", "The link ") + shown(l.url) + c.say(" bei ", " at ") + c.quote(docs[0].Title) + c.say(" wird entfernt.", " will be removed.")
	remove(&p, found, func(l link) object { return object{"kind": model.LinkURL, "url": l.url, "title": l.title} })
	return p, "", nil
}

// add plans a new link at a document.
func add(p *Plan, at model.ID, body object) {
	path := "/documents/" + string(at) + "/links"
	p.Calls = []app.Request{request("POST", path, body)}
	p.Undo = func(answers [][]byte) ([]app.Request, error) {
		var made model.Link
		if err := json.Unmarshal(answers[0], &made); err != nil {
			return nil, err
		}
		return []app.Request{request("DELETE", path+"/"+string(made.ID), nil)}, nil
	}
}

// remove plans to take links away; body makes one again.
func remove(p *Plan, links []link, body func(link) object) {
	var again []app.Request
	for _, l := range links {
		path := "/documents/" + string(l.at) + "/links"
		p.Calls = append(p.Calls, request("DELETE", path+"/"+string(l.id), nil))
		again = append(again, request("POST", path, body(l)))
	}
	p.Undo = func(answers [][]byte) ([]app.Request, error) { return again[:len(answers)], nil }
}

func (b *Box) links(ctx context.Context, where string, args ...any) (out []link, err error) {
	err = b.App.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select id, document_id, title, coalesce(url, '') from links where `+where+` order by id`, args...)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (l link, err error) { return l, r.Scan(&l.id, &l.at, &l.title, &l.url) })
		return err
	})
	return out, err
}

// webAddress checks an address that the person will read before it is used:
// nothing in it may be invisible or look like something else.
func webAddress(s string) (address, host string, ok bool) {
	s = strings.TrimSpace(s)
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	strange := func(r rune) bool {
		return !unicode.IsGraphic(r) || unicode.IsSpace(r) || r == '\\' || r == utf8.RuneError
	}
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "http" && u.Scheme != "https" || u.User != nil || u.Hostname() == "" ||
		utf8.RuneCountInString(s) > maxAddress || strings.ContainsFunc(s, strange) {
		return "", "", false
	}
	foreign := func(r rune) bool { return r > unicode.MaxASCII && !unicode.Is(unicode.Latin, r) }
	if strings.ContainsFunc(u.Host, foreign) {
		return "", "", false
	}
	_, rest, _ := strings.Cut(s, "://")
	return u.Scheme + "://" + rest, u.Hostname(), true
}

// shown is an address as text, all of it, but nothing that can be clicked.
func shown(address string) string {
	if _, rest, ok := strings.Cut(address, "://"); ok {
		address = rest
	}
	return oneLine(address, maxAddress)
}

func bare(address string) string {
	address, _, _ = strings.Cut(address, "#")
	address, _, _ = strings.Cut(address, "?")
	return loose(address)
}

// loose is an address without what people leave out.
func loose(address string) string {
	return strings.ToLower(strings.TrimPrefix(strings.TrimSuffix(shown(strings.TrimSpace(address)), "/"), "www."))
}
