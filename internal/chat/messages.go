package chat

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/chat/tools"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/httpx"
	"aktenfuchs/internal/model"
)

// message is a stored message with what the next turns need.
type message struct {
	id       model.ID
	question model.ID // that an answer belongs to
	role     string
	content  string
	trace    trace
	// sources are all documents that any request of the turn was derived from,
	// so also those of earlier answers that the model had before it.
	sources   []model.ID
	createdAt time.Time
}

// trace is how an answer came about, stored as JSON.
type trace struct {
	Steps []step       `json:"steps"`
	Names []tools.Name `json:"names"` // like sources, for names of tags and senders, and for mails
	Mails bool         `json:"mails"` // the outputs and Names say what comes from a mail
}

// step is a message of the model or the output of a tool.
type step struct {
	Content string           `json:"content,omitempty"`
	Calls   []model.ToolCall `json:"calls,omitempty"`
	CallID  string           `json:"callId,omitempty"` // of an output
	Output  *tools.Output    `json:"output,omitzero"`  // omitempty would also drop an output without content

	// What the model had read when it wrote this. Only needed while the turn
	// runs; afterwards message.sources counts for everything.
	docs  []model.ID
	names []tools.Name
}

// answer is what a turn leaves behind.
type answer struct {
	message
	citations []model.Citation
	calls     []model.ToolCallSummary
	excluded  int
	stopped   bool
	code      string // of an error
}

// inOrder puts every answer right behind its question.
const inOrder = `coalesce(q.created_at, m.created_at), coalesce(q.id, m.id), m.role = 'assistant', m.id`

// showMessages loads the messages of a chat for the user, or only one.
func showMessages(ctx context.Context, tx pgx.Tx, chat, only model.ID) ([]model.ChatMessage, error) {
	rows, err := tx.Query(ctx, `select m.id, m.role, m.content, m.citations, m.tool_calls, m.excluded_no_ai, m.stopped, coalesce(m.error, ''), m.created_at, m.question_id,
			exists (select 1 from chat_messages a where a.question_id = m.id)
		from chat_messages m left join chat_messages q on q.id = m.question_id
		where m.chat_id = $1 and ($2::uuid is null or m.id = $2::uuid) order by `+inOrder, chat, only)
	if err != nil {
		return nil, err
	}
	questions := map[model.ID]model.ID{} // by their answers
	answered := map[model.ID]bool{}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (m model.ChatMessage, err error) {
		var question model.ID
		var has bool
		err = r.Scan(&m.ID, &m.Role, &m.Content, &m.Citations, &m.ToolCalls, &m.ExcludedNoAI, &m.Stopped, &m.Error, &m.CreatedAt, &question, &has)
		questions[m.ID], answered[m.ID] = question, has
		return m, err
	})
	if err != nil {
		return nil, err
	}
	actions, err := loadActions(ctx, tx, chat)
	if err != nil {
		return nil, err
	}
	for i := range list {
		m := &list[i]
		m.Actions = actions[m.ID] // also those from before 0048, which stand at the answer
		if q := questions[m.ID]; q != "" {
			m.Actions = append(m.Actions, actions[q]...)
		} else if answered[m.ID] {
			m.Actions = nil
		}
	}
	var cited []model.ID
	for _, m := range list {
		for _, c := range m.Citations {
			cited = append(cited, c.DocumentID)
		}
	}
	titles, err := visible(ctx, tx, cited)
	if err != nil {
		return nil, err
	}
	for _, m := range list {
		for i := range m.Citations {
			c := &m.Citations[i]
			title, ok := titles[c.DocumentID]
			c.Available = ok
			c.Title = cmp.Or(title, c.Title)
		}
	}
	return list, nil
}

// visible returns the titles of those documents that a link can open.
func visible(ctx context.Context, tx pgx.Tx, ids []model.ID) (map[model.ID]string, error) {
	out := map[model.ID]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `select id, title from documents where id = any ($1::uuid[]) and status <> 'trashed'`, ids)
	if err != nil {
		return nil, err
	}
	var id model.ID
	var title string
	_, err = pgx.ForEachRow(rows, []any{&id, &title}, func() error { out[id] = title; return nil })
	return out, err
}

func loadMessages(ctx context.Context, tx pgx.Tx, chat model.ID) ([]message, error) {
	rows, err := tx.Query(ctx, `select m.id, m.question_id, m.role, m.content, m.trace, m.source_documents, m.created_at
		from chat_messages m left join chat_messages q on q.id = m.question_id where m.chat_id = $1 order by `+inOrder, chat)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (m message, err error) {
		var raw []byte
		if err := r.Scan(&m.id, &m.question, &m.role, &m.content, &raw, &m.sources, &m.createdAt); err != nil {
			return m, err
		}
		if len(raw) > 0 && raw[0] == '{' { // questions have an empty list
			err = json.Unmarshal(raw, &m.trace)
			for i := range m.trace.Steps {
				if s := &m.trace.Steps[i]; s.CallID != "" && s.Output == nil {
					s.Output = &tools.Output{}
				}
			}
		}
		return m, err
	})
}

// ask stores a question and gives a new chat its first title.
func ask(ctx context.Context, tx pgx.Tx, chat model.ID, content, title string) (m message, err error) {
	if _, err := tx.Exec(ctx, `update chats set updated_at = now(), title = case when title = '' then $2 else title end where id = $1`, chat, title); err != nil {
		return m, err
	}
	m.role, m.content = model.TurnUser, content
	err = tx.QueryRow(ctx, `insert into chat_messages (chat_id, role, content) values ($1, 'user', $2) returning id, created_at`, chat, content).Scan(&m.id, &m.createdAt)
	return m, err
}

// errSuperseded means that the turn has lost its place in the chat, that it has
// nothing better than the old answer, or that the chat is gone.
var errSuperseded = errors.New("chat: the answer is no longer needed")

// store saves the answer in place of the earlier one to the same question. The
// turn must still have its place: if this process was silent for so long that
// another one took over, that one may have used the same numbers for sources.
func store(ctx context.Context, tx pgx.Tx, chat, turn, question model.ID, a *answer) error {
	err := tx.QueryRow(ctx, `select id from chat_turns where id = $1 for update`, turn).Scan(new(model.ID))
	if errors.Is(err, pgx.ErrNoRows) {
		return errSuperseded
	}
	if err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from chat_messages where chat_id = $1 and question_id = $2`, chat, question); err != nil {
		return err
	}
	a.id = model.NewID()
	if _, err = tx.Exec(ctx, `insert into chat_messages (id, chat_id, question_id, role, content, citations, tool_calls, trace, source_documents, excluded_no_ai, stopped, error)
		values ($1, $2, $11, 'assistant', $3, $4::jsonb, $5::jsonb, $6::jsonb, $7::uuid[], $8, $9, nullif($10, ''))`,
		a.id, chat, a.content, db.JSON(a.citations), db.JSON(a.calls), db.JSON(a.trace), append([]model.ID{}, union(a.sources, a.trace.documents())...), a.excluded, a.stopped, a.code, question); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update chats set updated_at = now() where id = $1`, chat); err != nil {
		return err
	}
	return nil
}

func lastQuestion(messages []message) (int, error) {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].role == model.TurnUser {
			return i, nil
		}
	}
	return 0, httpx.ErrConflict.With("There is no question to answer.")
}
