package fakeai

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
)

type message struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []toolCall      `json:"tool_calls"`
	ToolCallID string          `json:"tool_call_id"`
	text       string
}

type toolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

type tool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string  `json:"name"`
		Description string  `json:"description"`
		Parameters  *schema `json:"parameters"`
	} `json:"function"`
}

type responseFormat struct {
	Type       string      `json:"type"`
	JSONSchema *jsonSchema `json:"json_schema"`
}

type jsonSchema struct {
	Name   string  `json:"name"`
	Schema *schema `json:"schema"`
}

type completion struct {
	Model          string          `json:"model"`
	Messages       []message       `json:"messages"`
	Tools          []tool          `json:"tools"`
	Stream         bool            `json:"stream"`
	MaxTokens      int             `json:"max_tokens"`
	Effort         string          `json:"reasoning_effort"`
	ResponseFormat *responseFormat `json:"response_format"`
	StreamOptions  *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options"`
}

// check refuses what the real service refuses.
func (c *completion) check() (status int, reason string) {
	bad := func(reason string) (int, string) {
		return http.StatusBadRequest, "inference error: BadRequest - " + reason
	}
	switch {
	case slices.Contains(embedModels, c.Model):
		return http.StatusNotFound, "route not found"
	case !slices.Contains(chatModels, c.Model):
		return http.StatusUnauthorized, "inference error: Unauthorized - unauthorized"
	case len(c.Messages) == 0:
		return bad("must have valid messages field")
	case c.Effort != "" && !slices.Contains([]string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}, c.Effort):
		return bad("unknown variant '" + c.Effort + "'")
	}
	asked := false
	open := map[string]bool{} // tool calls without a result
	for i := range c.Messages {
		m := &c.Messages[i]
		if string(m.Content) != "null" && len(m.Content) > 0 {
			var parts []struct{ Type, Text string }
			if json.Unmarshal(m.Content, &m.text) != nil {
				if json.Unmarshal(m.Content, &parts) != nil {
					return bad("content is neither text nor a list")
				}
				for _, p := range parts {
					if p.Type != "text" {
						return bad("the fake reads only text")
					}
					m.text += p.Text
				}
			}
		}
		if m.Role != "tool" && len(open) > 0 {
			return bad("a tool call has no result")
		}
		switch m.Role {
		case "system":
		case "user":
			asked = true
		case "assistant":
			for _, t := range m.ToolCalls {
				if t.ID == "" || t.Function.Name == "" || t.Type != "function" {
					return bad("invalid tool call")
				}
				open[t.ID] = true
			}
		case "tool":
			if !open[m.ToolCallID] {
				return bad("a tool result belongs to no call")
			}
			delete(open, m.ToolCallID)
		default:
			return bad("unknown role")
		}
	}
	if len(open) > 0 {
		return bad("a tool call has no result")
	}
	if !asked {
		return bad("No user query found in messages.")
	}
	for _, t := range c.Tools {
		if t.Type != "function" || t.Function.Name == "" || t.Function.Parameters == nil {
			return bad("invalid tool")
		}
	}
	return 0, ""
}

