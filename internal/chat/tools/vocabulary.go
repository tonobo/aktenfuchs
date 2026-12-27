package tools

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/model"
)

const (
	kindTag           = "tag"
	kindCorrespondent = "correspondent"
	kindCategory      = "category"
	// kindMail stands for the text or the subject of the mail that a document came
	// with. Its name is the id of the document.
	kindMail = "mail"
	// kindTarget is a person or group to share with.
	kindTarget = "share_target"
	maxNames   = 300
)

// Vocabulary is the names that may go to a provider at this moment.
type Vocabulary struct {
	names []entry
	known map[string]bool // kind and lower-case name
	// hidden are names of the actor's tenants that only documents without AI have.
	hidden map[string]bool
	mails  []model.ID // documents whose mail is closed to the AI, see app_closed_mails
	people []Name     // that one can share with now
}

type entry struct {
	Name
	key string
}

// LoadVocabulary reads it for all tenants of the actor, or for one of them.
// closed are left out.
func LoadVocabulary(ctx context.Context, tx pgx.Tx, only model.ID, closed []model.ID) (*Vocabulary, error) {
	rows, err := tx.Query(ctx, `select v.kind, v.name, coalesce(v.key, ''), v.uses from unnest(app_read_tenants()) t, lateral app_vocabulary(t) v
		where ($1::uuid is null or t = $1::uuid) and t <> all (coalesce($2::uuid[], '{}'))`, only, closed)
	if err != nil {
		return nil, err
	}
	v := &Vocabulary{known: map[string]bool{}, hidden: map[string]bool{}}
	var e entry
	at := map[string]int{}
	_, err = pgx.ForEachRow(rows, []any{&e.Kind, &e.Name.Name, &e.key, &e.Uses}, func() error {
		id := nameID(e.Name)
		if i, ok := at[id]; ok { // the same name at another owner
			v.names[i].Uses += e.Uses
			return nil
		}
		at[id] = len(v.names)
		v.known[id] = true
		v.names = append(v.names, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	rows, err = tx.Query(ctx, `select 'tag', name from tags where tenant_id = any (app_read_tenants())
		union select 'correspondent', name from correspondents where tenant_id = any (app_read_tenants())
		union select 'category', name from categories where tenant_id = any (app_read_tenants())`)
	if err != nil {
		return nil, err
	}
	var n Name
	if _, err = pgx.ForEachRow(rows, []any{&n.Kind, &n.Name}, func() error {
		if id := nameID(n); !v.known[id] {
			v.hidden[id] = true
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if v.people, err = loadPeople(ctx, tx); err != nil {
		return nil, err
	}
	err = tx.QueryRow(ctx, `select app_closed_mails()`).Scan(&v.mails)
	slices.SortFunc(v.names, func(a, b entry) int { return cmp.Or(b.Uses-a.Uses, strings.Compare(a.Name.Name, b.Name.Name)) })
	return v, err
}

// Mails returns the documents whose mail is among the names.
func Mails(names []Name) (out []model.ID) {
	for _, n := range names {
		if n.Kind == kindMail {
			out = append(out, model.ID(n.Name))
		}
	}
	return out
}

// target names somebody to share with, as loadPeople does.
func target(id model.ID, name string) Name {
	return Name{Kind: kindTarget, ID: id, Name: oneLine(mailAddress.ReplaceAllString(name, "$1"), maxNote)}
}

func nameID(n Name) string { return n.Kind + ":" + strings.ToLower(n.Name) }

// Knows reports whether the name may still be told.
func (v *Vocabulary) Knows(n Name) bool {
	if n.Kind == kindMail {
		return !slices.Contains(v.mails, model.ID(n.Name))
	}
	if n.Kind == kindTarget {
		return slices.ContainsFunc(v.people, func(p Name) bool { return p.ID == n.ID && p.Name == n.Name })
	}
	if n.OfDocument {
		return !v.hidden[nameID(n)]
	}
	return v.known[nameID(n)]
}

func (v *Vocabulary) list(kind string) []Name {
	var out []Name
	for _, e := range v.names {
		if e.Kind == kind && len(out) < maxNames {
			out = append(out, e.Name)
		}
	}
	return out
}

// categories lists the keys of the built-in ones.
func (v *Vocabulary) categories() []string {
	var out []string
	for _, e := range v.names {
		if e.Kind == kindCategory && e.key != "" {
			out = append(out, e.key)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// customCategories lists the categories that people have made up themselves.
func (v *Vocabulary) customCategories() []Name {
	var out []Name
	for _, e := range v.names {
		if e.Kind == kindCategory && e.key == "" && len(out) < maxNames {
			out = append(out, e.Name)
		}
	}
	return out
}
