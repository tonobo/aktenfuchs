package ai

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	defaultMaxTokens = 16384
	dimensions       = 1024
	batchTexts       = 64
	batchBytes       = 400_000
	maxTextRunes     = 16_000 // bge-m3 takes 8192 tokens, German has two or more letters per token
	maxLine          = 4 << 20
	maxText          = 1 << 20 // bytes of a chat answer, with the arguments of its tools
)

type (
	wireMessage struct {
		Role       string     `json:"role"`
		Content    string     `json:"content"`
		ToolCalls  []wireCall `json:"tool_calls,omitempty"`
		ToolCallID string     `json:"tool_call_id,omitempty"`
	}
	wireCall struct {
		ID       string       `json:"id"`
		Type     string       `json:"type"`
		Function wireFunction `json:"function"`
	}
	wireFunction struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}
	wireTool struct {
		Type     string `json:"type"`
		Function struct {
			Name        string          `json:"name"`
			Description string          `json:"description,omitempty"`
			Parameters  json.RawMessage `json:"parameters"`
		} `json:"function"`
	}
	wireFormat struct {
		Type       string     `json:"type"`
		JSONSchema wireSchema `json:"json_schema"`
	}
	wireSchema struct {
		Name   string          `json:"name"`
		Strict bool            `json:"strict"`
		Schema json.RawMessage `json:"schema"`
	}
	wireRequest struct {
		Model          string          `json:"model"`
		Messages       []wireMessage   `json:"messages"`
		Tools          []wireTool      `json:"tools,omitempty"`
		MaxTokens      int             `json:"max_tokens,omitempty"`
		MaxCompletion  int             `json:"max_completion_tokens,omitempty"` // instead, for some
		Effort         string          `json:"reasoning_effort,omitempty"`
		Temperature    *float64        `json:"temperature,omitempty"`
		ResponseFormat *wireFormat     `json:"response_format,omitempty"`
		Stream         bool            `json:"stream,omitempty"`
		StreamOptions  map[string]bool `json:"stream_options,omitempty"`
	}
	wireUsage struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
		Details    struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	}
	wireChunk struct {
		Choices []struct {
			Delta struct {
				Content   string `json:"content"`
				ToolCalls []struct {
					Index    int          `json:"index"`
					ID       string       `json:"id"`
					Function wireFunction `json:"function"`
				} `json:"tool_calls"`
			} `json:"delta"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage *wireUsage      `json:"usage"`
		Error json.RawMessage `json:"error"`
	}
)

func (u *wireUsage) tokens() tokens {
	return tokens{in: u.Prompt, cached: min(u.Details.Cached, u.Prompt), out: u.Completion}
}

// receiverError is an error of the caller's onText. It ends the request.
type receiverError struct{ error }

func (e receiverError) Unwrap() error { return e.error }

func (s *service) Chat(ctx context.Context, r model.ChatRequest, onText func(string) error) (model.ChatResult, error) {
	to, err := s.routeTo(ctx, r.Scope, "chat")
	if err != nil {
		return model.ChatResult{}, err
	}
	use := cmp.Or(r.Use, model.UseChat)
	limit := to.room(use, cmp.Or(r.MaxTokens, defaultMaxTokens))
	req := wireRequest{
		Model: to.name(use), MaxTokens: limit, Effort: to.efforts[use],
		Stream: true, StreamOptions: map[string]bool{"include_usage": true},
	}
	for _, m := range r.Messages {
		w := wireMessage{Role: m.Role, Content: m.Content, ToolCallID: m.ToolCallID}
		for _, t := range m.ToolCalls {
			w.ToolCalls = append(w.ToolCalls, wireCall{t.ID, "function", wireFunction{t.Name, argumentText(t.Arguments)}})
		}
		req.Messages = append(req.Messages, w)
	}
	for _, t := range r.Tools {
		w := wireTool{Type: "function"}
		w.Function.Name, w.Function.Description, w.Function.Parameters = t.Name, t.Description, t.Parameters
		if len(t.Parameters) == 0 {
			w.Function.Parameters = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		req.Tools = append(req.Tools, w)
	}

	to.fit(&req)
	var st *stream
	usage, err := s.send(ctx, call{
		to: to, provider: to.provider, path: "/chat/completions", model: req.Model, operation: "chat", scope: r.Scope, body: req, idle: true,
		maxOut: limit, answer: r.Answer,
		read: func(body io.Reader, sent time.Time) (tokens, error) {
			first := s.metrics.AIFirstToken.WithLabelValues(call{to: to, provider: to.provider, model: req.Model}.labels())
			st = &stream{onText: onText, onFirst: func() { metrics.Since(first, sent) }}
			err := st.read(body)
			used := st.used
			if used == (tokens{}) && (st.text.Len() > 0 || len(st.calls) > 0) {
				// The totals come last; without them, count about four letters each.
				for _, m := range req.Messages {
					used.in += int64(len(m.Content)/4 + 4)
				}
				used.out = int64(st.text.Len()/4 + 1)
			}
			return used, err
		},
	})
	var receiver receiverError
	if errors.As(err, &receiver) {
		err = receiver.error
	}
	if err != nil {
		return model.ChatResult{Usage: usage}, err
	}
	return model.ChatResult{Message: st.message(), FinishReason: st.finish, Usage: usage}, nil
}

// stream collects a streamed answer.
type stream struct {
	onText  func(string) error
	onFirst func() // with the first piece of an answer
	text    strings.Builder
	calls   map[int]*wireCall
	finish  string
	size    int
	used    tokens
}

func (st *stream) read(r io.Reader) error {
	// Text that is already on the screen cannot be taken back, so there is no
	// second try then.
	broken := func(reason string) error {
		return &failure{reason: reason, why: whyAnswer, kind: errProvider, again: st.text.Len() == 0, outage: true}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, maxLine)
	done := false
	for !done && sc.Scan() {
		data, ok := bytes.CutPrefix(sc.Bytes(), []byte("data:"))
		if !ok {
			continue // empty lines, comments, event names
		}
		if data = bytes.TrimSpace(data); string(data) == "[DONE]" {
			done = true
			continue
		}
		var c wireChunk
		if json.Unmarshal(data, &c) != nil {
			return broken("a piece of the answer is not JSON")
		}
		if len(c.Error) > 0 && string(c.Error) != "null" {
			return broken("the provider reported an error in the answer")
		}
		if c.Usage != nil {
			st.used = c.Usage.tokens()
		}
		for _, choice := range c.Choices {
			if st.onFirst != nil && (choice.Delta.Content != "" || len(choice.Delta.ToolCalls) > 0) {
				st.onFirst()
				st.onFirst = nil
			}
			if choice.FinishReason != "" {
				st.finish = choice.FinishReason
			}
			for _, t := range choice.Delta.ToolCalls {
				if st.calls == nil {
					st.calls = map[int]*wireCall{}
				}
				w := st.calls[t.Index]
				if w == nil {
					w = &wireCall{}
					st.calls[t.Index] = w
				}
				w.ID = cmp.Or(w.ID, t.ID)
				w.Function.Name = cmp.Or(w.Function.Name, t.Function.Name)
				w.Function.Arguments += t.Function.Arguments
				st.size += len(t.Function.Name) + len(t.Function.Arguments) + 1
			}
			if st.size += len(choice.Delta.Content); st.size > maxText {
				return tooLong()
			}
			if text := choice.Delta.Content; text != "" {
				st.text.WriteString(text)
				if st.onText != nil {
					if err := st.onText(text); err != nil {
						return receiverError{err}
					}
				}
			}
		}
	}
	switch {
	case errors.Is(sc.Err(), errTooLong), errors.Is(sc.Err(), bufio.ErrTooLong):
		return tooLong()
	case st.finish == "":
		return broken("the answer broke off")
	case st.text.Len() == 0 && len(st.calls) == 0:
		// Thinking has used up all tokens; the same would happen again.
		return &failure{reason: "the answer is empty (" + known(st.finish) + ")", why: whyAnswer, kind: errProvider}
	}
	return nil
}

func (st *stream) message() model.ChatTurn {
	m := model.ChatTurn{Role: model.TurnAssistant, Content: st.text.String()}
	for _, i := range slices.Sorted(maps.Keys(st.calls)) {
		c := st.calls[i]
		if c.Function.Name == "" {
			continue
		}
		m.ToolCalls = append(m.ToolCalls, model.ToolCall{ID: cmp.Or(c.ID, string(model.NewID())), Name: c.Function.Name, Arguments: argumentJSON(c.Function.Arguments)})
	}
	return m
}

// known keeps words that come from outside out of errors.
func known(finish string) string {
	if slices.Contains([]string{"stop", "length", "tool_calls", "content_filter"}, finish) {
		return finish
	}
	return "other"
}

// argumentJSON makes sure that the arguments can be stored as JSON. What the
// model got wrong becomes a JSON string, which no tool accepts as arguments.
func argumentJSON(s string) json.RawMessage {
	if strings.TrimSpace(s) == "" {
		return json.RawMessage("{}")
	}
	if json.Valid([]byte(s)) {
		return json.RawMessage(s)
	}
	b, _ := json.Marshal(s) // a string cannot fail
	return b
}

// argumentText undoes argumentJSON.
func argumentText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil && s != "" {
		return s
	}
	return cmp.Or(string(raw), "{}")
}

func (s *service) Embed(ctx context.Context, r model.EmbedRequest) (model.EmbedResult, error) {
	to, err := s.routeTo(ctx, r.Scope, "embed")
	if err == nil && to.embed == "" {
		err = app.ErrAINoMeaning
	}
	if err != nil {
		return model.EmbedResult{}, err
	}
	// The vectors are kept under the name of our own model: another one has none.
	name := s.cfg.ModelEmbed
	out := model.EmbedResult{Model: name, Vectors: make([][]float32, 0, len(r.Texts)),
		Usage: model.AIUsage{Provider: to.provider, Model: name, Cost: "0", Currency: currencyOf(to.provider)}}
	texts := make([]string, len(r.Texts))
	for i, t := range r.Texts {
		texts[i] = cmp.Or(clip(t, maxTextRunes), " ")
	}
	for len(texts) > 0 {
		n, size := 0, 0
		for n < len(texts) && n < batchTexts && (n == 0 || size+len(texts[n]) <= batchBytes) {
			size += len(texts[n])
			n++
		}
		var vectors [][]float32
		usage, err := s.send(ctx, call{
			to: to, provider: to.provider, path: "/embeddings", model: to.embed, operation: "embed", scope: r.Scope,
			body: map[string]any{"model": to.embed, "input": texts[:n]},
			read: func(body io.Reader, _ time.Time) (used tokens, err error) {
				vectors, used, err = readVectors(body, n)
				return used, err
			},
		})
		out.Usage = sum(out.Usage, usage)
		if err != nil {
			out.Vectors = nil
			return out, err
		}
		out.Vectors = append(out.Vectors, vectors...)
		texts = texts[n:]
	}
	return out, nil
}

func readVectors(body io.Reader, n int) ([][]float32, tokens, error) {
	var a struct {
		Data []struct {
			Index     int       `json:"index"`
			Embedding []float32 `json:"embedding"`
		} `json:"data"`
		Usage wireUsage `json:"usage"`
	}
	if err := decode(body, &a); err != nil {
		return nil, tokens{}, err
	}
	used := a.Usage.tokens()
	vectors := make([][]float32, n)
	for _, d := range a.Data {
		if d.Index < 0 || d.Index >= n || vectors[d.Index] != nil {
			return nil, used, badAnswer("the vectors do not fit the texts")
		}
		if len(d.Embedding) != dimensions {
			f := badAnswer(fmt.Sprintf("the model gives %d dimensions instead of %d", len(d.Embedding), dimensions))
			f.again = false
			return nil, used, f
		}
		if slices.ContainsFunc(d.Embedding, func(x float32) bool { return math.IsNaN(float64(x)) || math.IsInf(float64(x), 0) }) {
			return nil, used, badAnswer("a vector is not valid")
		}
		vectors[d.Index] = d.Embedding
	}
	if len(a.Data) != n {
		return nil, used, badAnswer("vectors are missing")
	}
	return vectors, used, nil
}

func clip(s string, runes int) string {
	if len(s) <= runes {
		return s
	}
	n := 0
	for i := range s {
		if n == runes {
			return s[:i]
		}
		n++
	}
	return s
}

func sum(a, b model.AIUsage) model.AIUsage {
	a.TokensIn += b.TokensIn
	a.TokensOut += b.TokensOut
	a.Pages += b.Pages
	a.Cost = decimal(nano(a.Cost) + nano(b.Cost))
	return a
}
