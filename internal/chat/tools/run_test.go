package tools_test

import (
	"testing"

	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/model"
)

// The metrics call a tool by its name only if it is one of ours.
func TestKnown(t *testing.T) {
	t.Parallel()
	v := &tools.Vocabulary{}
	for _, d := range append(v.Definitions(tools.Scope{}, model.ChatAuto), v.Archive()...) {
		if tools.Known(d.Name) != d.Name {
			t.Errorf("%s is missing in Known", d.Name)
		}
	}
	if got := tools.Known("rm -rf Anna"); got != "unknown" {
		t.Error(got)
	}
}
