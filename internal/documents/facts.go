package documents

import (
	"context"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/documents/text"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/shares/sharing"
)

const maxFacts = 200

var (
	iban     = regexp.MustCompile(`^[A-Z]{2}[0-9]{2}[A-Z0-9]{8,30}$`)
	currency = regexp.MustCompile(`^[A-Z]{3}$`)
)

type factInput struct {
	Key      string         `json:"key"`
	Type     model.FactType `json:"type"`
	Value    string         `json:"value"`
	Currency string         `json:"currency"`
}

// putFacts replaces all facts. What stays the same keeps its source and
// confidence; the rest is now the word of a person. With was, the facts that the
// sender saw, only the difference counts: what a job or another device wrote in
// the meantime stays.
func (m *module) putFacts(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct {
		Facts []factInput  `json:"facts"`
		Was   *[]factInput `json:"was"`
	}](r)
	if err != nil {
		return err
	}
	if len(in.Facts) > maxFacts || in.Was != nil && len(*in.Was) > maxFacts {
		return httpx.Invalid("facts", "too_long")
	}
	return m.change(func(ctx context.Context, tx pgx.Tx, id model.ID) error {
		return m.setFacts(ctx, tx, id, in.Facts, in.Was)
	})(w, r)
}

func (m *module) setFacts(ctx context.Context, tx pgx.Tx, id model.ID, facts []factInput, was *[]factInput) error {
	t, err := open(ctx, tx, id, mayEdit)
	if err != nil {
		return err
	}
	type storedFact struct {
		factInput
		Person bool
	}
	old, err := collect[storedFact](ctx, tx, `select key, type, value, coalesce(currency, ''), source = 'user' from facts where document_id = $1`, id)
	if err != nil {
		return err
	}
	before := make(map[string]factInput, len(old))
	person := map[string]bool{}
	for _, f := range old {
		before[f.Key], person[f.Key] = f.factInput, f.Person
	}
	shown := map[string]factInput{}
	if was != nil {
		for _, f := range *was {
			f.clean() // a stored value that would not pass today stays as it is
			shown[f.Key] = f
		}
	}
	keep, changed := []string{}, []string{}
	seen := map[string]bool{}
	var bad, conflicts []string
	// overtaken says that another person has decided something else since the
	// sender looked. What a machine wrote gives way.
	overtaken := func(key string) bool {
		if was == nil || !person[key] || before[key] == shown[key] {
			return false
		}
		conflicts = append(conflicts, key, "changed")
		return true
	}
	for i, f := range facts {
		f.Key = text.Line(f.Key)
		keep = append(keep, f.Key)
		if seen[f.Key] {
			bad = append(bad, "facts."+strconv.Itoa(i)+".key", "duplicate")
			continue
		}
		seen[f.Key] = true
		if known, ok := before[f.Key]; ok && known == f {
			continue // also if it would not pass today
		}
		if seenAs, ok := shown[f.Key]; ok && seenAs == f {
			continue // the sender did not touch it
		}
		if field, reason := f.clean(); field != "" {
			bad = append(bad, "facts."+strconv.Itoa(i)+"."+field, reason)
			continue
		}
		if known, ok := before[f.Key]; ok && known == f {
			continue
		}
		if seenAs, ok := shown[f.Key]; ok && seenAs == f || overtaken(f.Key) {
			continue
		}
		changed = append(changed, f.Key)
		if len(bad) > 0 || len(conflicts) > 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `insert into facts (document_id, key, type, value, currency, source, confidence)
			values ($1, $2, $3, $4, nullif($5::text, ''), 'user', 1)
			on conflict (document_id, key) do update set type = excluded.type, value = excluded.value, currency = excluded.currency,
				source = 'user', confidence = 1`, id, f.Key, string(f.Type), f.Value, f.Currency); err != nil {
			return err
		}
	}
	if len(bad) > 0 {
		return httpx.Invalid(bad...)
	}
	for _, f := range old {
		if seen[f.Key] {
			continue
		}
		if _, ok := shown[f.Key]; was != nil && !ok || overtaken(f.Key) {
			keep = append(keep, f.Key)
			continue
		}
		changed = append(changed, f.Key)
	}
	if len(conflicts) > 0 {
		return overtakenBy(conflicts...)
	}
	if len(changed) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `delete from facts where document_id = $1 and key <> all ($2::text[])`, id, keep); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update documents set updated_at = now() where id = $1`, id); err != nil {
		return err
	}
	if err := sharing.Optional(m.app.Services.Deadlines().Derive(ctx, tx, id)); err != nil {
		return err
	}
	if err := t.audit(ctx, tx, model.HistoryFactsChanged, map[string]any{"keys": changed}); err != nil {
		return err
	}
	return t.changed(ctx, tx)
}

// overtakenBy names what somebody else has changed since the sender looked.
func overtakenBy(pairs ...string) error {
	e := httpx.ErrConflict.With("Somebody else has changed this in the meantime.")
	e.Fields = httpx.Invalid(pairs...).Fields
	return e
}

// clean brings a value into its canonical form. It returns the wrong field and
// the reason, if there is one.
func (f *factInput) clean() (field, reason string) {
	if f.Key == "" {
		return "key", "required"
	}
	if len(f.Key) > text.MaxName {
		return "key", "too_long"
	}
	if known, ok := model.FactTypes[f.Key]; ok && known != f.Type {
		return "type", "invalid"
	}
	if f.Value = text.Line(f.Value); f.Value == "" {
		return "value", "required"
	}
	if len(f.Value) > text.MaxTitle {
		return "value", "too_long"
	}
	if f.Type != model.FactMoney {
		f.Currency = ""
	}
	var ok bool
	switch f.Type {
	case model.FactMoney:
		if ok = model.ValidAmount(f.Value); ok { // 89 and 89.9 are 89.00 and 89.90
			whole, cents, _ := strings.Cut(f.Value, ".")
			for len(cents) < 2 {
				cents += "0"
			}
			f.Value = whole + "." + cents
		}
		if f.Currency == "" {
			f.Currency = "EUR"
		}
		if !currency.MatchString(f.Currency) {
			return "currency", "invalid"
		}
	case model.FactNumber:
		ok = model.ValidAmount(f.Value)
	case model.FactDate:
		_, err := model.ParseDate(f.Value)
		ok = err == nil
	case model.FactIBAN:
		f.Value = strings.ToUpper(strings.ReplaceAll(f.Value, " ", ""))
		ok = iban.MatchString(f.Value)
	case model.FactText:
		ok = f.Key != model.FactAmountKind || slices.Contains(model.AmountKinds, f.Value)
	default:
		return "type", "invalid"
	}
	if !ok {
		return "value", "invalid"
	}
	return "", ""
}
