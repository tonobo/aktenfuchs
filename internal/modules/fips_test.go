package modules_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/modules"
)

// fipsOps are the tools of the assistant that change something, with what each
// of them can do.
var fipsOps = map[string][]string{
	tools.ChangeDocuments:  {"edit", "tag"},
	tools.ChangeValues:     {"values"},
	tools.FileDocuments:    {"file", "unfile"},
	tools.RemoveDocuments:  {"trash", "restore", "delete"},
	tools.ShareDocuments:   {"share", "permission", "unshare", "move", "handover", "withdraw"},
	tools.ProcessDocuments: {"read_again", "ai_off"},
	tools.ArrangePages:     {"merge", "split", "pages", "apart"},
	tools.AnswerProposal:   {"duplicate_merge", "duplicate_refuse", "duplicate_separate", "stack_join", "stack_refuse", "stack_undo", "handover_accept", "handover_decline"},
	tools.SetReminder:      {"create", "change", "done", "reopen", "delete"},
	tools.LinkDocuments:    {"link", "unlink"},
}

// byFips has the routes behind what one can click at a document, and the tool
// and ops with which the assistant does the same.
var byFips = map[string][]string{
	"POST /documents/bulk": {
		tools.FileDocuments + " file", tools.RemoveDocuments + " trash", tools.RemoveDocuments + " restore", tools.RemoveDocuments + " delete", tools.ChangeDocuments + " tag",
		tools.ShareDocuments + " move", tools.ShareDocuments + " share", tools.ProcessDocuments + " read_again", tools.ProcessDocuments + " ai_off",
	},
	"PATCH /documents/{id}":               {tools.ChangeDocuments + " edit", tools.ChangeDocuments + " tag", tools.ProcessDocuments + " ai_off"},
	"DELETE /documents/{id}":              {tools.RemoveDocuments + " trash", tools.RemoveDocuments + " delete"},
	"POST /documents/{id}/file":           {tools.FileDocuments + " file"},
	"POST /documents/{id}/unfile":         {tools.FileDocuments + " unfile"},
	"POST /documents/{id}/restore":        {tools.RemoveDocuments + " restore"},
	"POST /documents/{id}/move":           {tools.ShareDocuments + " move"},
	"POST /documents/{id}/handover":       {tools.ShareDocuments + " handover"},
	"PUT /documents/{id}/facts":           {tools.ChangeValues + " values"},
	"POST /documents/{id}/links":          {tools.LinkDocuments + " link"},
	"DELETE /documents/{id}/links/{link}": {tools.LinkDocuments + " unlink"},
	"POST /documents/{id}/reprocess":      {tools.ProcessDocuments + " read_again"},
	"POST /documents/{id}/pages":          {tools.ArrangePages + " pages"},
	"POST /documents/{id}/split":          {tools.ArrangePages + " split"},
	"POST /documents/merge":               {tools.ArrangePages + " merge"},
	"POST /documents/{id}/apart":          {tools.ArrangePages + " apart"},
	"POST /documents/{id}/separate":       {tools.AnswerProposal + " duplicate_separate"},
	"POST /duplicates/{id}/merge":         {tools.AnswerProposal + " duplicate_merge"},
	"POST /duplicates/{id}/refuse":        {tools.AnswerProposal + " duplicate_refuse"},
	"POST /stacks/{id}/join":              {tools.AnswerProposal + " stack_join"},
	"POST /stacks/{id}/refuse":            {tools.AnswerProposal + " stack_refuse"},
	"POST /stacks/{id}/undo":              {tools.AnswerProposal + " stack_undo"},
	"POST /shares":                        {tools.ShareDocuments + " share"},
	"PATCH /shares/{id}":                  {tools.ShareDocuments + " permission"},
	"DELETE /shares/{id}":                 {tools.ShareDocuments + " unshare"},
	"POST /handovers/{id}/accept":         {tools.AnswerProposal + " handover_accept"},
	"POST /handovers/{id}/decline":        {tools.AnswerProposal + " handover_decline"},
	"DELETE /handovers/{id}":              {tools.ShareDocuments + " withdraw"},
	"POST /deadlines":                     {tools.SetReminder + " create"},
	"PATCH /deadlines/{id}":               {tools.SetReminder + " change", tools.SetReminder + " done", tools.SetReminder + " reopen"},
	"DELETE /deadlines/{id}":              {tools.SetReminder + " delete"},
}

