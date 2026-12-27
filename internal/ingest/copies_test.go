package ingest_test

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/model"
)

// copies are the places outside of a document "without AI" that hold something
// of it or of its mail: table, column and key of JSON, and the name of the word
// below. Before you add one: who reads this place, and does any of them send it
// to an AI provider, to a person who may not see the document, or to a webhook?
var copies = map[string]string{
	"blob_chunks.data: text": "the file itself, open only through document_files",
	"blob_chunks.data: page": "the file of the stack",
	"pages.text: body":       "owner_only: no recipient reads it, withoutPrivate keeps it out of the classification",
	"chunks.text: body":      "owner_only, as pages.text",
	"chunks.tsv: body":       "as chunks.text",

	"documents.source.subject: subject":            "shown to the owner's side",
	"documents.source.from: sender":                "shown to the owner's side, finds the sender",
	"documents.source.messageId: messageid":        "finds the mail again",
	"document_origins.source.subject: subject":     "shown to the owner's side",
	"document_origins.source.from: sender":         "shown to the owner's side",
	"document_origins.source.messageId: messageid": "finds the mail again",
	"links.title: subject":                         "link to the mail, for the owner's side",
	"links.target_id: messageid":                   "link to the mail, for the owner's side",
}

// Everything that a document "without AI" shares with others is searched for in
// the whole database, so a new column that keeps a copy fails here until
// somebody has decided about it. Then everything around the document is read
// again, and none of the words may reach a provider.
func TestCopiesOfADocumentWithoutAI(t *testing.T) {
	t.Parallel()
	e := start(t)
	anna := e.User("Anna")
	// One invented word for each part.
	words := map[string]string{"subject": "Quittenbaum", "sender": "zeisigwald", "messageid": "mispelstrauch", "body": "Haselnussweg", "file": "Birkenrinde", "text": "Ahornblatt", "page": "Lindenbluete"}
	pdf := func(name, text string) string {
		return part("application/pdf", "Content-Disposition: attachment; filename=\""+name+".pdf\"\r\n", textPDF(text))
	}
	e.mail(anna.Tenant, []byte("From: Praxis <befund@zeisigwald.example>\r\nTo: anna@example.org\r\nSubject: Ihr Quittenbaum\r\nDate: Mon, 2 Feb 2026 10:00:00 +0100\r\n"+
		"Message-ID: <mispelstrauch@example.org>\r\nMIME-Version: 1.0\r\nContent-Type: multipart/mixed; boundary=XX\r\n\r\n--XX\r\nContent-Type: text/plain; charset=utf-8\r\n\r\n"+
		"Sehr geehrte Frau Beispiel, anbei die Unterlagen aus dem Haselnussweg. Bitte bringen Sie zu Ihrem Termin die Karte mit.\r\n--XX\r\n"+
		pdf("Anlage", letter)+"\r\n--XX\r\n"+pdf("Birkenrinde", "Befund der Untersuchung vom dritten Maerz: Ahornblatt, Wiedervorstellung in einem Jahr")+"\r\n--XX--\r\n"))
	marked, sibling := e.named("Birkenrinde.pdf"), e.named("Anlage.pdf")

	// And one that was cut out of a stack.
	stack := e.add(anna, "Stapel.pdf", textPDF(letter+"\nzweites Exemplar", "Arztbrief Lindenbluete, streng vertraulich, nur fuer die eigene Akte bestimmt")).ID
	var parts ids
	if status, code := e.As(anna).JSON("POST", "/documents/"+string(stack)+"/split", map[string]any{"ranges": [][]int{{2, 2}}}, &parts); status != http.StatusOK || len(parts.IDs) != 1 {
		t.Fatal(status, code)
	}
	e.WaitForJobs()
	secret := []model.ID{marked, parts.IDs[0]}
	for _, id := range secret {
		if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(id), map[string]any{"aiPolicy": "none"}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
	}
	// The stack is a document that Anna has kept, so it has a rule of its own. The
	// app names it by its link and offers this; whoever declines lets AI read it.
	links := apptest.Get[model.DocumentDetail](e.As(anna), "/documents/"+string(parts.IDs[0])).Links
	if len(links) != 1 || links[0].Kind != "document" || links[0].TargetID != string(stack) {
		t.Fatalf("the part does not name its stack: %+v", links)
	}
	if status, code := e.As(anna).JSON("POST", "/documents/bulk", map[string]any{"ids": []string{links[0].TargetID}, "action": "aiPolicy", "aiPolicy": "none"}, nil); status != http.StatusOK {
		t.Fatal(status, code)
	}
	secret = append(secret, stack)
	e.WaitForJobs()

	found := map[string]bool{}
	for _, table := range e.tables() {
		rows, err := e.Super.Query(t.Context(), `select to_jsonb(x)::text from `+pgx.Identifier{table}.Sanitize()+` x`)
		if err != nil {
			t.Fatal(table, err)
		}
		all, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(table, err)
		}
		for _, raw := range all {
			var row map[string]any
			if err := json.Unmarshal([]byte(raw), &row); err != nil {
				t.Fatal(table, err)
			}
			own := row["document_id"]
			if table == "documents" {
				own = row["id"]
			}
			if id, ok := own.(string); ok && slices.Contains(secret, model.ID(id)) {
				continue
			}
			leaves(table, row, func(path, value string) {
				for name, word := range words {
					if holds(value, word) {
						found[path+": "+name] = true
					}
				}
			})
		}
	}
	if len(found) == 0 {
		t.Fatal("nothing found, so this test proves nothing")
	}
	for place := range found {
		if copies[place] == "" {
			t.Errorf("%s: a copy of a document without AI that nobody has decided about; see copies", place)
		}
	}
	for place := range copies {
		if !found[place] {
			t.Errorf("%s holds no copy any more, take it out of copies", place)
		}
	}

	e.fake.Reset()
	for _, policy := range []string{"none", "standard"} { // forgets the vectors, so that they are made again
		if status, code := e.As(anna).JSON("PATCH", "/documents/"+string(sibling), map[string]any{"aiPolicy": policy}, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
	}
	for _, id := range append(secret, sibling) {
		if status, code := e.As(anna).JSON("POST", "/documents/"+string(id)+"/reprocess", nil, nil); status != http.StatusOK {
			t.Fatal(status, code)
		}
	}
	e.WaitForJobs()
	if !e.fake.Saw("Musterhausen") {
		t.Fatal("the documents with AI were not read, so the next check proves nothing")
	}
	for name, word := range words {
		for _, r := range e.fake.Requests("") {
			if holds(r.Text, word) || holds(string(r.Body), word) {
				t.Errorf("%s of a document without AI reached a provider", name)
				break
			}
		}
	}
}

func (e *env) tables() []string {
	e.t.Helper()
	rows, err := e.Super.Query(e.t.Context(), `select relname::text from pg_class where relnamespace = 'public'::regnamespace and relkind in ('r', 'p') order by 1`)
	if err != nil {
		e.t.Fatal(err)
	}
	out, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		e.t.Fatal(err)
	}
	return out
}

// leaves calls fn for every string in v. Lists have no index in the path.
func leaves(path string, v any, fn func(path, value string)) {
	switch v := v.(type) {
	case string:
		fn(path, v)
	case []any:
		for _, x := range v {
			leaves(path, x, fn)
		}
	case map[string]any:
		for k, x := range v {
			fn(path+" (key)", k)
			leaves(path+"."+k, x, fn)
		}
	}
}

// holds also looks into bytea, which JSON has as hex. Compressed and encrypted
// content stays unseen.
func holds(value, word string) bool {
	value = strings.ToLower(value)
	if strings.HasPrefix(value, `\x`) {
		if b, err := hex.DecodeString(value[2:]); err == nil {
			value = strings.ToLower(string(b))
		}
	}
	return strings.Contains(value, strings.ToLower(word))
}
