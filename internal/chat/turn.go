package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	maxQuestion = 8000    // characters
	maxSteps    = 8       // requests to the model for one answer
	maxActSteps = 16      // the same if it may change something
	maxCalls    = 6       // tools in one step
	maxOutput   = 200_000 // bytes of tool results in one turn
	maxPast     = 120_000 // bytes of earlier tool results
	maxHistory  = 300_000 // bytes of earlier messages with those results
	maxTries    = 3       // of a request, when rights change at that moment
	shortTitle  = 60      // characters; a longer question gets a title from the model
	titleTime   = 8 * time.Second
	saveTime    = 10 * time.Second
	pingEvery   = 15 * time.Second // keeps proxies from closing a silent stream

	codeUnavailable = "ai_unavailable"
)

var errStopped = errors.New("chat: stopped")

func (s *service) send(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Content string `json:"content"`
	}](r)
	if err != nil {
		return err
	}
	content := strings.TrimSpace(clean(in.Content))
	if content == "" {
		return httpx.Invalid("content", "required")
	}
	if utf8.RuneCountInString(content) > maxQuestion {
		return httpx.Invalid("content", "too_long")
	}
	return s.answer(w, r, id, content)
}

func (s *service) regenerate(w http.ResponseWriter, r *http.Request) error {
	id, err := httpx.PathID(r, "id")
	if err != nil {
		return err
	}
	return s.answer(w, r, id, "")
}

