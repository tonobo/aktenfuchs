package model_test

import (
	"encoding/json"
	"testing"

	"aktenfuchs/internal/model"
)

func TestID(t *testing.T) {
	t.Parallel()
	a, b := model.NewID(), model.NewID()
	if a == b || len(a) != 36 || a[14] != '7' {
		t.Errorf("ids %s %s", a, b)
	}
	if got, err := model.ParseID("0198C2B2-7C52-7A4B-8E1C-0123456789AB"); err != nil || got != "0198c2b2-7c52-7a4b-8e1c-0123456789ab" {
		t.Errorf("%s %v", got, err)
	}
	for _, s := range []string{"", "x", "0198c2b27c527a4b8e1c0123456789ab", "0198c2b2-7c52-7a4b-8e1c-0123456789ag", "{198c2b2-7c52-7a4b-8e1c-0123456789a}"} {
		if _, err := model.ParseID(s); err == nil {
			t.Errorf("%q accepted", s)
		}
	}
}

func TestJSONShape(t *testing.T) {
	t.Parallel()
	b, err := model.MarshalJSON(model.DocumentDetail{Document: model.Document{ID: "x"}})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"tags", "suggestedTags", "facts", "suggestions", "files", "links", "shares", "history"} {
		if v, ok := m[k].([]any); !ok || len(v) != 0 {
			t.Errorf("%s = %v, want []", k, m[k])
		}
	}
	for _, k := range []string{"docDate", "lang", "correspondent", "category"} {
		if v, ok := m[k]; !ok || v != nil {
			t.Errorf("%s = %v, want null", k, v)
		}
	}
	for _, k := range []string{"processing", "duplicateOf"} {
		if _, ok := m[k]; ok {
			t.Errorf("%s must be absent", k)
		}
	}
	if m["pageCount"] != 0.0 || m["hasEInvoice"] != false {
		t.Errorf("zero values are missing: %s", b)
	}
}