func (s *Server) chat(w http.ResponseWriter, r *http.Request, body []byte, f Failure) {
	var c completion
	if err := json.Unmarshal(body, &c); err != nil {
		fail(w, http.StatusBadRequest, "inference error: BadRequest - failed to parse request body")
		return
	}
	if status, reason := c.check(); status != 0 {
		fail(w, status, reason)
		return
	}

	if s.opts.Strict && (c.MaxTokens > 0 || c.Effort != "" || c.ResponseFormat != nil) {
		fail(w, http.StatusBadRequest, "unsupported parameter")
		return
	}

	var answer string
	var calls []toolCall
	structured := c.ResponseFormat != nil && c.ResponseFormat.JSONSchema != nil
	last := c.Messages[len(c.Messages)-1].text
	if _, text, ok := strings.Cut(last, "that follows this JSON schema:\n"); ok { // asked for in words
		c.ResponseFormat = &responseFormat{JSONSchema: &jsonSchema{Schema: new(schema)}}
		structured = json.Unmarshal([]byte(text), c.ResponseFormat.JSONSchema.Schema) == nil
	}
	switch {
	case strings.Contains(last, "Sample Town, 3 May 2021"): // the test of an own account
		answer = `{"city":"Sample Town","year":2021}`
	case strings.Contains(last, "Use the tool find_letters"):
		calls = []toolCall{{ID: "call-1", Type: "function"}}
		calls[0].Function.Name, calls[0].Function.Arguments = "find_letters", `{"word":"garden"}`
	case structured:
		var system, prompt string
		for _, m := range c.Messages {
			switch m.Role {
			case "system":
				system += m.text + "\n"
			case "user":
				if prompt == "" { // later ones ask for a repair
					prompt = m.text
				}
			}
		}
		answer = extract(system, prompt, c.ResponseFormat.JSONSchema.Schema)
	default:
		answer, calls = s.converse(&c)
	}
	if f.Silent {
		answer, calls = "", nil
	}
	if f.Garbage {
		answer, calls = "Hier ist das Ergebnis: {\"title\": ", nil
	}

	in := 0
	for _, m := range c.Messages {
		in += tokens(m.text)
	}
	out := tokens(answer)
	finish := "stop"
	if len(calls) > 0 {
		finish = "tool_calls"
		for _, t := range calls {
			out += tokens(t.Function.Arguments)
		}
	}
	if c.MaxTokens > 0 && out > c.MaxTokens {
		answer, calls, finish, out = string([]rune(answer)[:min(len([]rune(answer)), c.MaxTokens*4)]), nil, "length", c.MaxTokens
	}
	if f.Endless {
		answer, calls, finish, out = "{\"title\": \""+strings.Repeat("1 ", 100), nil, "length", c.MaxTokens
	}
	usage := map[string]any{"prompt_tokens": in, "completion_tokens": out, "total_tokens": in + out,
		"prompt_tokens_details": map[string]int{"cached_tokens": 0}}
	envelope := func(object string, choice map[string]any) map[string]any {
		choice["index"] = 0
		return map[string]any{"id": "chatcmpl-fake", "object": object, "created": time.Now().Unix(), "model": c.Model, "choices": []any{choice}}
	}
	if !c.Stream {
		m := map[string]any{"role": "assistant", "content": answer, "reasoning": nil}
		if len(calls) > 0 {
			m["tool_calls"] = calls
		}
		e := envelope("chat.completion", map[string]any{"message": m, "finish_reason": finish})
		e["usage"] = usage
		if f.Cut {
			b, _ := json.Marshal(e)
			breakOff(w, b[:len(b)/2])
		}
		writeJSON(w, e)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	flush := http.NewResponseController(w)
	send := func(v any) bool {
		b, _ := json.Marshal(v)
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		_ = flush.Flush()
		return r.Context().Err() == nil
	}
	delta := func(d map[string]any) bool {
		return send(envelope("chat.completion.chunk", map[string]any{"delta": d, "finish_reason": nil}))
	}
	delta(map[string]any{"role": "assistant", "content": ""})
	delta(map[string]any{"reasoning": "Mal sehen …"}) // must not reach anybody
	pieces := strings.SplitAfter(answer, " ")
	if answer == "" {
		pieces = nil
	}
	for i, p := range pieces {
		if f.Cut && i >= len(pieces)/2 {
			return
		}
		if !delta(map[string]any{"content": p}) {
			return
		}
		if s.opts.Pause > 0 {
			time.Sleep(s.opts.Pause)
		}
	}
	for i, t := range calls {
		type function map[string]string
		half := len(t.Function.Arguments) / 2
		delta(map[string]any{"tool_calls": []any{map[string]any{"index": i, "id": t.ID, "type": "function",
			"function": function{"name": t.Function.Name, "arguments": t.Function.Arguments[:half]}}}})
		if f.Cut {
			return
		}
		delta(map[string]any{"tool_calls": []any{map[string]any{"index": i, "function": function{"arguments": t.Function.Arguments[half:]}}}})
	}
	send(envelope("chat.completion.chunk", map[string]any{"delta": map[string]any{}, "finish_reason": finish}))
	if c.StreamOptions != nil && c.StreamOptions.IncludeUsage {
		send(map[string]any{"id": "chatcmpl-fake", "object": "chat.completion.chunk", "model": c.Model, "choices": []any{}, "usage": usage})
	}
	_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
}
