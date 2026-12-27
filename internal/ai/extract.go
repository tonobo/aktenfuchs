package ai

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/jobs"
	"aktenfuchs/internal/model"
)

const (
	extractMaxTokens = 8192
	retryHeat        = 0.5 // temperature after an answer of no use
	effortNone       = "none"
	effortLow        = "low"
)

// Extract asks for an answer that follows a schema and checks it. A wrong
// answer goes back to the model once, together with what is wrong.
func (s *service) Extract(ctx context.Context, r model.ExtractRequest, out any) (model.AIUsage, error) {
	to, err := s.routeTo(ctx, r.Scope, "extract")
	if err != nil {
		return model.AIUsage{Cost: "0", Currency: "EUR"}, err
	}
	use := cmp.Or(r.Use, model.UseExtract)
	name := to.name(use)
	total := model.AIUsage{Provider: to.provider, Model: name, Cost: "0", Currency: currencyOf(to.provider)}
	var schema node
	if json.Unmarshal(r.Schema, &schema) != nil {
		return total, jobs.Permanent(errors.New("ai: the schema is not valid"))
	}
	target := reflect.ValueOf(out)
	if target.Kind() != reflect.Pointer || target.IsNil() {
		return total, jobs.Permanent(errors.New("ai: out must be a pointer"))
	}
	req := wireRequest{
		Model: name, Effort: to.efforts[use],
		Messages:       []wireMessage{{Role: model.TurnSystem, Content: r.System}, {Role: model.TurnUser, Content: r.Prompt}},
		ResponseFormat: &wireFormat{"json_schema", wireSchema{cmp.Or(r.SchemaName, "answer"), true, r.Schema}},
		Temperature:    new(float64), // the same question gets the same answer
	}
	if r.System == "" {
		req.Messages = req.Messages[1:]
	}
	to.explain(&req, r.Schema)
	limit := to.room(use, extractMaxTokens)
	problem := ""
	for range 2 {
		req.MaxTokens, req.MaxCompletion = limit, 0
		to.fit(&req)
		var text, finish string
		usage, err := s.send(ctx, call{
			to: to, provider: to.provider, path: "/chat/completions", model: name, operation: "extract", scope: r.Scope, body: req, maxOut: limit,
			read: func(body io.Reader, _ time.Time) (used tokens, err error) {
				text, finish, used, err = readCompletion(body)
				return used, err
			},
		})
		total = sum(total, usage)
		if err != nil {
			return total, err
		}
		problem = parse(text, &schema, target)
		if problem == "" {
			return total, nil
		}
		if req.Temperature != nil {
			req.Temperature = new(retryHeat) // or it goes wrong in the same way
		}
		if finish == "length" {
			problem = "the answer is too long"
			limit *= 2
			if req.Effort == effortNone { // it has lost itself in a loop, and a thought or two gets it out
				req.Effort = effortLow
			}
			continue
		}
		req.Messages = append(req.Messages,
			wireMessage{Role: model.TurnAssistant, Content: text},
			wireMessage{Role: model.TurnUser, Content: "This answer does not follow the schema: " + problem + ". Answer again with only the complete, corrected JSON."})
	}
	return total, jobs.Permanent(fmt.Errorf("%s: %w: %w", to.provider, app.ErrAIUseless, badAnswer(problem)))
}

func readCompletion(body io.Reader) (text, finish string, used tokens, err error) {
	var a struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Usage wireUsage `json:"usage"`
	}
	if err := decode(body, &a); err != nil {
		return "", "", used, err
	}
	used = a.Usage.tokens()
	if len(a.Choices) == 0 {
		return "", "", used, badAnswer("the answer is empty")
	}
	return a.Choices[0].Message.Content, a.Choices[0].FinishReason, used, nil
}

// parse checks an answer and stores it in target, which stays as it is if
// something is wrong. The problem is described without quoting the answer.
func parse(text string, schema *node, target reflect.Value) (problem string) {
	if _, rest, ok := strings.Cut(text, "</think>"); ok { // thoughts of a model that does not keep them apart
		text = rest
	}
	text = strings.TrimSpace(text)
	if rest, ok := strings.CutPrefix(text, "```"); ok { // some models cannot leave it
		rest = strings.TrimPrefix(rest, "json")
		text = strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "```"))
	}
	var v any
	d := json.NewDecoder(strings.NewReader(text))
	d.UseNumber()
	if d.Decode(&v) != nil {
		return "it is not valid JSON"
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return "there is text after the JSON"
	}
	if p := schema.check(v, "the answer"); p != "" {
		return p
	}
	fresh := reflect.New(target.Type().Elem())
	if err := json.Unmarshal([]byte(text), fresh.Interface()); err != nil {
		var wrong *json.UnmarshalTypeError
		if errors.As(err, &wrong) {
			return "the type of " + wrong.Field + " is wrong"
		}
		return "a value has the wrong format"
	}
	target.Elem().Set(fresh.Elem())
	return ""
}

// node is the part of JSON schema that is checked: types, enumerations,
// properties and items. Other keywords are left to the provider.
type node struct {
	Type       any              `json:"type"`
	Enum       []any            `json:"enum"`
	Properties map[string]*node `json:"properties"`
	Required   []string         `json:"required"`
	Additional any              `json:"additionalProperties"`
	Items      *node            `json:"items"`
	AnyOf      []*node          `json:"anyOf"`
}

// check describes the first problem, naming fields but no values.
func (n *node) check(v any, path string) string {
	if n == nil {
		return ""
	}
	if len(n.AnyOf) > 0 && !slices.ContainsFunc(n.AnyOf, func(o *node) bool { return o.check(v, path) == "" }) {
		return path + " fits none of the alternatives"
	}
	if !n.hasType(v) {
		return path + " has the wrong type"
	}
	if n.Enum != nil && !slices.ContainsFunc(n.Enum, func(e any) bool { return fmt.Sprintf("%T%v", plain(e), e) == fmt.Sprintf("%T%v", plain(v), v) }) {
		return path + " is not one of the allowed values"
	}
	switch v := v.(type) {
	case map[string]any:
		for _, key := range n.Required {
			if _, ok := v[key]; !ok {
				return path + " lacks " + key
			}
		}
		for key, value := range v {
			p, ok := n.Properties[key]
			if !ok && n.Additional == false {
				return path + " has a field that is not in the schema"
			}
			if problem := p.check(value, key); problem != "" {
				return problem
			}
		}
	case []any:
		for _, e := range v {
			if problem := n.Items.check(e, "an item of "+path); problem != "" {
				return problem
			}
		}
	}
	return ""
}

// plain makes numbers from the schema and from the answer comparable.
func plain(v any) any {
	switch v.(type) {
	case json.Number, float64:
		return 0
	}
	return v
}

func (n *node) hasType(v any) bool {
	var allowed []any
	switch t := n.Type.(type) {
	case nil:
		return true
	case string:
		allowed = []any{t}
	case []any:
		allowed = t
	}
	var is []any
	switch v := v.(type) {
	case nil:
		is = []any{"null"}
	case bool:
		is = []any{"boolean"}
	case string:
		is = []any{"string"}
	case json.Number:
		is = []any{"number"}
		if !strings.ContainsAny(v.String(), ".eE") || strings.HasSuffix(v.String(), ".0") {
			is = append(is, "integer")
		}
	case map[string]any:
		is = []any{"object"}
	case []any:
		is = []any{"array"}
	}
	return slices.ContainsFunc(is, func(t any) bool { return slices.Contains(allowed, t) })
}
