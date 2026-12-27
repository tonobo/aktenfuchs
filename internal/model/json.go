package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
)

// MarshalJSON encodes v for the API and for the database. Unlike encoding/json
// it writes nil slices as [] and nil maps as {}, as docs/api.md promises. Use a
// nil pointer for null. Note that omitempty leaves out empty strings, slices
// and nil pointers, but not 0 and false.
func MarshalJSON(v any) ([]byte, error) {
	return json.Marshal(v, json.Deterministic(true), jsontext.AllowInvalidUTF8(true))
}
