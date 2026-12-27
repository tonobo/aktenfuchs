// Package text cleans and checks what people type into short fields.
package text

import (
	"regexp"
	"strings"
	"unicode"
)

// Limits in bytes. Beyond some size the text search and the indexes of Postgres
// fail with an error; people never get there.
const (
	MaxTitle = 1000
	MaxName  = 200
	MaxURL   = 4000
)

var color = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Line makes a single line without control characters, some of which Postgres
// refuses, and without space around it.
func Line(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s))
}

// Color reports whether s is a colour such as #d97706.
func Color(s string) bool { return color.MatchString(s) }