// answer runs a turn: for a new question, or again for the last one.
func (s *service) answer(w http.ResponseWriter, r *http.Request, id model.ID, content string) error {
	actor, ok := tenancy.For(r.Context())
	if !ok || actor.UserID == "" {
		return httpx.ErrUnauthorized
	}
	if has, err := s.app.HasAI(r.Context()); err != nil {
		return err
	} else if !has {
		return httpx.ErrUnavailable.With("AI is not set up.")
	}
	again := content == ""
	asked := time.Now()
	ctx, stop := context.WithCancel(r.Context())
	defer stop()
	defer context.AfterFunc(s.life, stop)()
	// A question is kept even if the client leaves before it is its turn.
	keep := ctx
	if !again {
		var cancel context.CancelFunc
		keep, cancel = context.WithTimeout(context.WithoutCancel(r.Context()), s.chatPatience+saveTime)
		defer cancel()
	}
	turnID, err := s.enter(keep, id)
	if err != nil {
		return err
	}
	defer s.leave(r.Context(), turnID)

	t := &turn{service: s, id: turnID, chat: id, user: actor.UserID}
	title := ""
	// People regenerate after they have stopped an answer. The server may not
	// have noticed yet, so the old turn is told to end.
	err = s.begin(keep, id, turnID, again, func(ctx context.Context, tx pgx.Tx) error {
		chat, err := loadChat(ctx, tx, id)
		if err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select locale from users where id = app_user()`).Scan(&t.locale); err != nil {
			return err
		}
		messages, err := loadMessages(ctx, tx, id)
		if err != nil {
			return err
		}
		if again {
			at, err := lastQuestion(messages)
			if err != nil {
				return err
			}
			for _, m := range messages[at+1:] {
				t.hadAnswer = t.hadAnswer || m.question == messages[at].id && strings.TrimSpace(m.content) != ""
			}
			t.past, t.question = messages[:at], messages[at]
			// What was only proposed goes with the old answer. What was done stays.
			_, err = tx.Exec(ctx, `delete from chat_actions where question_id = $1 and state = 'open'`, t.question.id)
			return err
		}
		if chat.Title == "" {
			title = firstTitle(content)
		}
		t.past = messages
		t.question, err = ask(ctx, tx, id, content, title)
		return err
	})
	if err != nil {
		return err
	}
	if !again {
		s.app.Metrics.ChatMessages.Inc()
	}
	s.app.Metrics.ChatRunning.Inc()
	defer s.app.Metrics.ChatRunning.Dec()
	watching, unwatch := context.WithCancel(context.WithoutCancel(ctx))
	var watch sync.WaitGroup
	watch.Go(func() { s.watch(watching, turnID, stop) })
	defer watch.Wait()
	defer unwatch()
	for i := range t.past {
		t.past[i].markMails()
	}
	t.answer.trace.Mails = true
	t.sources = newSources(t.past)
	t.asked = asked
	t.limit = maxSteps
	t.live = tools.Live{Base: s.app.Config.BaseURL}
	t.out = newOutput(w, stop)
	defer t.out.close()

	var titled sync.WaitGroup
	if title != "" && title != content {
		titled.Go(func() { s.improveTitle(ctx, id, turnID, actor.UserID, content, title) })
	}
	runErr := t.run(ctx)
	switch {
	case runErr == nil: // complete, whether or not the client is still there
	case ctx.Err() != nil:
		t.answer.stopped = true
	default:
		t.answer.code = httpx.FromError(runErr).Code
		slog.WarnContext(ctx, "chat turn failed", "chat", id, "error", runErr)
	}
	message, err := t.save(context.WithoutCancel(r.Context()))
	if err != nil && !errors.Is(err, errSuperseded) {
		slog.ErrorContext(ctx, "chat answer not stored", "chat", id, "error", err)
	}
	result := "done"
	switch {
	case t.answer.stopped:
		result = "stopped"
	case runErr != nil || err != nil:
		result = metrics.Error
	}
	s.app.Metrics.ChatAnswers.WithLabelValues(result, strconv.FormatBool(again)).Inc()
	s.app.Metrics.ChatSteps.Observe(float64(t.steps))
	metrics.Since(s.app.Metrics.ChatDuration, asked)
	defer titled.Wait()
	switch {
	case r.Context().Err() != nil: // nobody listens
	case runErr != nil && !t.answer.stopped:
		_ = t.out.send("error", map[string]string{"code": t.answer.code})
		stop()
	case errors.Is(err, errSuperseded):
		_ = t.out.send("error", map[string]string{"code": httpx.ErrConflict.Code})
		stop()
	case err != nil:
		_ = t.out.send("error", map[string]string{"code": httpx.FromError(err).Code})
		stop()
	default:
		titled.Wait() // the client reads the title after "done"
		if len(message.Citations) > 0 {
			_ = t.out.send("citations", map[string]any{"items": message.Citations})
		}
		_ = t.out.send("done", map[string]any{"message": message})
	}
	return nil // the status has been sent long ago
}

// turn is one question being answered.
type turn struct {
	*service
	id        model.ID // in chat_turns
	chat      model.ID
	user      model.ID
	locale    string
	past      []message
	question  message
	hadAnswer bool // the question has one already
	answer    answer
	sources   *sources
	lastDocs  []model.ID // of the request that the text of the answer comes from
	size      int        // of the tool results
	asked     time.Time
	spoke     bool // there was a first word
	steps     int  // requests to the model
	limit     int  // of them
	live      tools.Live
	out       *output
}

// prepared is a request with what it was made from.
type prepared struct {
	ctx     context.Context // with the rights of this moment
	scope   tools.Scope
	mode    model.ChatMode
	request model.ChatRequest
	docs    []model.ID
	names   []tools.Name
}

func (t *turn) run(ctx context.Context) error {
	for n := 0; ; n++ {
		last := n >= t.limit-1
		t.steps++
		var p prepared
		var result model.ChatResult
		var err error
		for range maxTries {
			if p, err = t.prepare(ctx, last); err != nil {
				return err
			}
			t.note(p)
			var text strings.Builder
			t.live.Rest()
			result, err = t.app.Services.AI().Chat(p.ctx, p.request, func(delta string) error {
				if delta = clean(delta); delta == "" {
					return nil
				}
				text.WriteString(delta)
				t.answer.content = text.String()
				return t.show(t.live.Add(delta))
			})
			// A document was withdrawn between our check and that of the AI
			// client. Nothing was sent; take it out and ask again.
			if !errors.Is(err, app.ErrPolicyNone) {
				break
			}
		}
		if errors.Is(err, app.ErrAISilent) && !last {
			t.limit = 0 // it has looked long enough and only has to say it
			continue
		}
		if err != nil {
			return err
		}
		if err := t.show(t.live.Rest()); err != nil {
			return err
		}
		content := clean(result.Message.Content)
		if len(result.Message.ToolCalls) == 0 || last {
			t.answer.content = strings.TrimSpace(content)
			if t.answer.content == "" {
				return &httpx.Error{Status: http.StatusBadGateway, Code: codeUnavailable, Message: "The model gave no answer."}
			}
			return nil
		}
		for i, c := range result.Message.ToolCalls {
			// PostgreSQL cannot store this character in JSON.
			if !json.Valid(c.Arguments) || strings.Contains(string(c.Arguments), `\u0000`) {
				result.Message.ToolCalls[i].Arguments = json.RawMessage(`{}`)
			}
		}
		t.answer.trace.Steps = append(t.answer.trace.Steps, step{Content: content, Calls: result.Message.ToolCalls, docs: p.docs, names: p.names})
		if err := t.call(p, result.Message.ToolCalls); err != nil {
			return err
		}
		t.answer.content = "" // words between the steps are not the answer
	}
}

func (t *turn) show(text string) error {
	if text == "" {
		return nil
	}
	if !t.spoke {
		t.spoke = true
		metrics.Since(t.app.Metrics.ChatFirstText, t.asked)
	}
	return t.out.send("delta", map[string]string{"text": text})
}

// note remembers what the request is made from, before it is sent.
func (t *turn) note(p prepared) {
	t.lastDocs = p.docs
	t.answer.sources = union(t.answer.sources, p.docs)
	for _, n := range p.names {
		if !slices.Contains(t.answer.trace.Names, n) {
			t.answer.trace.Names = append(t.answer.trace.Names, n)
		}
	}
}

func (t *turn) call(p prepared, calls []model.ToolCall) error {
	box := &tools.Box{App: t.app, Number: t.sources.number, Now: t.now, Act: t.act}
	if p.mode == model.ChatRead {
		box.Act = nil
	}
	for i, c := range calls {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		var out tools.Output
		var err error
		start, name := time.Now(), tools.Known(c.Name)
		switch {
		case i >= maxCalls:
			out.Note = "Too many calls at once. Call it again if you still need it."
		case t.size > maxOutput:
			out.Note = "There is no room for more. Answer with what you have."
		default:
			out, err = box.Run(p.ctx, tools.Call{Name: c.Name, Arguments: c.Arguments, Scope: p.scope, Derived: p.docs, Mails: tools.Mails(p.names), Locale: t.locale})
			metrics.Since(t.app.Metrics.ChatToolDuration.WithLabelValues(name), start)
		}
		t.app.Metrics.ChatToolCalls.WithLabelValues(name, tools.Result(out, err)).Inc()
		if err != nil {
			return err
		}
		t.answer.excluded = max(t.answer.excluded, out.Excluded)
		if b, err := json.Marshal(out); err == nil {
			t.size += len(b)
		}
		t.answer.trace.Steps = append(t.answer.trace.Steps, step{CallID: c.ID, Output: &out})
		if i >= maxCalls {
			continue
		}
		summary := model.ToolCallSummary{Name: c.Name, Summary: clip(tools.StripLinks(clean(out.Summary), ""), maxTitle)}
		t.answer.calls = append(t.answer.calls, summary)
		if err := t.out.send("tool", summary); err != nil {
			return err
		}
	}
	return nil
}

// prepare makes the next request from everything that may be sent right now.
func (t *turn) prepare(ctx context.Context, last bool) (p prepared, err error) {
	// Memberships can change while an answer is written.
	actor, err := t.app.DB.Actor(ctx, t.user)
	if err != nil {
		return p, err
	}
	p.ctx = tenancy.With(ctx, actor)
	var available bool
	var known *tools.Vocabulary
	allowed := map[model.ID]bool{}
	var docs, trash []model.ID
	states := map[model.ID]string{}
	var made, others []string // actions that no step in the messages names
	err = t.app.DB.Tx(p.ctx, func(ctx context.Context, tx pgx.Tx) error {
		if p.scope, err = loadScope(ctx, tx, t.chat); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select mode from chats where id = $1`, t.chat).Scan(&p.mode); err != nil {
			return err
		}
		document := p.scope.Document
		docs, trash = []model.ID{}, []model.ID{}
		if document != "" {
			docs = append(docs, document)
		}
		for _, m := range t.past {
			docs = append(docs, m.sources...)
			docs = append(docs, m.trace.documents()...)
			trash = append(trash, m.trace.trash()...)
		}
		docs = append(docs, t.answer.sources...)
		trash = append(trash, t.answer.trace.trash()...)
		docs = append(docs, t.answer.trace.documents()...)
		// What this chat has put into the trash itself it may still know.
		rows, err := tx.Query(ctx, `select distinct unnest(documents) from chat_actions where chat_id = $1 and kind = $2 and state = 'done' and payload #>> '{plan,op}' = 'trash'`,
			t.chat, tools.RemoveDocuments)
		if err != nil {
			return err
		}
		thrown, err := pgx.CollectRows(rows, pgx.RowTo[model.ID])
		if err != nil {
			return err
		}
		trash = append(trash, thrown...)
		rows, err = tx.Query(ctx, `select id from documents d where id = any ($1::uuid[]) and not `+db.WithoutAI(model.DocumentFilter{}, nil)+` and (status <> 'trashed' or id = any ($3::uuid[]))
			and tenant_id <> all ($2::uuid[])`, union(docs, nil), p.scope.Closed, trash)
		if err != nil {
			return err
		}
		var id model.ID
		if _, err := pgx.ForEachRow(rows, []any{&id}, func() error { allowed[id] = true; return nil }); err != nil {
			return err
		}
		if document != "" && !allowed[document] {
			// Only the person learns why.
			var none bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from documents d where id = $1 and (`+db.WithoutAI(model.DocumentFilter{}, nil)+` or tenant_id = any ($2::uuid[])) and status <> 'trashed')`, document, p.scope.Closed).Scan(&none); err != nil {
				return err
			}
			if none {
				t.answer.excluded = max(t.answer.excluded, 1)
			}
		}
		available = allowed[document]
		actions, err := tell(ctx, tx, t.chat)
		if err != nil {
			return err
		}
		for _, a := range actions {
			states[a.id] = a.text
			switch {
			case t.answer.trace.made(a.id) || slices.ContainsFunc(t.past, func(m message) bool { return m.trace.made(a.id) }):
			case a.question == t.question.id && (a.state == model.ActionDone || a.state == model.ActionRunning):
				made = append(made, a.text)
			default:
				others = append(others, a.text)
			}
		}
		known, err = tools.LoadVocabulary(ctx, tx, "", p.scope.Closed)
		return err
	})
	if err != nil {
		return p, err
	}

	b := builder{allowed: allowed, known: known, states: states}
	b.history(t.past)
	b.messages = append(b.messages, model.ChatTurn{Role: model.TurnUser, Content: t.question.content})
	for _, s := range t.answer.trace.Steps {
		b.step(s, b.fits(s.docs, s.names))
	}
	if p.mode != model.ChatRead {
		t.limit = maxActSteps
	}
	system := systemPrompt(t.now(), p.scope, available, p.mode, made, others)
	if last {
		system += lastStep
	}
	p.docs, p.names = union(b.docs, nil), b.names
	p.request = model.ChatRequest{
		Scope:    model.AIScope{Docs: p.docs, NoDocuments: len(p.docs) == 0, Mails: tools.Mails(p.names), Trash: trash},
		Answer:   t.id,
		Messages: append([]model.ChatTurn{{Role: model.TurnSystem, Content: system}}, complete(b.messages)...),
	}
	if !last {
		p.request.Tools = known.Definitions(p.scope, p.mode)
	}
	return p, nil
}

// builder turns stored messages into those for the model. It leaves out what
// may no longer be sent and collects what the rest comes from.
type builder struct {
	allowed  map[model.ID]bool
	known    *tools.Vocabulary
	states   map[model.ID]string // of actions, in words
	messages []model.ChatTurn
	docs     []model.ID
	names    []tools.Name
}

func (b *builder) blocked(id model.ID) bool { return !b.allowed[id] }

// fits reports whether text that was written after reading this may be sent.
func (b *builder) fits(docs []model.ID, names []tools.Name) bool {
	return !slices.ContainsFunc(docs, b.blocked) && !slices.ContainsFunc(names, func(n tools.Name) bool { return !b.known.Knows(n) })
}

func (b *builder) read(docs []model.ID, names []tools.Name) {
	b.docs = append(b.docs, docs...)
	for _, n := range names {
		if !slices.Contains(b.names, n) {
			b.names = append(b.names, n)
		}
	}
}

// step adds a message of the model or a tool result. A tainted message keeps
// only the names of the tools, since a result needs its call.
func (b *builder) step(s step, fits bool) {
	if s.Output != nil {
		text, docs, names := s.Output.Render(b.blocked, b.known.Knows, b.state(s.Output))
		b.messages = append(b.messages, model.ChatTurn{Role: model.TurnTool, ToolCallID: s.CallID, Content: text})
		b.read(docs, names)
		return
	}
	m := model.ChatTurn{Role: model.TurnAssistant, Content: s.Content, ToolCalls: slices.Clone(s.Calls)}
	if fits {
		b.read(s.docs, s.names)
	} else {
		m.Content = ""
		for i := range m.ToolCalls {
			m.ToolCalls[i].Arguments = json.RawMessage(`{}`)
		}
	}
	b.messages = append(b.messages, m)
}

func (b *builder) state(o *tools.Output) string {
	if o.Action == nil {
		return ""
	}
	return cmp.Or(b.states[o.Action.ID], "it is not known how it ended")
}

// history adds the earlier messages, newest first until there is no room.
func (b *builder) history(past []message) {
	type part struct {
		messages []model.ChatTurn
		docs     []model.ID
		names    []tools.Name
	}
	var parts []part
	tooling, total := maxPast, maxHistory
	for _, m := range slices.Backward(past) {
		one := builder{allowed: b.allowed, known: b.known, states: b.states}
		if m.role == model.TurnUser {
			one.messages = []model.ChatTurn{{Role: model.TurnUser, Content: m.content}}
		} else {
			fits := one.fits(m.sources, m.trace.Names)
			for _, s := range m.trace.Steps {
				one.step(s, fits)
			}
			if size := bytes(one.messages); size > tooling {
				one = builder{allowed: b.allowed, known: b.known, states: b.states}
				tooling = 0 // nor those of still older ones
			} else {
				tooling -= size
			}
			switch {
			case !fits:
				one.messages = append(one.messages, model.ChatTurn{Role: model.TurnAssistant, Content: leftOut})
			case m.content != "":
				one.messages = append(one.messages, model.ChatTurn{Role: model.TurnAssistant, Content: m.content})
				one.read(m.sources, m.trace.Names)
			case len(one.messages) > 0:
				one.read(m.sources, m.trace.Names) // the arguments of the calls
			}
		}
		if total -= bytes(one.messages); total < 0 {
			break
		}
		parts = append(parts, part{one.messages, one.docs, one.names})
	}
	for _, p := range slices.Backward(parts) {
		b.messages = append(b.messages, p.messages...)
		b.read(p.docs, p.names)
	}
	// It must begin with a question.
	for len(b.messages) > 0 && b.messages[0].Role != model.TurnUser {
		b.messages = b.messages[1:]
	}
}

// complete adds a result to every call that has none, because the person or a
// failure has ended the turn just then. Providers refuse a call without one.
func complete(messages []model.ChatTurn) (out []model.ChatTurn) {
	answered := map[string]bool{}
	for _, m := range messages {
		answered[m.ToolCallID] = true
	}
	var missing []model.ChatTurn
	for _, m := range messages {
		if m.Role != model.TurnTool {
			out, missing = append(out, missing...), nil
		}
		out = append(out, m)
		for _, c := range m.ToolCalls {
			if !answered[c.ID] {
				missing = append(missing, model.ChatTurn{Role: model.TurnTool, ToolCallID: c.ID, Content: `{"note":"This was interrupted and has no result."}`})
			}
		}
	}
	return append(out, missing...)
}

func bytes(messages []model.ChatTurn) (n int) {
	for _, m := range messages {
		n += len(m.Content)
		for _, c := range m.ToolCalls {
			n += len(c.Arguments)
		}
	}
	return n
}

// markMails takes a message that was stored before the marks for mails as if it
// had read the mail of every document.
func (m *message) markMails() {
	if m.role != model.TurnAssistant || m.trace.Mails {
		return
	}
	m.trace.Mails = true
	for _, id := range m.sources {
		m.trace.Names = append(m.trace.Names, tools.MailOf(id))
	}
	for _, s := range m.trace.Steps {
		if s.Output != nil {
			s.Output.Unmarked()
		}
	}
}

// made reports whether the action belongs to a step of this trace.
func (t *trace) made(action model.ID) bool {
	return slices.ContainsFunc(t.Steps, func(s step) bool { return s.Output != nil && s.Output.Action != nil && s.Output.Action.ID == action })
}

// trash returns the documents that were found in the trash.
func (t *trace) trash() (out []model.ID) {
	for _, s := range t.Steps {
		if s.Output != nil && s.Output.Trash {
			out = append(out, s.Output.Docs()...)
		}
	}
	return out
}

func (t *trace) documents() (out []model.ID) {
	for _, s := range t.Steps {
		if s.Output != nil {
			out = append(out, s.Output.Docs()...)
		}
	}
	return out
}

func union(a, b []model.ID) []model.ID {
	out := slices.Concat([]model.ID{}, a, b)
	slices.Sort(out)
	return slices.Compact(out)
}

// save stores the answer, complete or not, and returns it as the client sees it.
func (t *turn) save(ctx context.Context) (message model.ChatMessage, err error) {
	ctx, cancel := context.WithTimeout(ctx, saveTime)
	defer cancel()
	a := &t.answer
	a.content = strings.TrimSpace(tools.StripLinks(a.content, t.app.Config.BaseURL))
	if t.hadAnswer && strings.TrimSpace(a.content) == "" {
		return message, errSuperseded // better the old answer than none
	}
	actor, err := t.app.DB.Actor(ctx, t.user)
	if err != nil {
		return message, err
	}
	err = t.app.DB.Tx(tenancy.With(ctx, actor), func(ctx context.Context, tx pgx.Tx) error {
		read := slices.DeleteFunc(t.sources.documents(), func(id model.ID) bool { return !slices.Contains(t.lastDocs, id) })
		titles, err := visible(ctx, tx, read)
		if err != nil {
			return err
		}
		var text string
		text, a.citations = t.sources.cite(a.content, titles)
		original := a.content
		a.content = text
		if err := store(ctx, tx, t.chat, t.id, t.question.id, a); err != nil {
			a.content = original
			return err
		}
		list, err := showMessages(ctx, tx, t.chat, a.id)
		if err == nil && len(list) == 1 {
			message = list[0]
		}
		return err
	})
	return message, err
}

func firstTitle(content string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(tools.StripLinks(content, "")), "\n")
	line = strings.Join(strings.Fields(line), " ")
	if utf8.RuneCountInString(line) <= shortTitle {
		return line
	}
	line = clip(line, shortTitle-1)
	if i := strings.LastIndex(line, " "); i > shortTitle/2 {
		line = line[:i]
	}
	return strings.TrimRight(line, " ,.;:-") + "…"
}

// improveTitle replaces the beginning of a long question by a title of the
// model, unless the person has already chosen one.
func (s *service) improveTitle(ctx context.Context, chat, turn, user model.ID, content, current string) {
	ctx, cancel := context.WithTimeout(ctx, titleTime)
	defer cancel()
	r, err := s.app.Services.AI().Chat(ctx, model.ChatRequest{
		Scope: model.AIScope{NoDocuments: true}, Use: model.UseExtract, MaxTokens: 1000, Answer: turn,
		Messages: []model.ChatTurn{{Role: model.TurnSystem, Content: titleRequest}, {Role: model.TurnUser, Content: content}},
	}, nil)
	if err != nil {
		slog.InfoContext(ctx, "no title for a chat", "chat", chat, "error", err)
		return
	}
	line, _, _ := strings.Cut(strings.TrimSpace(tools.StripLinks(clean(r.Message.Content), "")), "\n")
	title := clip(strings.Trim(line, " \"'„“”*#."), shortTitle)
	if title == "" {
		return
	}
	err = s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update chats set title = $3 where id = $1 and title = $2`, chat, current, title)
		return err
	})
	if err != nil {
		slog.WarnContext(ctx, "title of a chat not stored", "chat", chat, "user", user, "error", err)
	}
}

// clean removes what PostgreSQL cannot store as text.
func clean(s string) string {
	return strings.ReplaceAll(strings.ToValidUTF8(s, "\uFFFD"), "\x00", "")
}

// output is the event stream to the client. A failed write means that the
// client is gone, which ends the turn.
type output struct {
	mu     sync.Mutex
	stream *httpx.Stream
	stop   context.CancelFunc
	end    chan struct{}
	pings  sync.WaitGroup
}

func newOutput(w http.ResponseWriter, stop context.CancelFunc) *output {
	o := &output{stream: httpx.NewStream(w), stop: stop, end: make(chan struct{})}
	o.pings.Go(func() {
		tick := time.NewTicker(pingEvery)
		defer tick.Stop()
		for {
			select {
			case <-o.end:
				return
			case <-tick.C:
				_ = o.send("ping", struct{}{})
			}
		}
	})
	return o
}

func (o *output) send(event string, v any) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := o.stream.Send(event, v); err != nil {
		o.stop()
		return errStopped
	}
	return nil
}

func (o *output) close() {
	close(o.end)
	o.pings.Wait()
}
