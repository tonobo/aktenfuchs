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
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

const (
	maxActions = 20 // of one question, so that no model runs away
	actTime    = 2 * time.Minute
	// So many documents of an action are named to the client.
	shownDocuments = 5

	codeChanged = "changed" // the action is not what the person has agreed to
)

var stateText = map[model.ActionState]string{
	model.ActionOpen: "waits for the person to press the button, nothing has changed yet", model.ActionRunning: "began, and it is not known how it ended",
	model.ActionDone: "done", model.ActionFailed: "failed", model.ActionRejected: "the person said no, nothing has changed",
	model.ActionUndoing: "being undone", model.ActionUndone: "done, and then undone by the person",
}

// proposal is what an action was made from. A confirmed one is planned again
// from the call, with the rights and documents of that moment.
type proposal struct {
	Tool      string          `json:"tool"`
	Arguments json.RawMessage `json:"arguments"`
	Plan      plan            `json:"plan"`
}

type plan struct {
	Op    string        `json:"op"`
	Reach tools.Reach   `json:"reach"`
	Calls []app.Request `json:"calls"`
	Facts []string      `json:"facts,omitempty"`
}

// outcome is the column result.
type outcome struct {
	Failed []model.BulkFailure `json:"failed,omitempty"`
	Error  string              `json:"error,omitempty"`
	Made   []model.ID          `json:"made,omitempty"` // documents
}

// act writes an action down and carries it out if the mode of the chat allows
// it at this moment. Otherwise it waits for the person.
func (t *turn) act(ctx context.Context, c tools.Call, p tools.Plan) (tools.Output, error) {
	// The model has thought for a while. What the person may do now decides.
	actor, err := t.app.DB.Actor(ctx, t.user)
	if err != nil {
		return tools.Output{}, err
	}
	ctx = tenancy.With(ctx, actor)
	now, note, err := (&tools.Box{App: t.app, Now: t.now}).Plan(ctx, c)
	switch {
	case err != nil:
		return tools.Output{}, err
	case note != "":
		return tools.Output{Note: note}, nil
	case !p.Agreed(now):
		return tools.Output{Note: "Something has changed just now. Look again before you go on."}, nil
	}
	p = now
	id, state := model.NewID(), model.ActionOpen
	full := false
	err = t.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		// The turn must still have its place, or two of them could act.
		var stop bool
		err := tx.QueryRow(ctx, `select stop from chat_turns where id = $1 for update`, t.id).Scan(&stop)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && stop {
			return errStopped
		}
		if err != nil {
			return err
		}
		var mode model.ChatMode
		var n, documents int
		if err := tx.QueryRow(ctx, `select mode, (select count(*) from chat_actions where question_id = $2), (select coalesce(sum(cardinality(documents)), 0) from chat_actions where question_id = $2)
			from chats where id = $1 for share`, t.chat, t.question.id).Scan(&mode, &n, &documents); err != nil {
			return err
		}
		if full = n >= maxActions; full || mode == model.ChatRead {
			state = ""
			return nil
		}
		p.Reach = max(p.Reach, tools.ReachOfMany(documents+len(p.Documents)))
		if tools.Does(mode, p.Reach) {
			state = model.ActionRunning
		}
		_, err = tx.Exec(ctx, `insert into chat_actions (id, chat_id, question_id, document_id, documents, kind, summary, payload, state, decided_at)
			values ($1, $2, $3, $4::uuid, $5::uuid[], $6, $7, $8::jsonb, $9, case when $9 = 'running' then now() end)`,
			id, t.chat, t.question.id, first(p.Documents), append([]model.ID{}, p.Documents...), c.Name, p.Summary,
			db.JSON(proposal{c.Name, c.Arguments, plan{p.Op, p.Reach, p.Calls, p.Facts}}), string(state))
		return err
	})
	if err != nil {
		return tools.Output{}, err
	}
	switch {
	case full:
		return tools.Output{Note: "There are too many changes for one question. Tell the person what is left."}, nil
	case state == "":
		return tools.Output{Note: "The person has set this chat to only read. Nothing has changed."}, nil
	}
	out := tools.Output{Action: &tools.Action{ID: id}} // what it does stands on the card
	if state == model.ActionRunning {
		// What has begun is brought to its end, even if the person leaves.
		t.carryOut(ctx, id, p)
	}
	if err := t.showAction(ctx, id); err != nil {
		// The client is gone, which ends the turn elsewhere. The action has to be
		// part of the answer all the same.
		slog.DebugContext(ctx, "action not shown", "action", id, "error", err)
	}
	return out, nil
}

func first(ids []model.ID) model.ID {
	if len(ids) == 0 {
		return ""
	}
	return ids[0]
}

