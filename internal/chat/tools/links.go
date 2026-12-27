package tools

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A document can talk the model into writing a link that carries data to a
// stranger as soon as somebody clicks it. So answers have no links except to
// documents of the archive.
var (
	internalLink = regexp.MustCompile(`^/documents/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(?:\?page=\d{1,4})?$`)
	htmlTag      = regexp.MustCompile(`(?s)</?[a-zA-Z][a-zA-Z0-9-]*(?:[\s/][^<>]*)?>|<!--.*?-->`)
	// Without a word boundary: the web app also links what follows a "_" or digit.
	address    = regexp.MustCompile("(?i)<?[a-z][a-z0-9+.-]*:[/\\\\]{2,}([^\\s<>\"'`)\\]]*)>?")
	mail       = regexp.MustCompile("(?i)<?(?:mailto|tel|javascript|data|vbscript|sms):([^\\s<>\"'`)\\]]+)>?")
	definition = regexp.MustCompile(`(?m)^([ \t>]{0,8}\[[^\]\n]+\]):`)
)

// StripLinks removes links and images and keeps the text one can see. base is
// the address of the application.
func StripLinks(s, base string) string {
	// Taking one away can make another one of what is around it.
	for range 5 {
		before := s
		s = stripOnce(s, base)
		if s == before {
			break
		}
	}
	return s
}

// Unlink does the same for text from documents, which can be long and hostile:
// it takes links apart without looking for their ends.
func Unlink(s string) string {
	for range 5 {
		before := s
		s = strings.ReplaceAll(plain(htmlTag.ReplaceAllString(s, "")), "](", "] (")
		if s == before {
			break
		}
	}
	return s
}

func stripOnce(s, base string) string {
	s = strings.ReplaceAll(htmlTag.ReplaceAllString(s, ""), mark, "")
	var kept []string // links to documents, each stands as a mark in s
	for {
		i := strings.Index(s, "](")
		if i < 0 {
			break
		}
		open := opening(s[:i])
		target, end := destination(s[i+2:])
		if open < 0 || end < 0 { // no link, and it must not become one
			s = s[:i+1] + " " + s[i+1:]
			continue
		}
		end += i + 2
		text := s[open+1 : i]
		image := open > 0 && s[open-1] == '!'
		if image {
			open--
		}
		if local := strings.TrimPrefix(target, base); !image && !strings.Contains(text, mark) && internalLink.MatchString(local) {
			kept = append(kept, "["+plain(text)+"]("+local+")")
			text = mark
		}
		s = s[:open] + text + s[end:]
	}
	parts := strings.Split(plain(s), mark)
	for i, link := range kept {
		if i+1 < len(parts) {
			parts[i] += link
		}
	}
	return strings.Join(parts, "")
}

// opening finds the bracket that belongs to one at the end of s.
func opening(s string) int {
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case ']':
			depth++
		case '[':
			if depth == 0 {
				return i
			}
			depth--
		}
	}
	return -1
}

// destination reads the part of a link behind "](". end is behind the closing
// bracket, or -1 if there is none.
func destination(s string) (target string, end int) {
	depth := 0
	for i, r := range s {
		switch r {
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
				continue
			}
			inner := strings.TrimSpace(s[:i])
			target, _, _ = strings.Cut(inner, " ")
			return strings.Trim(target, "<>"), i + 1
		case '\n':
			if strings.HasPrefix(s[i:], "\n\n") {
				return "", -1
			}
		}
	}
	return "", -1
}

// plain takes bare addresses apart: only the host stays, which nobody can click.
func plain(s string) string {
	s = address.ReplaceAllStringFunc(s, func(m string) string {
		host := address.FindStringSubmatch(m)[1]
		if i := strings.IndexAny(host, `/\?#`); i >= 0 {
			host = host[:i]
		}
		return host[strings.LastIndex(host, "@")+1:]
	})
	s = mail.ReplaceAllStringFunc(s, func(m string) string {
		if !strings.HasPrefix(strings.ToLower(strings.TrimPrefix(m, "<")), "mailto:") {
			// "Data:" and "Tel:" are words, too; only the colon makes a link.
			i := strings.IndexByte(m, ':')
			return strings.Trim(m[:i]+": "+m[i+1:], "<>")
		}
		to, _, _ := strings.Cut(mail.FindStringSubmatch(m)[1], "?")
		return to
	})
	return definition.ReplaceAllString(s, "$1 :")
}

// Live removes links from a text that arrives in pieces.
type Live struct {
	Base string
	held string // not shown yet: a link may begin or end in it
}

const (
	maxHeld = 4000
	mark    = "\x01"
)

// Add takes the next piece and returns what can be shown.
func (l *Live) Add(piece string) string {
	l.held += piece
	at := strings.LastIndexFunc(l.held, unicode.IsSpace)
	if at < 0 {
		at = 0
	} else {
		_, size := utf8.DecodeRuneInString(l.held[at:])
		at += size
	}
	if len(l.held) < maxHeld {
		at = unfinished(l.held[:at])
	}
	out := StripLinks(l.held[:at], l.Base)
	l.held = l.held[at:]
	return out
}

// Rest returns the end of the text.
func (l *Live) Rest() string {
	out := StripLinks(l.held, l.Base)
	l.held = ""
	return out
}

// unfinished returns where a link or tag begins that may still go on. A link
// does not cross an empty line.
func unfinished(s string) int {
	from := 0
	if i := strings.LastIndex(s, "\n\n"); i >= 0 {
		from = i + 2
	}
	var open []int
	at := len(s)
	for i := from; i < len(s); i++ {
		switch s[i] {
		case '[':
			open = append(open, i)
		case ']':
			if len(open) == 0 {
				continue
			}
			begin := open[len(open)-1]
			open = open[:len(open)-1]
			if i+1 == len(s) {
				at = min(at, begin)
			} else if s[i+1] == '(' {
				if _, end := destination(s[i+2:]); end < 0 {
					at = min(at, begin)
				}
			}
		case '<':
			if i+1 == len(s) || !unicode.IsSpace(rune(s[i+1])) && !strings.Contains(s[i:], ">") {
				at = min(at, i)
			}
		}
	}
	if len(open) > 0 {
		at = min(at, open[0])
	}
	if at > 0 && at < len(s) && s[at-1] == '!' {
		at--
	}
	return at
}
