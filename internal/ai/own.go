package ai

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/outbound"
	"aktenfuchs/internal/tenancy"
)

const (
	testTime    = 90 * time.Second
	testTokens  = 2000 // some models think before they answer
	listTime    = 15 * time.Second
	maxList     = 4 << 20
	maxModels   = 500
	maxKey      = 1000
	maxName     = 200
	testMissing = "missing" // the provider does not have it
)

// What a test looks at.
const (
	testChat       = "chat"
	testTools      = "tools"
	testStructured = "structured"
	testMeaning    = "meaning"
	testScans      = "scans"
)

var (
	errNoKey     = httpx.Invalid("key", "required").With("The key is missing.")
	errTooOften  = httpx.ErrRateLimited.With("Too many tests. Wait a little.")
	errNotUsable = &httpx.Error{Status: http.StatusUnprocessableEntity, Code: "ai_not_usable", Message: "This provider cannot do what is needed."}
)

// ownInput is what somebody enters about their own account.
type ownInput struct {
	Kind         string  `json:"kind"`
	BaseURL      string  `json:"baseUrl"`
	Key          string  `json:"key"`     // empty: the one that is stored, if it is for the same address
	ScanKey      *string `json:"scanKey"` // for Mistral; nil: keep it, empty: none
	ModelChat    string  `json:"modelChat"`
	ModelExtract string  `json:"modelExtract"`
}

func (s *service) ownRoutes(a *app.App) {
	a.Handle("POST /me/ai/own/models", s.ownModels)
	a.Handle("POST /me/ai/own/test", s.testOwn)
	a.Handle("PUT /me/ai/own", s.saveOwn)
	a.Handle("PATCH /me/ai/own", s.capOwn)
	a.Handle("DELETE /me/ai/own", s.removeOwn)
	a.Handle("PATCH /me/ai/tenants/{id}", s.changeTenant)
}

// own adds the account of the person to what they see of their use.
func (s *service) readOwn(ctx context.Context, tx pgx.Tx, out *model.MyAI) error {
	if err := tx.QueryRow(ctx, `select app_ai_own_allowed()`).Scan(&out.OwnAllowed); err != nil {
		return err
	}
	var a model.OwnAI
	var embed string
	var chat, documents, search float64
	var dollars bool
	err := tx.QueryRow(ctx, `select kind, base_url, has_scan_key, model_chat, model_extract, model_embed, cap::float8, problem, problem_at, refusal,
			chat::float8, document::float8, search::float8, priced, dollars, waiting from app_ai_own_mine()`).
		Scan(&a.Kind, &a.BaseURL, &a.HasScanKey, &a.ModelChat, &a.ModelExtract, &embed, &a.Cap, &a.Problem, &a.ProblemAt, &a.Refusal,
			&chat, &documents, &search, &a.Priced, &dollars, &a.Waiting)
	switch {
	case err == nil:
		a.Meaning, a.Spent, a.EURPerUSD = a.Kind == hetzner || embed != "", total(chat, documents, search), s.rate(dollars)
		out.Own = &a
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	rows, err := tx.Query(ctx, `select id, name, person, goes, owner, others, kind, base_url, set_by, set_by_me, set_at from app_ai_my_tenants()`)
	if err != nil {
		return err
	}
	out.Tenants, err = pgx.CollectRows(rows, pgx.RowToStructByPos[model.AITenant])
	return err
}

// entered checks what somebody has typed in and completes the keys.
func (s *service) entered(r *http.Request) (in ownInput, keys secrets, err error) {
	if in, err = httpx.Decode[ownInput](r); err != nil {
		return in, keys, err
	}
	in.Key, in.BaseURL = strings.TrimSpace(in.Key), strings.TrimRight(strings.TrimSpace(in.BaseURL), "/")
	in.ModelChat, in.ModelExtract = strings.TrimSpace(in.ModelChat), strings.TrimSpace(in.ModelExtract)
	switch in.Kind {
	case hetzner:
		in.BaseURL, in.ModelChat, in.ModelExtract = "", "", ""
	case other:
		if err := outbound.CheckURL(s.cfg, in.BaseURL); err != nil {
			return in, keys, outbound.FieldError("baseUrl", err)
		}
		if strings.ContainsAny(in.BaseURL, "?") {
			return in, keys, httpx.Invalid("baseUrl", "invalid")
		}
	default:
		return in, keys, httpx.Invalid("kind", "invalid")
	}
	if len(in.Key) > maxKey || !printable(in.Key) {
		return in, keys, httpx.Invalid("key", "invalid")
	}
	if len(in.ModelChat) > maxName || len(in.ModelExtract) > maxName {
		return in, keys, httpx.Invalid("modelChat", "too_long")
	}
	var kind, url *string
	var sealed []byte
	var allowed bool
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `select app_ai_own_allowed(), (select kind from app_ai_own_mine()), (select base_url from app_ai_own_mine()), app_ai_own_secret()`).
			Scan(&allowed, &kind, &url, &sealed)
	}); err != nil {
		return in, keys, err
	}
	if !allowed {
		return in, keys, app.ErrAIOwnOff
	}
	var stored secrets
	if sealed != nil {
		// If it cannot be opened, the person has to enter the keys again.
		stored, _ = s.open(sealed)
	}
	// A key goes only to the address it was entered for.
	if keys.Key = in.Key; keys.Key == "" && kind != nil && *kind == in.Kind && *url == in.BaseURL {
		keys.Key = stored.Key
	}
	if keys.Key == "" {
		return in, keys, errNoKey
	}
	keys.ScanKey = stored.ScanKey
	if in.ScanKey != nil {
		if keys.ScanKey = strings.TrimSpace(*in.ScanKey); len(keys.ScanKey) > maxKey || !printable(keys.ScanKey) {
			return in, keys, httpx.Invalid("scanKey", "invalid")
		}
	}
	return in, keys, nil
}