func (t *turn) showAction(ctx context.Context, id model.ID) error {
	var list map[model.ID][]model.ChatAction
	err := t.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		list, err = loadActions(ctx, tx, t.chat)
		return err
	})
	if err != nil {
		return err
	}
	for _, a := range list[t.question.id] {
		if a.ID == id {
			return t.out.send("action", map[string]any{"action": a})
		}
	}
	return nil
}

// carryOut makes the requests of an action that is marked as running, and
// writes down how it ended.
func (s *service) carryOut(ctx context.Context, id model.ID, p tools.Plan) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), actTime)
	defer cancel()
	answers, r := s.requests(ctx, p.Calls)
	state := model.ActionDone
	if r.Error != "" || len(r.Failed) > 0 && len(r.Failed) >= len(p.Documents) {
		state = model.ActionFailed
		r.Error = cmp.Or(r.Error, code(r))
	}
	undo := []app.Request{}
	if p.Undo != nil && len(answers) > 0 {
		requests, err := p.Undo(answers)
		if err != nil {
			slog.ErrorContext(ctx, "no undo for an action of the chat", "action", id, "error", err)
		}
		undo = append(undo, requests...)
	}
	if p.Made != nil && state == model.ActionDone {
		r.Made = p.Made(answers)
	}
	s.settle(ctx, id, state, r, undo)
}

func code(r outcome) string {
	if len(r.Failed) > 0 {
		return r.Failed[0].Code
	}
	return ""
}

// requests makes them one after another until one fails.
func (s *service) requests(ctx context.Context, calls []app.Request) (answers [][]byte, r outcome) {
	for _, c := range calls {
		b, err := s.app.Call(ctx, tools.Fill(c, answers))
		if err != nil {
			e := httpx.FromError(err)
			if e.Status >= http.StatusInternalServerError {
				slog.ErrorContext(ctx, "action of the chat failed", "method", c.Method, "error", err)
			}
			r.Error = e.Code
			return answers, r
		}
		answers = append(answers, b)
		if c.Path == "/documents/bulk" {
			var many model.BulkResult
			if json.Unmarshal(b, &many) == nil {
				r.Failed = append(r.Failed, many.Failed...)
			}
		}
	}
	return answers, r
}

