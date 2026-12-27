package fakeai_test

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"image/jpeg"
	"io"
	"math"
	"net/http"
	"slices"
	"strings"
	"testing"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/fakeai"
)

const (
	power = `Stadtwerke Falkenbrück GmbH
Musterweg 12, 12345 Falkenbrück

Frau
Anna Beispiel
Testgasse 3
12345 Falkenbrück

Rechnung Nr. SW-2026-0815
Kundennummer: 4711-22
Rechnungsdatum: 14.11.2026

Sehr geehrte Frau Beispiel,

für die Lieferung von Strom im Oktober 2026 (312 kWh) berechnen wir Ihnen:

Nettobetrag 75,55 EUR
MwSt. 19 % 14,35 EUR
Gesamtbetrag 89,90 EUR

Zahlbar bis 28.11.2026 auf das Konto DE02 1203 0000 0000 2020 51.`

	plumber = `Brook & Sons Plumbing Ltd
4 Mill Lane, Exampleton

INVOICE

Invoice number: BS-1042
Date: 3 September 2026
Bill to: Ben Example

Repair of the kitchen tap, labour 2 hours

Subtotal £1,120.00
VAT 20% £224.00
Total due £1,344.00

Please pay by 17 September 2026.`

	phone = `Fuchsfunk Mobil GmbH

Ihr Mobilfunkvertrag

Guten Tag Ben Beispiel,

Ihr Vertrag läuft bis 31.03.2027. Es gilt eine Kündigungsfrist von drei Monaten.
Vertragsnummer: FM-88812, Datum: 01.04.2025`

	factSchema = `{"type":"object","required":["title","docDate","correspondent","lang","category","tags","persons","facts","confidence"],"additionalProperties":false,"properties":{
		"title":{"type":"string"},"docDate":{"type":["string","null"]},"correspondent":{"type":["string","null"]},
		"lang":{"type":"string","enum":["de","en"]},"category":{"type":["string","null"],"enum":["electricity","telecom","craftsmen","other",null]},
		"tags":{"type":"array","items":{"type":"string"}},"persons":{"type":"array","items":{"type":"string"}},
		"confidence":{"type":"number"},
		"facts":{"type":"array","items":{"type":"object","required":["key","value","currency"],"properties":{
			"key":{"type":"string","enum":["gross","net","tax","invoice_number","due_date","iban","contract_end","notice_period_days","customer_number"]},
			"value":{"type":"string"},"currency":{"type":["string","null"]}}}}}}`
)

type answer struct {
	Title, DocDate, Correspondent, Lang, Category string
	Tags, Persons                                 []string
	Confidence                                    float64
	Facts                                         []struct{ Key, Value, Currency string }
}

func (a answer) fact(key string) string {
	for _, f := range a.Facts {
		if f.Key == key {
			return strings.TrimSpace(f.Value + " " + f.Currency)
		}
	}
	return ""
}