// printable reports whether s can stand in a header.
func printable(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r <= ' ' || r > '~' })
}

// candidate is the route that a test takes. It has an account name of its own,
// so that no metric names the provider and its limits hold nobody else up.
func (s *service) candidate(ctx context.Context, in ownInput, keys secrets) route {
	actor, _ := tenancy.For(ctx)
	to := s.ownRoute(in.Kind, in.BaseURL, in.ModelChat, in.ModelExtract, "")
	to.account, to.key, to.scanKey = "test "+actor.UserID, keys.Key, keys.ScanKey
	return to
}

// ownModels lists what a provider offers.
func (s *service) ownModels(w http.ResponseWriter, r *http.Request) error {
	in, keys, err := s.entered(r)
	if err != nil {
		return err
	}
	if !s.tests.Allow(string(s.candidate(r.Context(), in, keys).account)) {
		return errTooOften
	}
	to := s.candidate(r.Context(), in, keys)
	names, err := s.list(r.Context(), to.client, to.url, to.key)
	out := struct {
		Items   []string `json:"items"`
		Problem string   `json:"problem,omitempty"`
	}{Items: append([]string{}, names...), Problem: testProblem(err)}
	return httpx.JSON(w, http.StatusOK, out)
}

func (s *service) list(ctx context.Context, client *http.Client, url, key string) ([]string, error) {
	ctx, cancel := context.WithTimeout(ctx, listTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/models", nil)
	if err != nil {
		return nil, errors.New("ai: the address of the provider is not valid")
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := client.Do(req)
	if err != nil {
		return nil, networkFailure(ctx)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, statusFailure(resp.StatusCode, 0, false)
	}
	var a struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := decode(io.LimitReader(resp.Body, maxList), &a); err != nil {
		return nil, err
	}
	var names []string
	for _, m := range a.Data {
		if m.ID != "" && len(m.ID) <= maxName {
			names = append(names, m.ID)
		}
	}
	slices.SortFunc(names, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
	names = slices.Compact(names)
	return names[:min(len(names), maxModels)], nil
}

// sameModel compares names as providers write them: BAAI/bge-m3, bge-m3:latest.
func sameModel(a, b string) bool {
	plain := func(s string) string {
		s = strings.ToLower(s[strings.LastIndex(s, "/")+1:])
		s, _, _ = strings.Cut(s, ":")
		return s
	}
	return plain(a) == plain(b)
}

func testProblem(err error) string {
	if err == nil {
		return ""
	}
	if f, ok := errors.AsType[*failure](err); ok {
		if f.why == whyRateLimited {
			return whyRateLimited
		}
		if p := problemOf(f); p != "" {
			return p
		}
		return problemAnswer
	}
	return problemUnreachable
}

// probe finds out what works with a provider. It sends only sentences that are
// written here. to gets the model for vectors and the traits.
func (s *service) probe(ctx context.Context, to *route) (out model.AITest, err error) {
	ctx, cancel := context.WithTimeout(ctx, testTime)
	defer cancel()
	ask := func(to route, req wireRequest, read func(io.Reader) error) error {
		req.MaxTokens = max(to.room(model.UseChat, testTokens), to.room(model.UseExtract, testTokens))
		if !to.foreign {
			req.Effort = to.efforts[model.UseChat]
			if req.Model == to.extract {
				req.Effort = to.efforts[model.UseExtract]
			}
		}
		to.fit(&req)
		body, err := json.Marshal(req)
		if err != nil {
			return err
		}
		c := call{to: to, provider: to.provider, model: req.Model, operation: testChat, idle: req.Stream,
			read: func(b io.Reader, _ time.Time) (tokens, error) { return tokens{}, read(b) }}
		_, _, err = s.try(ctx, c, to.url+"/chat/completions", to.key, body)
		return err
	}
	user := func(text string) []wireMessage { return []wireMessage{{Role: model.TurnUser, Content: text}} }

	chat := func(to route) error {
		st := &stream{onText: func(string) error { return nil }, onFirst: func() {}}
		if err := ask(to, wireRequest{Model: to.chat, Stream: true, StreamOptions: map[string]bool{"include_usage": true},
			Messages: user("Say good morning in one short sentence.")}, st.read); err != nil {
			return err
		}
		if strings.TrimSpace(st.text.String()) == "" {
			return badAnswer("the answer is empty")
		}
		return nil
	}
	refused := func(err error) bool {
		f, ok := errors.AsType[*failure](err)
		return ok && f.why == whyRefused
	}
	first := chat(*to)
	if to.foreign && refused(first) { // perhaps because of the name of the limit
		again := *to
		again.Completion = true
		if err := chat(again); err == nil {
			*to, first = again, nil
		}
	}
	add := func(what string, err error) {
		out.Items = append(out.Items, model.AITested{What: what, OK: err == nil, Problem: testProblem(err)})
	}
	add(testChat, first)
	if first != nil {
		return out, ctx.Err()
	}

	var wg sync.WaitGroup
	var tools, structured, meaning, scans error
	var plain bool
	base := *to
	wg.Go(func() {
		st := &stream{onText: func(string) error { return nil }, onFirst: func() {}}
		t := wireTool{Type: "function"}
		t.Function.Name, t.Function.Description = "find_letters", "Finds letters by a word they contain."
		t.Function.Parameters = json.RawMessage(`{"type":"object","properties":{"word":{"type":"string"}},"required":["word"]}`)
		tools = ask(base, wireRequest{Model: base.chat, Stream: true, StreamOptions: map[string]bool{"include_usage": true}, Tools: []wireTool{t},
			Messages: user("Use the tool find_letters to look for letters with the word garden.")}, st.read)
		if tools == nil && (len(st.calls) == 0 || st.calls[0] == nil || st.calls[0].Function.Name != "find_letters") {
			tools = badAnswer("no tool was called")
		}
	})
	wg.Go(func() {
		raw := json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"},"year":{"type":"integer"}},"required":["city","year"],"additionalProperties":false}`)
		var schema node
		if structured = json.Unmarshal(raw, &schema); structured != nil {
			return
		}
		fill := func(to route) error {
			req := wireRequest{Model: to.extract, ResponseFormat: &wireFormat{"json_schema", wireSchema{"letter", true, raw}},
				Messages: user("Read city and year from this line: Sample Town, 3 May 2021.")}
			to.explain(&req, raw)
			var text string
			if err := ask(to, req, func(b io.Reader) (err error) {
				text, _, _, err = readCompletion(b)
				return err
			}); err != nil {
				return err
			}
			var got struct {
				City string `json:"city"`
				Year int    `json:"year"`
			}
			if problem := parse(text, &schema, reflect.ValueOf(&got)); problem != "" || got.Year != 2021 {
				return badAnswer("the answer does not follow the schema")
			}
			return nil
		}
		if structured = fill(base); structured != nil && base.foreign && testProblem(structured) == problemAnswer {
			again := base
			again.Plain = true
			if err := fill(again); err == nil {
				structured, plain = nil, true
			}
		}
	})
	embed := base.embed
	wg.Go(func() {
		if base.foreign {
			names, err := s.list(ctx, base.client, base.url, base.key)
			if err != nil { // not everybody has a list
				names = []string{s.cfg.ModelEmbed}
			}
			i := slices.IndexFunc(names, func(n string) bool { return sameModel(n, s.cfg.ModelEmbed) })
			if i < 0 {
				return
			}
			embed = names[i]
		}
		body, _ := json.Marshal(map[string]any{"model": embed, "input": []string{"Good morning"}})
		_, _, meaning = s.try(ctx, call{to: base, provider: base.provider, model: embed, operation: "embed", read: func(b io.Reader, _ time.Time) (tokens, error) {
			vectors, used, err := readVectors(b, 1)
			if err == nil && len(vectors[0]) != dimensions {
				err = badAnswer("the vectors have another size")
			}
			return used, err
		}}, base.url+"/embeddings", base.key, body)
		if meaning != nil && base.foreign {
			embed = ""
		}
	})
	if base.scanKey != "" {
		wg.Go(func() { _, scans = s.list(ctx, s.http, s.cfg.MistralURL, base.scanKey) })
	}
	wg.Wait()
	to.embed, to.Plain = embed, plain
	add(testTools, tools)
	add(testStructured, structured)
	if embed == "" {
		out.Items = append(out.Items, model.AITested{What: testMeaning, Problem: testMissing})
	} else {
		add(testMeaning, meaning)
	}
	if base.scanKey != "" {
		add(testScans, scans)
	}
	out.Usable = tools == nil && structured == nil && scans == nil && (to.foreign || meaning == nil)
	return out, nil
}

// tested reads what was entered and tests it.
func (s *service) tested(r *http.Request) (in ownInput, keys secrets, to route, out model.AITest, err error) {
	if in, keys, err = s.entered(r); err != nil {
		return in, keys, to, out, err
	}
	if in.Kind == other && in.ModelChat == "" {
		return in, keys, to, out, httpx.Invalid("modelChat", "required")
	}
	if in.ModelExtract == "" {
		in.ModelExtract = in.ModelChat
	}
	to = s.candidate(r.Context(), in, keys)
	if !s.tests.Allow(string(to.account)) {
		return in, keys, to, out, errTooOften
	}
	if out, err = s.probe(r.Context(), &to); err != nil {
		err = fmt.Errorf("test an AI provider: %w", err)
	}
	return in, keys, to, out, err
}

func (s *service) testOwn(w http.ResponseWriter, r *http.Request) error {
	_, _, _, out, err := s.tested(r)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// saveOwn stores an account that can do what is needed.
func (s *service) saveOwn(w http.ResponseWriter, r *http.Request) error {
	in, keys, to, out, err := s.tested(r)
	if err != nil {
		return err
	}
	if !out.Usable {
		return errNotUsable
	}
	sealed, err := s.seal(keys)
	if err != nil {
		return err
	}
	embed := to.embed
	if in.Kind == hetzner {
		embed = ""
	}
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_ai_own_save($1::jsonb, $2)`, db.JSON(map[string]any{"kind": in.Kind, "baseUrl": in.BaseURL,
			"modelChat": in.ModelChat, "modelExtract": in.ModelExtract, "modelEmbed": embed, "traits": to.traits, "hasScanKey": keys.ScanKey != ""}), sealed)
		return err
	}); err != nil {
		return err
	}
	s.noted(r, "", map[string]any{"ownAI": in.Kind})
	return s.mine(w, r)
}

func (s *service) capOwn(w http.ResponseWriter, r *http.Request) error {
	in, err := httpx.Decode[struct{ Cap json.RawMessage }](r)
	if err != nil {
		return err
	}
	v, ok := readCap(in.Cap)
	if !ok || in.Cap == nil {
		return httpx.Invalid("cap", "invalid")
	}
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var found bool
		err := tx.QueryRow(ctx, `select app_ai_own_cap($1::float8::numeric)`, v).Scan(&found)
		if err == nil && !found {
			err = httpx.ErrNotFound
		}
		return err
	}); err != nil {
		return err
	}
	return s.mine(w, r)
}

// removeOwn forgets the account. Its tenants use the AI of the installation
// again, which the page says before.
func (s *service) removeOwn(w http.ResponseWriter, r *http.Request) error {
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select app_ai_own_remove()`)
		return err
	}); err != nil {
		return err
	}
	s.noted(r, "", map[string]any{"ownAI": nil})
	return s.mine(w, r)
}

func (s *service) changeTenant(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Goes   string // mine, installation; empty: keep it
		Others *bool
	}](r)
	if err != nil {
		return err
	}
	if !slices.Contains([]string{"", "mine", "installation"}, in.Goes) {
		return httpx.Invalid("goes", "invalid")
	}
	if err := s.db.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		var ok bool
		err := tx.QueryRow(ctx, `select app_ai_tenant_set($1::uuid, $2, $3)`, id, in.Goes, in.Others).Scan(&ok)
		if err == nil && !ok {
			err = httpx.ErrNotFound
		}
		return err
	}); err != nil {
		return err
	}
	s.noted(r, "", map[string]any{"tenant": id, "goes": in.Goes, "others": in.Others})
	return s.mine(w, r)
}
