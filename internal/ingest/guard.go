package ingest

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"regexp"
	"slices"
	"strings"

	nethtml "golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// A few KB from a stranger can claim to be a lot. What a reader of a format
// makes of them in memory is limited here, because the libraries do not do it.

const (
	maxZipNames   = 4 << 20   // bytes of the list of files in an archive; about 40,000 names
	maxMailHeader = 1 << 20   // bytes of one header in a mail
	maxHTMLNodes  = 1_000_000 // about 200 MB
	largeFile     = 20 << 20  // of these only one is read into memory at a time
)

// These change nothing for the elements that are open around them. Everything
// else, above all tables, can hide a later end tag from what it should end.
var plainTags = []atom.Atom{atom.Br, atom.Img, atom.Hr, atom.Span, atom.P, atom.Div, atom.Center, atom.Blockquote, atom.Ul, atom.Ol, atom.Li,
	atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6}

// The parser repeats these in each new block until somebody closes them.
var repeated = []atom.Atom{atom.A, atom.B, atom.Big, atom.Code, atom.Em, atom.Font, atom.I, atom.Nobr, atom.S, atom.Small, atom.Strike, atom.Strong, atom.Tt, atom.U}

// listReader stops the reading of an archive's list of names. After that the
// files in it can be read without a limit here.
type listReader struct {
	io.ReaderAt
	left int64
	done bool
}

func (l *listReader) ReadAt(p []byte, at int64) (int, error) {
	if !l.done {
		if l.left -= int64(len(p)); l.left < 0 {
			return 0, errTooLarge
		}
	}
	return l.ReaderAt.ReadAt(p, at)
}

// openZip is the only place that opens an archive. The number of files that an
// archive tells is not to be trusted, and package zip reads names until there are
// no more. An archive with too many of them gives errTooLarge.
func openZip(r io.ReaderAt, size int64) (*zip.Reader, error) {
	l := &listReader{ReaderAt: r, left: maxZipNames}
	z, err := zip.NewReader(l, size)
	l.done = true
	return z, err
}

// zipEntry finds a file by its name. The Open of the archive would make a list of
// all directories first, and one name can have thousands of them.
func zipEntry(z *zip.Reader, name string) *zip.File {
	if i := slices.IndexFunc(z.File, func(e *zip.File) bool { return e.Name == name }); i >= 0 {
		return z.File[i]
	}
	return nil
}

// foreign are the elements in which the parser reads a page by other rules than
// the tokenizer. Nothing of them is shown anyway.
var foreign = regexp.MustCompile(`(?i)<(/?)(svg|math)\b`)

// cutHTML cuts a page where the parser could have made too many nodes of it.
// cut tells that something is missing.
func cutHTML(s string) (out string, cut bool) {
	if len(s) > maxHTML {
		s, cut = s[:maxHTML], true
	}
	s = foreign.ReplaceAllString(s, "<${1}x-$2")
	z := nethtml.NewTokenizer(strings.NewReader(s))
	nodes, at, open := 0, 0, 0
	here := map[atom.Atom]int{} // opened since the last tag that is not plain
	for {
		t := z.Next()
		if t == nethtml.ErrorToken {
			return s, cut
		}
		if nodes += 1 + open; nodes > maxHTMLNodes {
			return s[:at], true
		}
		at += len(z.Raw())
		if t != nethtml.StartTagToken && t != nethtml.EndTagToken && t != nethtml.SelfClosingTagToken {
			continue
		}
		name, _ := z.TagName()
		tag := atom.Lookup(name)
		switch {
		case slices.Contains(repeated, tag) && t == nethtml.EndTagToken:
			if here[tag] > 0 {
				here[tag]--
				open--
			}
		case slices.Contains(repeated, tag):
			here[tag]++
			open++
		case !slices.Contains(plainTags, tag):
			clear(here)
		}
	}
}

// longHeader reports whether a mail, or a part of it, has a header that would
// take a lot of memory.
func longHeader(raw []byte) bool {
	size, header := 0, true
	for len(raw) > 0 {
		line, rest, _ := bytes.Cut(raw, []byte("\n"))
		switch {
		case len(bytes.TrimRight(line, "\r")) == 0:
			header = false
		case bytes.HasPrefix(line, []byte("--")): // perhaps a new part
			size, header = 0, true
		case header:
			if line[0] != ' ' && line[0] != '\t' && bytes.IndexByte(line, ':') < 0 {
				header = false // not a header after all
				break
			}
			if size += len(line); size > maxMailHeader {
				return true
			}
		}
		raw = rest
	}
	return false
}

// largeTurn waits until no other large file is in memory. end is never nil.
func (s *service) largeTurn(ctx context.Context, size int64) (end func(), err error) {
	if size <= largeFile {
		return func() {}, nil
	}
	select {
	case s.large <- struct{}{}:
		return func() { <-s.large }, nil
	case <-ctx.Done():
		return func() {}, ctx.Err()
	}
}