func (s *service) settle(ctx context.Context, id model.ID, state model.ActionState, r outcome, undo []app.Request) {
	err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update chat_actions set state = $2, result = $3::jsonb, undo = $4::jsonb where id = $1`, id, string(state), db.JSON(r), db.JSON(undo))
		return err
	})
	if err != nil { // it stays "running", which says that nobody knows
		slog.ErrorContext(ctx, "end of an action of the chat not stored", "action", id, "error", err)
	}
}

type actionRow struct {
	model.ChatAction
	question model.ID
	all      []model.ID
	lost     bool // one of the documents is deleted, or the person cannot see it any more
}

// shown are the documents that the client gets. Where the person has to agree to
// something serious, that is all of them: the one that matters could be the last.
func (x *actionRow) shown() []model.ID {
	if x.Ask {
		return x.all
	}
	return x.all[:min(len(x.all), shownDocuments)]
}

// farewell reports whether the action itself has taken the documents away. Then
// the person may still read what they have just done, until forget comes by.
func (x *actionRow) farewell() bool {
	return x.State == model.ActionDone && (x.Kind == tools.RemoveDocuments && x.Op == "delete" || x.Kind == tools.ShareDocuments && x.Op == "unshare")
}

// loadActions returns those of a chat by their question. The summary of one
// that names a lost document stays empty.
func loadActions(ctx context.Context, tx pgx.Tx, chat model.ID) (map[model.ID][]model.ChatAction, error) {
	rows, err := tx.Query(ctx, `select a.id, coalesce(a.question_id, a.message_id), a.kind, coalesce(a.payload #>> '{plan,op}', ''), a.summary, a.state, a.documents, a.result, a.undo <> '[]', coalesce((a.payload #>> '{plan,reach}')::int, 0) = $2,
			exists (select unnest(a.documents) except select d.id from documents d where d.id = any (a.documents))
		from chat_actions a where a.chat_id = $1 order by a.created_at, a.id`, chat, int(tools.ReachAsk))
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (x actionRow, err error) {
		var result outcome
		err = r.Scan(&x.ID, &x.question, &x.Kind, &x.Op, &x.Summary, &x.State, &x.all, &result, &x.CanUndo, &x.Ask, &x.lost)
		if x.lost && !x.farewell() {
			x.Summary = ""
		}
		x.Failed, x.Error, x.Count = result.Failed, result.Error, len(x.all)
		x.CanUndo = x.CanUndo && (x.State == model.ActionDone || x.State == model.ActionFailed)
		return x, err
	})
	if err != nil {
		return nil, err
	}
	var named []model.ID
	for _, x := range list {
		named = append(named, x.shown()...)
	}
	titles, err := visible(ctx, tx, named)
	if err != nil {
		return nil, err
	}
	out := map[model.ID][]model.ChatAction{}
	for _, x := range list {
		for _, id := range x.shown() {
			if title, ok := titles[id]; ok {
				x.Documents = append(x.Documents, model.ActionDocument{ID: id, Title: title})
			}
		}
		out[x.question] = append(out[x.question], x.ChatAction)
	}
	return out, nil
}

// decide carries out or refuses what was proposed. Everything is checked again,
// with the rights the person has now.
func (s *service) decide(w http.ResponseWriter, r *http.Request) error {
	id, action, err := actionPath(r)
	if err != nil {
		return err
	}
	in, err := httpx.Decode[struct {
		Confirm *bool `json:"confirm"`
	}](r)
	if err != nil {
		return err
	}
	if in.Confirm == nil {
		return httpx.Invalid("confirm", "required")
	}
	var was struct {
		payload   proposal
		summary   string
		documents []model.ID
	}
	call := tools.Call{}
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := loadChat(ctx, tx, id); err != nil {
			return err
		}
		var state model.ActionState
		// The lock makes the second of two clicks wait and then fail.
		if err := tx.QueryRow(ctx, `select state, payload, summary, documents from chat_actions where id = $1 and chat_id = $2 for update`, action, id).
			Scan(&state, &was.payload, &was.summary, &was.documents); err != nil {
			return err
		}
		if state != model.ActionOpen {
			return httpx.ErrConflict.With("This has been decided already.")
		}
		next := model.ActionRejected
		if *in.Confirm {
			next = model.ActionRunning
		}
		if _, err := tx.Exec(ctx, `update chat_actions set state = $2, decided_at = now() where id = $1`, action, string(next)); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select locale from users where id = app_user()`).Scan(&call.Locale); err != nil {
			return err
		}
		call.Scope, err = loadScope(ctx, tx, id)
		return err
	})
	if err != nil {
		return err
	}
	if *in.Confirm {
		call.Name, call.Arguments = was.payload.Tool, was.payload.Arguments
		now, note, err := (&tools.Box{App: s.app, Now: s.now}).Plan(r.Context(), call)
		agreed := tools.Plan{Op: was.payload.Plan.Op, Reach: was.payload.Plan.Reach, Calls: was.payload.Plan.Calls, Facts: was.payload.Plan.Facts, Documents: was.documents}
		switch {
		case err != nil:
			s.settle(context.WithoutCancel(r.Context()), action, model.ActionFailed, outcome{Error: httpx.FromError(err).Code}, nil)
			return err
		case note != "" || !agreed.Agreed(now):
			s.settle(context.WithoutCancel(r.Context()), action, model.ActionFailed, outcome{Error: codeChanged}, nil)
		default:
			// The card says what happens, also if a title has changed since.
			if err := s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update chat_actions set summary = $2, documents = $3::uuid[] where id = $1`, action, now.Summary, append([]model.ID{}, now.Documents...))
				return err
			}); err != nil {
				s.settle(context.WithoutCancel(r.Context()), action, model.ActionFailed, outcome{Error: httpx.FromError(err).Code}, nil)
				return err
			}
			s.carryOut(r.Context(), action, now)
		}
	}
	return s.answerAction(w, r, id, action)
}

// undo takes back what an action has done.
func (s *service) undo(w http.ResponseWriter, r *http.Request) error {
	id, action, err := actionPath(r)
	if err != nil {
		return err
	}
	var before model.ActionState
	var result outcome
	var calls []app.Request
	err = s.app.DB.Tx(r.Context(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select state, result, undo from chat_actions where id = $1 and chat_id = $2 for update`, action, id).Scan(&before, &result, &calls); err != nil {
			return err
		}
		if before != model.ActionDone && before != model.ActionFailed || len(calls) == 0 {
			return httpx.ErrConflict.With("There is nothing to undo.")
		}
		_, err := tx.Exec(ctx, `update chat_actions set state = 'undoing' where id = $1`, action)
		return err
	})
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), actTime)
	defer cancel()
	switch left, problem, some := s.takeBack(ctx, calls); {
	case len(left) > 0: // can be tried again
		result.Error = problem
		s.settle(ctx, action, before, result, left)
	case !some:
		result.Error = problem
		s.settle(ctx, action, before, result, nil)
	default:
		s.settle(ctx, action, model.ActionUndone, outcome{Error: problem}, nil)
	}
	return s.answerAction(w, r, id, action)
}