func start(t *testing.T, o fakeai.Options) *fakeai.Server {
	t.Helper()
	s, err := fakeai.Start("127.0.0.1:0", o)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

func post(t *testing.T, s *fakeai.Server, path string, body any) (int, []byte) {
	t.Helper()
	var cfg config.Config
	s.Configure(&cfg)
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r, err := http.NewRequestWithContext(t.Context(), "POST", cfg.HetznerURL+path, bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+cfg.HetznerAPIKey)
	r.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, out
}

type msg map[string]any

type reply struct {
	Content   string
	ToolCalls []struct {
		ID       string
		Function struct{ Name, Arguments string }
	} `json:"tool_calls"`
}

func ask(t *testing.T, s *fakeai.Server, extra map[string]any, messages ...msg) reply {
	t.Helper()
	body := map[string]any{"model": "zai-org/GLM-5.3", "messages": messages}
	for k, v := range extra {
		body[k] = v
	}
	status, b := post(t, s, "/chat/completions", body)
	var out struct {
		Choices []struct{ Message reply }
	}
	if err := json.Unmarshal(b, &out); err != nil || status != 200 {
		t.Fatalf("status %d, %v: %s", status, err, b)
	}
	return out.Choices[0].Message
}

func read(t *testing.T, s *fakeai.Server, text string) answer {
	t.Helper()
	prompt := "Known persons: Anna Beispiel, Ben Beispiel\nTags:\n- typ:rechnung (every invoice)\n- Haus\n- Vertrag\n- Urlaub\n\n<document>\n" + text + "\n</document>\nAnswer as JSON."
	r := ask(t, s, map[string]any{"response_format": msg{"type": "json_schema", "json_schema": msg{"name": "document", "schema": json.RawMessage(factSchema)}}},
		msg{"role": "system", "content": "You read letters."}, msg{"role": "user", "content": prompt})
	var a answer
	if err := json.Unmarshal([]byte(r.Content), &a); err != nil {
		t.Fatalf("%v: %s", err, r.Content)
	}
	return a
}

func TestExtractsGermanAndEnglish(t *testing.T) {
	t.Parallel()
	s := start(t, fakeai.Options{})
	check := func(what, got, want string) {
		t.Helper()
		if got != want {
			t.Errorf("%s = %q, want %q", what, got, want)
		}
	}
	a := read(t, s, power)
	check("title", a.Title, "Stromrechnung November 2026 – Stadtwerke Falkenbrück GmbH")
	check("date", a.DocDate, "2026-11-14")
	check("correspondent", a.Correspondent, "Stadtwerke Falkenbrück GmbH")
	check("lang", a.Lang, "de")
	check("category", a.Category, "electricity")
	check("tags", strings.Join(a.Tags, ","), "typ:rechnung")
	check("persons", strings.Join(a.Persons, ","), "Anna Beispiel")
	check("gross", a.fact("gross"), "89.90 EUR")
	check("net", a.fact("net"), "75.55 EUR")
	check("tax", a.fact("tax"), "14.35 EUR")
	check("number", a.fact("invoice_number"), "SW-2026-0815")
	check("customer", a.fact("customer_number"), "4711-22")
	check("due", a.fact("due_date"), "2026-11-28")
	check("iban", a.fact("iban"), "DE02120300000000202051")
	if a.Confidence < 0.9 {
		t.Errorf("confidence = %v", a.Confidence)
	}

	a = read(t, s, plumber)
	check("title", a.Title, "Craftsmen invoice September 2026 – Brook & Sons Plumbing Ltd")
	check("date", a.DocDate, "2026-09-03")
	check("lang", a.Lang, "en")
	check("category", a.Category, "craftsmen")
	check("gross", a.fact("gross"), "1344.00 GBP")
	check("net", a.fact("net"), "1120.00 GBP")
	check("due", a.fact("due_date"), "2026-09-17")
	check("number", a.fact("invoice_number"), "BS-1042")

	a = read(t, s, phone)
	check("title", a.Title, "Ihr Mobilfunkvertrag")
	check("date", a.DocDate, "2025-04-01")
	check("category", a.Category, "telecom")
	check("tags", strings.Join(a.Tags, ","), "Vertrag")
	check("persons", strings.Join(a.Persons, ","), "Ben Beispiel")
	check("end", a.fact("contract_end"), "2027-03-31")
	check("notice", a.fact("notice_period_days"), "90")

	a = read(t, s, "Weberei Beispiel GmbH\nGehaltsabrechnung November 2026\nDatum: 28.11.2026\nGesamtbetrag 2.450,00 EUR\nAuszahlung 1.720,00 EUR")
	check("a payslip is nothing to pay", a.fact("gross"), "")

	a = read(t, s, "Notiz\nMilch und Brot holen")
	if a.Category != "other" || len(a.Facts) != 0 || a.Confidence > 0.7 || a.DocDate != "" {
		t.Errorf("a note: %+v", a)
	}
}

var tools = json.RawMessage(`[
	{"type":"function","function":{"name":"search_documents","parameters":{"type":"object","required":["query"],"properties":{"query":{"type":"string"},"from":{"type":"string"},"to":{"type":"string"}}}}},
	{"type":"function","function":{"name":"get_document","parameters":{"type":"object","required":["id"],"properties":{"id":{"type":"string"},"pages":{"type":"array","items":{"type":"integer"}}}}}},
	{"type":"function","function":{"name":"query_facts","parameters":{"type":"object","required":["aggregate"],"properties":{"aggregate":{"type":"string","enum":["sum","count"]},"category":{"type":"string"},"from":{"type":"string"},"to":{"type":"string"},"group_by":{"type":"array","items":{"type":"string","enum":["month","category"]}}}}}},
	{"type":"function","function":{"name":"list_tags","parameters":{"type":"object","properties":{}}}},
	{"type":"function","function":{"name":"create_reminder","parameters":{"type":"object","required":["document_id","date"],"properties":{"document_id":{"type":"string"},"date":{"type":"string"},"note":{"type":"string"}}}}}]`)

const contract = "0190a000-0000-7000-8000-000000000001"

// run plays the chat loop with fixed tool results.
func run(t *testing.T, s *fakeai.Server, system, question string, results map[string]string) (answer string, used []string) {
	t.Helper()
	messages := []msg{{"role": "system", "content": system}, {"role": "user", "content": question}}
	for range 6 {
		r := ask(t, s, map[string]any{"tools": tools}, messages...)
		if len(r.ToolCalls) == 0 {
			return r.Content, used
		}
		c := r.ToolCalls[0]
		used = append(used, c.Function.Name+c.Function.Arguments)
		messages = append(messages,
			msg{"role": "assistant", "content": "", "tool_calls": []msg{{"id": c.ID, "type": "function", "function": msg{"name": c.Function.Name, "arguments": c.Function.Arguments}}}},
			msg{"role": "tool", "tool_call_id": c.ID, "content": results[c.Function.Name]})
	}
	t.Fatalf("no end: %v", used)
	return "", nil
}

func TestChatUsesToolsAndCites(t *testing.T) {
	t.Parallel()
	s := start(t, fakeai.Options{})
	results := map[string]string{
		"search_documents": `{"documents":[{"id":"` + contract + `","title":"Mobilfunkvertrag","page":2,"text":"Es gilt eine Kündigungsfrist von drei Monaten."}]}`,
		"get_document":     `<document id="` + contract + `" title="Mobilfunkvertrag" page="2">` + phone + `</document>`,
		"query_facts":      `{"rows":[{"group":{},"value":"1012.46","currency":"EUR","count":12}],"documents":[{"id":"` + contract + `","title":"Stromrechnung"}]}`,
		"list_tags":        `[{"name":"Vertrag"},{"name":"Haus"}]`,
		"create_reminder":  `{"state":"open"}`,
	}
	system := "Cite as [doc:DOCUMENT_ID, p. PAGE]."
	ref := "[doc:" + contract + ", p. 2]"

	got, used := run(t, s, system, "Welche Kündigungsfrist hat mein Handyvertrag?", results)
	if len(used) != 2 || !strings.Contains(used[0], "Handyvertrag") || !strings.Contains(used[1], contract) {
		t.Errorf("tools: %q", used)
	}
	if !strings.Contains(got, ref) || !strings.Contains(got, "31.03.2027") || !strings.Contains(got, "Kündigungsfrist") {
		t.Errorf("answer: %s", got)
	}

	got, used = run(t, s, system, "Wie viel haben wir 2025 für Strom bezahlt?", results)
	if want := `query_facts{"aggregate":"sum","category":"Strom","from":"2025-01-01","to":"2025-12-31"}`; len(used) != 1 || used[0] != want {
		t.Errorf("tools: %q, want %s", used, want)
	}
	if !strings.Contains(got, "1.012,46 €") || !strings.Contains(got, contract) {
		t.Errorf("answer: %s", got)
	}

	got, _ = run(t, s, "Cite sources by number, like [1].", "How much did we pay for electricity in 2025?", results)
	if !strings.Contains(got, "€1,012.46") || !strings.Contains(got, "[1]") {
		t.Errorf("answer: %s", got)
	}

	if got, _ = run(t, s, "", "Welche Tags gibt es?", results); got != "Diese Tags gibt es: Haus, Vertrag." {
		t.Errorf("answer: %s", got)
	}
	_, used = run(t, s, "", "Erinnere mich am 1.2.2027 an den Mobilfunkvertrag", results)
	if len(used) != 2 || !strings.Contains(used[1], `"date":"2027-02-01"`) || !strings.Contains(used[1], contract) {
		t.Errorf("tools: %q", used)
	}
	got, used = run(t, s, "The user looks at document "+contract+".", "Wann läuft der Vertrag aus?", results)
	if len(used) != 1 || !strings.HasPrefix(used[0], "get_document") || !strings.Contains(got, "31.03.2027") {
		t.Errorf("about a document: %q, %s", used, got)
	}
	if _, used = run(t, s, "Tenant: "+contract, "Wann läuft der Vertrag aus?", results); !strings.HasPrefix(used[0], "search_documents") {
		t.Errorf("took the tenant for a document: %q", used)
	}
	got, _ = run(t, s, "", "Wo ist mein Reisepass?", map[string]string{"search_documents": `{"documents":[]}`})
	if !strings.Contains(got, "nichts gefunden") {
		t.Errorf("answer: %s", got)
	}
	if got, used = run(t, s, "", "Hallo!", nil); len(used) != 0 || !strings.HasPrefix(got, "Hallo") {
		t.Errorf("greeting: %q, %s", used, got)
	}
}

func TestEmbeddingsPutRelatedTextsTogether(t *testing.T) {
	t.Parallel()
	s := start(t, fakeai.Options{})
	status, b := post(t, s, "/embeddings", msg{"model": "BAAI/bge-m3", "input": []string{"What did we pay for electricity?", power, phone}})
	var out struct {
		Data []struct {
			Index     int
			Embedding []float64
		}
	}
	if err := json.Unmarshal(b, &out); err != nil || status != 200 || len(out.Data) != 3 {
		t.Fatalf("status %d, %v", status, err)
	}
	v := make([][]float64, 3)
	for _, d := range out.Data {
		v[d.Index] = d.Embedding
	}
	dot := func(a, b []float64) (sum float64) {
		for i := range a {
			sum += a[i] * b[i]
		}
		return sum
	}
	if len(v[0]) != 1024 || math.Abs(dot(v[0], v[0])-1) > 1e-3 {
		t.Errorf("%d dimensions, length %v", len(v[0]), dot(v[0], v[0]))
	}
	if near, far := dot(v[0], v[1]), dot(v[0], v[2]); near <= far+0.1 {
		t.Errorf("electricity is as close to the phone contract (%v) as to the bill (%v)", far, near)
	}
}

func TestOCRReturnsTheTrueText(t *testing.T) {
	t.Parallel()
	s := start(t, fakeai.Options{Known: []string{plumber, phone}})
	s.Know(power)
	scan, err := fakeai.ScanPDF(power, "Ein ganz anderer Brief, den niemand kennt.\nMit freundlichen Grüßen")
	if err != nil {
		t.Fatal(err)
	}
	status, b := post(t, s, "/ocr", msg{"model": "mistral-ocr-latest", "document": msg{"type": "document_url",
		"document_url": "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(scan)}})
	var out struct {
		Pages []struct {
			Index    int
			Markdown string
		}
	}
	if err := json.Unmarshal(b, &out); err != nil || status != 200 || len(out.Pages) != 2 {
		t.Fatalf("status %d, %v: %.300s", status, err, b)
	}
	if out.Pages[0].Markdown != power || out.Pages[1].Index != 1 || !strings.Contains(out.Pages[1].Markdown, "niemand kennt") {
		t.Errorf("pages: %+v", out.Pages)
	}
	if !s.Saw("SW-2026-0815") || s.Saw("BS-1042") {
		t.Error("the log does not show what was on the scan")
	}

	img, err := fakeai.ScanImage(plumber, 0)
	if err != nil {
		t.Fatal(err)
	}
	var photo bytes.Buffer
	if err := jpeg.Encode(&photo, img, nil); err != nil {
		t.Fatal(err)
	}
	status, b = post(t, s, "/ocr", msg{"model": "mistral-ocr-latest", "document": msg{"type": "image_url",
		"image_url": "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(photo.Bytes())}})
	if status != 200 || !strings.Contains(string(b), "BS-1042") {
		t.Errorf("image: %d %.300s", status, b)
	}
}

func TestStreams(t *testing.T) {
	t.Parallel()
	s := start(t, fakeai.Options{})
	_, b := post(t, s, "/chat/completions", msg{"model": "zai-org/GLM-5.3", "stream": true, "stream_options": msg{"include_usage": true},
		"tools": tools, "messages": []msg{{"role": "user", "content": "Hallo!"}}})
	text, usage, done := "", false, false
	for sc := bufio.NewScanner(bytes.NewReader(b)); sc.Scan(); {
		data, ok := strings.CutPrefix(sc.Text(), "data: ")
		if !ok {
			continue
		}
		if data == "[DONE]" {
			done = true
			continue
		}
		var chunk struct {
			Choices []struct{ Delta struct{ Content string } }
			Usage   *struct{}
		}
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			t.Fatal(err)
		}
		for _, c := range chunk.Choices {
			text += c.Delta.Content
		}
		usage = usage || chunk.Usage != nil
	}
	if !strings.HasPrefix(text, "Hallo! Frag mich") || !usage || !done {
		t.Errorf("text %q, usage %v, done %v", text, usage, done)
	}
}

func TestIsStrictAndFailsOnRequest(t *testing.T) {
	t.Parallel()
	s := start(t, fakeai.Options{})
	user := []msg{{"role": "user", "content": "Hallo"}}
	for name, c := range map[string]struct {
		path   string
		body   msg
		status int
	}{
		"unknown model":      {"/chat/completions", msg{"model": "nope", "messages": user}, 401},
		"embedding as chat":  {"/chat/completions", msg{"model": "BAAI/bge-m3", "messages": user}, 404},
		"no user":            {"/chat/completions", msg{"model": "chat", "messages": []msg{{"role": "system", "content": "x"}}}, 400},
		"result of no call":  {"/chat/completions", msg{"model": "chat", "messages": append(slices.Clone(user), msg{"role": "tool", "tool_call_id": "x", "content": ""})}, 400},
		"dimensions":         {"/embeddings", msg{"model": "BAAI/bge-m3", "input": "x", "dimensions": 256}, 400},
		"file by link":       {"/ocr", msg{"model": "ocr", "document": msg{"type": "document_url", "document_url": "https://example.org/a.pdf"}}, 400},
		"other Mistral path": {"/files", msg{}, 404},
	} {
		if status, b := post(t, s, c.path, c.body); status != c.status {
			t.Errorf("%s: %d, want %d: %s", name, status, c.status, b)
		}
	}

	s.Reset()
	resp, err := http.Post(s.URL+"/_fake/failures", "application/json", strings.NewReader(`{"path":"chat","times":2,"status":429,"message":"ResourceExhausted - rate limit exceeded"}`)) //nolint:noctx // test
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	var got []int
	for range 3 {
		status, _ := post(t, s, "/chat/completions", msg{"model": "chat", "messages": user})
		got = append(got, status)
	}
	if !slices.Equal(got, []int{429, 429, 200}) {
		t.Errorf("statuses %v", got)
	}
	if log := s.Requests("chat"); len(log) != 3 || log[0].Status != 429 || log[2].Status != 200 || log[2].Model != "chat" {
		t.Errorf("log: %+v", log)
	}
	if !s.Saw("Hallo") {
		t.Error("the log has no text")
	}
}
