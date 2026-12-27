package httpx

import (
	"net/http"
	"slices"

	"aktenfuchs/internal/model"
)

// DocumentFilter reads the document filters that lists, search and statistics
// share, see GET /documents in docs/api.md.
func DocumentFilter(r *http.Request) (model.DocumentFilter, error) {
	q := r.URL.Query()
	f := model.DocumentFilter{
		Status:    model.DocStatus(q.Get("status")),
		AmountMin: q.Get("amountMin"),
		AmountMax: q.Get("amountMax"),
		MIME:      q.Get("mime"),
		Source:    model.SourceKind(q.Get("source")),
		Own:       q.Get("own") == "1",
		Shared:    q.Get("shared"),
		AI:        model.AIPolicy(q.Get("ai")),
		Sort:      q.Get("sort"),
		Dir:       q.Get("dir"),
	}
	bad := map[string]string{}
	id := func(name string, to *model.ID) {
		if to.UnmarshalText([]byte(q.Get(name))) != nil {
			bad[name] = "invalid"
		}
	}
	id("tenant", &f.Tenant)
	id("correspondent", &f.Correspondent)
	id("category", &f.Category)
	for _, s := range q["tag"] {
		t, err := model.ParseID(s)
		if err != nil {
			bad["tag"] = "invalid"
		}
		f.Tags = append(f.Tags, t)
	}
	if f.From.UnmarshalText([]byte(q.Get("from"))) != nil {
		bad["from"] = "invalid"
	}
	if f.To.UnmarshalText([]byte(q.Get("to"))) != nil {
		bad["to"] = "invalid"
	}
	oneOf := func(name, v string, allowed ...string) {
		if v != "" && !slices.Contains(allowed, v) {
			bad[name] = "invalid"
		}
	}
	oneOf("status", string(f.Status), "processing", "inbox", "filed", "trashed")
	oneOf("shared", f.Shared, model.SharedWithMe, model.SharedByMe)
	oneOf("source", string(f.Source), "upload", "share_target", "camera", "mail", "smtp", "watch", "escl", "import")
	oneOf("own", q.Get("own"), "0", "1")
	oneOf("ai", string(f.AI), "none", "standard")
	oneOf("sort", f.Sort, "added", "date", "title", "amount")
	oneOf("dir", f.Dir, "asc", "desc")
	for name, v := range map[string]string{"amountMin": f.AmountMin, "amountMax": f.AmountMax} {
		if v != "" && !model.ValidAmount(v) {
			bad[name] = "invalid"
		}
	}
	if len(bad) > 0 {
		e := *ErrBadRequest
		e.Fields = bad
		return f, &e
	}
	return f, nil
}