// takeBack makes the requests of an undo. None stops the others. What the person
// has changed or removed since stays as it is. left can be tried again, problem
// says why not all went well, and some that anything was taken back.
func (s *service) takeBack(ctx context.Context, calls []app.Request) (left []app.Request, problem string, some bool) {
	newer := func(code string) bool { return code == httpx.ErrConflict.Code || code == httpx.ErrNotFound.Code }
	for _, c := range calls {
		b, err := s.app.Call(ctx, c)
		if err != nil {
			e := httpx.FromError(err)
			if e.Status >= http.StatusInternalServerError {
				slog.ErrorContext(ctx, "undo of an action of the chat failed", "method", c.Method, "error", err)
			}
			if problem = e.Code; !newer(e.Code) {
				left = append(left, c)
			}
			continue
		}
		var many model.BulkResult
		if c.Path != "/documents/bulk" || json.Unmarshal(b, &many) != nil {
			some = true
			continue
		}
		some = some || len(many.OK) > 0
		var again []model.ID
		for _, f := range many.Failed {
			if problem = f.Code; f.Code != httpx.ErrNotFound.Code { // a conflict here can also mean that somebody was just busy
				again = append(again, f.ID)
			}
		}
		if len(again) > 0 {
			left = append(left, tools.Narrow(c, again))
		}
	}
	return left, problem, some
}

// told is what the model learns about an action: how it stands with it now.
type told struct {
	id, question model.ID
	state        model.ActionState
	text         string
}

// tell loads all actions of a chat, for the model. The texts contain ids and
// codes, never a title or a name.
func tell(ctx context.Context, tx pgx.Tx, chat model.ID) ([]told, error) {
	rows, err := tx.Query(ctx, `select id, coalesce(question_id, message_id), state, kind, coalesce(payload #>> '{plan,op}', ''), documents, result from chat_actions where chat_id = $1 order by created_at, id`, chat)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (x told, err error) {
		var kind, op string
		var documents []model.ID
		var result outcome
		if err := r.Scan(&x.id, &x.question, &x.state, &kind, &op, &documents, &result); err != nil {
			return x, err
		}
		x.text = strings.TrimSpace(kind+" "+op) + ", " + strconv.Itoa(len(documents)) + " document(s): " + stateText[x.state]
		switch {
		case x.state == model.ActionFailed && result.Error == codeChanged:
			x.text += ", because something had changed since it was proposed; propose it anew if it is still wanted"
		case x.state == model.ActionFailed && result.Error != "":
			x.text += " (" + result.Error + ")"
		case x.state == model.ActionDone && len(result.Failed) > 0:
			x.text += ", but " + strconv.Itoa(len(result.Failed)) + " stayed as they were (" + result.Failed[0].Code + ")"
		}
		if x.state == model.ActionDone && len(result.Made) > 0 {
			x.text += ". New documents: " + joinIDs(result.Made)
		}
		return x, nil
	})
}

func joinIDs(ids []model.ID) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = string(id)
	}
	return strings.Join(out, ", ")
}

func actionPath(r *http.Request) (chat, action model.ID, err error) {
	if chat, err = httpx.PathID(r, "id"); err != nil {
		return "", "", err
	}
	action, err = httpx.PathID(r, "actionId")
	return chat, action, err
}

// answerAction returns the message at which the action stands.
func (s *service) answerAction(w http.ResponseWriter, r *http.Request, chat, action model.ID) error {
	var list []model.ChatMessage
	ctx := r.Context()
	if actor, ok := tenancy.For(ctx); ok { // it may have changed what the person can see
		if now, err := s.app.DB.Actor(ctx, actor.UserID); err == nil {
			ctx = tenancy.With(ctx, now)
		}
	}
	err := s.app.DB.Tx(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		list, err = showMessages(ctx, tx, chat, "")
		return err
	})
	if err != nil {
		return err
	}
	for _, m := range list {
		if slices.ContainsFunc(m.Actions, func(a model.ChatAction) bool { return a.ID == action }) {
			return httpx.JSON(w, http.StatusOK, m)
		}
	}
	return httpx.ErrNotFound
}

// loadScope says what the tools may see in a chat.
func loadScope(ctx context.Context, tx pgx.Tx, chat model.ID) (s tools.Scope, err error) {
	if err := tx.QueryRow(ctx, `select tenant_scope, document_id, about_document from chats where id = $1`, chat).Scan(&s.Tenant, &s.Document, &s.OneDocument); err != nil {
		return s, err
	}
	return s, tx.QueryRow(ctx, `select app_ai_closed_to_me()`).Scan(&s.Closed)
}
