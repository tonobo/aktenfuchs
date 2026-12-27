package modules_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/dbtest"
)

const answersFile = "../../web/mock/answers.json"

var update = flag.Bool("update", false, "write "+answersFile)

// answered are the routes whose answers the mock of the web app has to copy.
// Its tests read the file as well, see web/mock/answers.test.ts.
var answered = []string{
	"/me", "/tenants", "/tenants/{id}", "/directory", "/documents", "/documents/{id}", "/documents/{id}/text", "/stacks", "/duplicates", "/shares", "/handovers", "/channels",
	"/tags", "/correspondents", "/categories", "/pdf-passwords", "/search", "/search/quick", "/chats", "/chats/{id}", "/deadlines", "/stats", "/jobs", "/webhooks", "/exports",
	"/api-tokens", "/connected-apps", "/me/ai", "/admin/users", "/admin/access", "/admin/ai", "/admin/backup",
}

// The mock once sent members with /me, which the server does not, and the app
// relied on them.
func TestAnswersForTheMock(t *testing.T) {
	t.Parallel()
	w := startWalk(t)
	anna, shared := w.people["Anna"], w.ids["shared"]
	w.Exec(`update users set is_admin = true where id = $1`, anna.ID)
	// What is not always there, once with and once without.
	w.Member(w.Tenant("business", "Verein"), anna.ID, "viewer", "active")
	w.Exec(`update documents set channel_id = $2, source = source || '{"channelName": "Post"}', processing_step = 'ocr', processing_error = 'ocr_failed' where id = $1`,
		shared, w.ids["channel"])
	w.ids["copy"] = w.Document(anna.Tenant, "Duplikat")
	w.Exec(`update documents set part_from = status, status = 'part', part_of = $2, part_no = 1, part_copy = true where id = $1`, w.ids["copy"], w.ids["secret"])
	w.Exec(`update documents set processing_step = 'ocr' where id = $1`, w.ids["secret"])
	w.Exec(`insert into document_suggestions (document_id, kind, reason) values ($1, 'auto_file_skipped', 'x')`, shared)
	w.Exec(`insert into document_files (tenant_id, document_id, role, sha256, mime, size) select tenant_id, $1, 'archive', $2, mime, size from document_files where document_id = $1`,
		shared, dbtest.Get[string](w.Env, `select sha256 from document_files where document_id = $1 limit 1`, w.ids["secret"]))
	w.Exec(`insert into jobs (kind, tenant_id, document_id, state) values ('process', $1, $2, 'running')`, anna.Tenant, shared)
	w.Exec(`update deadlines set amount = 89.90, currency = 'EUR' where document_id = $1 and derived`, shared)
	w.Exec(`insert into chat_messages (chat_id, role, error) values ($1, 'assistant', 'ai_cap')`, w.ids["chat"])
	w.Exec(`insert into chat_actions (chat_id, message_id, document_id, kind, summary) values ($1, $2, $3, 'tag_document', 'x')`, w.ids["chat"], w.ids["msg"], shared)
	w.Exec(`insert into stack_proposals (tenant_id, documents, state, whole) values ($1, $2, 'joined', $3)`, anna.Tenant, []string{string(shared), string(w.ids["offer"])}, w.ids["secret"])
	// A target that was tested, in the middle of a snapshot, and a recovery key.
	w.Exec(`insert into backup_recovery_keys (id, name, public_key, confirmed_at) values ('k', 'Tresor', '\x00', now())`)
	w.Exec(`insert into backup_targets (name, config, secret, test, settings, problems, progress) values ('Bucket', '{"endpoint": "https://s3.example.org"}', '\x00',
		'{"at": "2026-05-01T00:00:00Z", "findings": [{"what": "delete", "ok": false, "detail": "x"}, {"what": "store", "ok": true}]}', '{}', '[{"check": "lock", "detail": "x"}]',
		jsonb_build_object('phase', 'files', 'done', 1, 'total', 2, 'at', now()))`)
	got := map[string][]string{}
	for _, path := range answered {
		query := ""
		if strings.HasPrefix(path, "/search") {
			query = "?q=GEHEIM"
		}
		keys := map[string]*key{}
		n := 0
		for _, x := range w.ask(t, "Anna", http.MethodGet, path, query, "") {
			var v any
			if x.status != http.StatusOK {
				continue
			}
			if err := json.Unmarshal([]byte(x.body), &v); err != nil {
				t.Fatal(path, err)
			}
			n++
			collect(keys, "", v)
		}
		if n == 0 {
			t.Errorf("no answer from %s", path)
		}
		got[path] = []string{}
		for _, name := range slices.Sorted(maps.Keys(keys)) {
			parent := n
			if i := strings.LastIndex(name, "."); i >= 0 {
				parent = keys[name[:i]].objects
			}
			if keys[name].seen < parent {
				name += "?" // not always there
			}
			got[path] = append(got[path], name)
		}
	}
	b, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if *update {
		if err := os.WriteFile(answersFile, b, 0o644); err != nil { //nolint:gosec // part of the source
			t.Fatal(err)
		}
	}
	if old, err := os.ReadFile(answersFile); err != nil || !bytes.Equal(old, b) {
		t.Errorf("the answers have other keys than %s (%v). Run: go test ./internal/modules -run TestAnswersForTheMock -update, and then the tests of the web app", answersFile, err)
	}
}

type key struct{ seen, objects int }

// collect counts how often each key is there, and how many objects it holds.
func collect(keys map[string]*key, at string, v any) {
	switch v := v.(type) {
	case []any:
		for _, x := range v {
			collect(keys, at, x)
		}
	case map[string]any:
		if k := keys[at]; k != nil {
			k.objects++
		}
		for name, x := range v {
			free := name == "config" || name == "detail" // differ from kind to kind
			if at != "" {
				name = at + "." + name
			}
			if keys[name] == nil {
				keys[name] = &key{}
			}
			keys[name].seen++
			if !free {
				collect(keys, name, x)
			}
		}
	}
}
