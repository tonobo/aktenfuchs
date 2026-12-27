package tools_test

import (
	"testing"

	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/model"
)

func TestRenderHasNoEmptyNumbers(t *testing.T) {
	t.Parallel()
	o := tools.Output{Items: []tools.Item{{ID: "a", Title: "T", Pages: []tools.Page{{Page: 1, Text: "x"}}}}, Rows: []tools.Row{{Value: "1"}}, Names: []tools.Name{{Kind: "tag", Name: "n"}}}
	text, docs, names := o.Render(func(model.ID) bool { return false }, func(tools.Name) bool { return true }, "")
	want := `{"documents":[{"id":"a","title":"T","pages":[{"page":1,"text":"x"}]}],"rows":[{"value":"1"}],"names":[{"kind":"tag","name":"n"}]}`
	if text != want || len(docs) != 1 || len(names) != 1 {
		t.Errorf("%s\n%v %v", text, docs, names)
	}
}
