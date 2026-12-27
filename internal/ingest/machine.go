package ingest

import "aktenfuchs/internal/model"

// Fields of a document that the pipeline fills in.
const (
	fieldTitle         = "title"
	fieldDate          = "date"
	fieldLang          = "lang"
	fieldCorrespondent = "correspondent"
	fieldCategory      = "category"
)

// Who found a value. A better one replaces it, not the other way round.
const (
	fromMail     = 0 // the day of the mail it came with, no more than a hint
	fromLocal    = 1 // rules on this machine
	fromAI       = 2
	fromKnown    = 3 // the IBAN or mail domain of a correspondent
	fromEInvoice = 4
)

// machine remembers what the pipeline wrote, so that it never replaces what a
// person has entered, changed or removed. It is stored in document_ingest.auto.
type machine struct {
	Fields map[string]written `json:"fields"`
	Facts  []string           `json:"facts"` // keys
	Tags   []model.ID         `json:"tags"`  // suggested once
}

type written struct {
	Value string `json:"value"`
	By    int    `json:"by"`
}

// may reports whether a field that has the value current now can be filled by
// the given source.
func (m *machine) may(field, current string, by int) bool {
	w, ok := m.Fields[field]
	if !ok {
		return current == ""
	}
	return current == w.Value && by >= w.By
}

// hint reports whether a field has nothing better than the day of the mail.
func (m *machine) hint(field, current string) bool {
	w, ok := m.Fields[field]
	return ok && w.By == fromMail && w.Value == current
}

func (m *machine) note(field, value string, by int) {
	if m.Fields == nil {
		m.Fields = map[string]written{}
	}
	m.Fields[field] = written{value, by}
}
