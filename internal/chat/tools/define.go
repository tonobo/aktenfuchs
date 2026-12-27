// Package tools is what a language model may do with the documents of a
// person: search, read, add up, list names. Chat and MCP share it. It is a
// library, not a module.
//
// Everything runs with the rights of the actor in the context, and documents
// without AI do not exist here. Results say which documents they come from, so
// that the caller can take them back when one of them is no longer allowed.
package tools

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"aktenfuchs/internal/model"
)

// Names of the tools. The UI has a text for each of them.
const (
	Search         = "search_documents"
	Get            = "get_document"
	Facts          = "query_facts"
	Tags           = "list_tags"
	Correspondents = "list_correspondents"
	// List is only for programs that work through the whole archive.
	List = "list_documents"
)

type object = map[string]any

// Definitions describes the tools of a chat to a model. In mode read they only read.
// About one document there is nothing to list. A model follows what stands
// here, so no name that somebody has chosen may: others can name what they
// share. Such names are in the results only.
func (v *Vocabulary) Definitions(s Scope, mode model.ChatMode) []model.ToolDef {
	defs := v.definitions(s, false)
	if mode != model.ChatAsk && mode != model.ChatEdit && mode != model.ChatAuto {
		return defs
	}
	for i := range defs {
		if defs[i].Name == Get {
			defs[i].Description += " Also its open reminders, with whom it is shared, the documents and addresses it is linked to, and the tags that are only suggested. What is not there is left out."
		}
	}
	for _, t := range lookTools() {
		if d := t.about(v, s); d != nil {
			defs = append(defs, *d)
		}
	}
	for _, t := range changeTools() {
		if d := t.about(v, s); d != nil {
			defs = append(defs, *d)
		}
	}
	return defs
}

// Archive describes the tools for a program that works through everything a
// person can see, such as for a tax return: with a list in pages, and a filter
// for the owner.
func (v *Vocabulary) Archive() []model.ToolDef {
	return v.definitions(Scope{}, true)
}

func (v *Vocabulary) definitions(s Scope, archive bool) []model.ToolDef {
	text := func(about string) object { return object{"type": "string", "description": about} }
	oneOf := func(about string, values []string) object {
		return object{"type": "string", "description": about, "enum": values}
	}
	tool := func(name, about string, required []string, properties object) model.ToolDef {
		schema, _ := json.Marshal(object{"type": "object", "properties": properties, "required": required, "additionalProperties": false})
		return model.ToolDef{Name: name, Description: about, Parameters: schema}
	}
	document := text("id of the document, a UUID from an earlier result")
	filters := func(p object) object {
		if s.OneDocument {
			return p
		}
		p["category"] = text("only this category: one of " + strings.Join(v.categories(), ", ") + ", or a category from list_tags; leave it out if you are not sure")
		p["correspondent"] = text("only from this sender, by name or part of it")
		p["tag"] = text("only with this tag, by name")
		p["from"] = text("first day, YYYY-MM-DD, by the date of the document")
		p["to"] = text("last day, YYYY-MM-DD")
		p["status"] = oneOf("only what lies in the inbox, also what is still being processed, or only what is filed", statusValues)
		p["amount_min"] = text("lowest total amount, e.g. 50.00")
		p["amount_max"] = text("highest total amount")
		if archive {
			p["owner"] = text("only documents that belong to this person, family or business, by the owner of an earlier result")
		}
		return p
	}
	facts := filters(object{
		"key":       oneOf("which value; gross is the total amount to pay", slices.Sorted(maps.Keys(model.FactTypes))),
		"aggregate": oneOf("sum, avg, min and max calculate; count counts documents; list returns one row per document", []string{"sum", "count", "avg", "min", "max", "list"}),
		"group_by":  object{"type": "array", "items": object{"type": "string", "enum": []string{"month", "year", "category", "correspondent", "tenant", "tag"}}, "description": "one row per value, e.g. per month"},
	})
	facts["amount_kind"] = oneOf("for amounts: only this kind; without it a list gives all kinds, and everything else counts only cost", model.AmountKinds)
	if !s.OneDocument {
		facts["page"] = object{"type": "integer", "description": "for list with status and without key, which gives all such documents in pages, also those without an amount"}
	}
	defs := []model.ToolDef{
		tool(Search, "Finds passages in the documents by words and meaning. Use a few keywords, not a question.", []string{"query"},
			filters(object{"query": text("keywords, a number or a phrase in double quotes; may be empty if a filter is set")})),
		tool(Get, "Reads the text and the known values of one document.", []string{"document_id"}, object{
			"document_id": document,
			"page_from":   object{"type": "integer", "description": "first page to read, default 1"},
			"page_to":     object{"type": "integer", "description": "last page to read"},
		}),
		tool(Facts, "Calculates with amounts, dates and numbers from the documents. The only way to get sums, averages and counts.", []string{"aggregate"}, facts),
	}
	if !s.OneDocument {
		defs = append(defs,
			tool(Tags, "Lists the tags in use and the categories that people have added, with the number of documents.", []string{}, object{}),
			tool(Correspondents, "Lists senders and companies, with the number of documents.", []string{}, object{}))
	}
	if archive {
		defs = append(defs, tool(List, "Lists all documents that fit the filters, oldest first, in pages, with their known values and links. Also finds what lacks an amount or a date. A document without a date counts by the day it was added.", []string{},
			filters(object{
				"missing": oneOf("only documents without this value", missingValues),
				"page":    object{"type": "integer", "minimum": 1, "description": "page of the list, default 1"},
			})))
	}
	return defs
}