// notByFips says why the assistant does not do it.
var notByFips = map[string]string{
	"POST /documents":                                     "an upload needs a file",
	"POST /documents/{id}/unlock":                         "the password would go to the provider of the AI",
	"POST /integrations/firefly/suggestions/{id}/accept":  "writes into another system",
	"POST /integrations/firefly/suggestions/{id}/dismiss": "belongs to accepting, which happens in the app",
	"PUT /integrations/firefly":                           "a setting with the key of another system",
}

// notOffered are parts of routes that the assistant uses for something else.
var notOffered = map[string]string{
	tools.ProcessDocuments + " ai_on": "it does not see such a document, and only the person decides that the AI may read it again, on its page",
}

// notDocuments are the areas that are no actions at documents: the settings of
// a person or an archive, and what comes from outside. A route in a new area
// fails the test, too.
var notDocuments = map[string]string{
	"admin":          "administration",
	"api-tokens":     "access for programs",
	"calendar-token": "access for calendars",
	"categories":     "order of the whole archive, in the settings",
	"channels":       "where documents come from",
	"chats":          "the assistant itself",
	"connected-apps": "access for programs",
	"correspondents": "order of the whole archive, in the settings",
	"exports":        "a copy of the whole archive",
	"invitations":    "who belongs to an archive",
	"jobs":           "repeats what has failed",
	"mailboxes":      "where documents come from",
	"me":             "settings of the person",
	"oauth":          "access for programs",
	"pdf-passwords":  "passwords",
	"push":           "the device of the person",
	"tags":           "order of the whole archive, in the settings",
	"tenants":        "who belongs to an archive",
	"tips":           "hints of the app",
	"webhooks":       "access for programs",
}

// Whatever one can do with a document in the app, the assistant can do, or it
// stands here why not.
func TestFipsKnowsEveryChange(t *testing.T) {
	t.Parallel()
	a := apptest.New(t, apptest.Options{Modules: []func(*app.App) error{modules.Register}}).App
	there, areas := map[string]bool{}, map[string]bool{}
	for _, r := range a.Routes() {
		method, path, _ := strings.Cut(r.Pattern, " ")
		path, api := strings.CutPrefix(path, walkAPI)
		if r.Public || r.Token || !api || method == http.MethodGet {
			continue
		}
		route := method + " " + path
		area, _, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
		there[route], areas[area] = true, true
		n := 0
		for _, known := range []bool{byFips[route] != nil, notByFips[route] != "", notDocuments[area] != ""} {
			if known {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%s stands in %d of the tables here. Can Fips do it, and if not, why?", route, n)
		}
	}
	used := map[string]bool{}
	for route, does := range byFips {
		if !there[route] {
			t.Errorf("there is no route %s", route)
		}
		for _, d := range does {
			tool, op, _ := strings.Cut(d, " ")
			if !slices.Contains(fipsOps[tool], op) {
				t.Errorf("%s: there is no %s", route, d)
			}
			used[d] = true
		}
	}
	for route := range notByFips {
		if !there[route] {
			t.Errorf("there is no route %s", route)
		}
	}
	for area := range notDocuments {
		if !areas[area] {
			t.Errorf("there is no route that writes below /%s", area)
		}
	}
	for tool, ops := range fipsOps {
		for _, op := range ops {
			if !used[tool+" "+op] {
				t.Errorf("%s %s has no route", tool, op)
			}
		}
	}
}

// The table above is what the model is offered.
func TestFipsOpsAreOffered(t *testing.T) {
	t.Parallel()
	offered := map[string][]string{}
	for _, d := range (&tools.Vocabulary{}).Definitions(tools.Scope{}, model.ChatAuto) {
		if !tools.Changes(d.Name) {
			continue
		}
		var schema struct {
			Properties struct {
				Action struct {
					Enum []string `json:"enum"`
				} `json:"action"`
			} `json:"properties"`
		}
		if err := json.Unmarshal(d.Parameters, &schema); err != nil {
			t.Fatal(err)
		}
		offered[d.Name] = schema.Properties.Action.Enum
	}
	if len(offered) != len(fipsOps) {
		t.Errorf("%d tools change something, %d stand here", len(offered), len(fipsOps))
	}
	for tool, ops := range fipsOps {
		enum, there := offered[tool]
		if !there {
			t.Errorf("there is no tool %s", tool)
		}
		if len(enum) == 0 { // the op follows from what is given
			continue
		}
		slices.Sort(enum)
		if !slices.Equal(enum, slices.Sorted(slices.Values(ops))) {
			t.Errorf("%s offers %v, not %v", tool, enum, ops)
		}
	}
	for op := range notOffered {
		if tool, action, _ := strings.Cut(op, " "); slices.Contains(offered[tool], action) {
			t.Errorf("%s is offered", op)
		}
	}
}
