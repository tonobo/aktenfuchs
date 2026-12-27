package tools

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// documentNames are what models call the documents of a change, whatever its
// definition says. One stands for the other.
var documentNames = []string{"document_ids", "document_id", "documents"}

// loosen brings the arguments of a model into the form that the tool reads.
// Open models write one text instead of a list, a list or an object as a text,
// numbers and booleans as texts and the other way round, and null for nothing.
// What still does not fit stays as it is, and fails when it is read.
func loosen(arguments json.RawMessage, args any) json.RawMessage {
	if out := fit(arguments, reflect.TypeOf(args)); out != nil {
		return out
	}
	return json.RawMessage(`{}`)
}

// fit returns nil for what is not there.
func fit(raw json.RawMessage, t reflect.Type) json.RawMessage {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	text, quoted := unquote(raw)
	switch t.Kind() {
	case reflect.Pointer:
		return fit(raw, t.Elem())
	case reflect.Struct:
		if quoted {
			raw = json.RawMessage(text)
		}
		return fitFields(raw, t)
	case reflect.Slice:
		if quoted && text == "" {
			return nil
		}
		if quoted && isList(text) {
			raw = json.RawMessage(text)
		}
		var list, out []json.RawMessage
		if json.Unmarshal(raw, &list) != nil {
			list = []json.RawMessage{raw}
		}
		for _, item := range list {
			if item = fit(item, t.Elem()); item != nil {
				out = append(out, item)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return encoded(out)
	case reflect.String:
		var one []json.RawMessage
		switch {
		case quoted || raw[0] == '{':
		case json.Unmarshal(raw, &one) == nil:
			if len(one) == 1 {
				return fit(one[0], t)
			}
		default:
			return encoded(string(raw))
		}
	case reflect.Int:
		if quoted && text == "" {
			return nil
		}
		if n, err := strconv.Atoi(text); quoted && err == nil {
			return encoded(n)
		}
	case reflect.Bool:
		if quoted && text == "" {
			return nil
		}
		if yes, err := strconv.ParseBool(strings.ToLower(text)); quoted && err == nil {
			return encoded(yes)
		}
	}
	return raw
}

func fitFields(raw json.RawMessage, t reflect.Type) json.RawMessage {
	var there map[string]json.RawMessage
	if json.Unmarshal(raw, &there) != nil {
		return raw
	}
	out := map[string]json.RawMessage{}
	for i := range t.NumField() {
		f := t.Field(i)
		name := f.Tag.Get("json")
		names := []string{name}
		documents := slices.Contains(documentNames, name)
		if documents {
			names = append(names, documentNames...)
		}
		for _, n := range names {
			v := there[n]
			if text, _ := unquote(v); documents && isList(text) {
				v = json.RawMessage(text)
			}
			if v = fit(v, f.Type); v != nil {
				out[name] = v
				break
			}
		}
	}
	return encoded(out)
}

func unquote(raw json.RawMessage) (text string, ok bool) {
	ok = len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, &text) == nil
	return strings.TrimSpace(text), ok
}

func isList(text string) bool {
	return strings.HasPrefix(text, "[") && json.Valid([]byte(text))
}

func encoded(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// noteAction tells the model what an action can be.
func noteAction(allowed ...string) string {
	return "action must be one of: " + strings.Join(allowed, ", ") + "."
}
