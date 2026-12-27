package ingest

import (
	"context"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/model"
)

const (
	chunkSize    = 2800 // characters, about 800 tokens
	chunkOverlap = 300
)

type chunk struct {
	from, to int // pages
	text     string
	private  bool // see storedPage
}

type piece struct {
	page int
	text string
}

// chunksOf cuts the text of the document, and apart from it that of the mail it
// came with.
func chunksOf(pages []storedPage) []chunk {
	note := makeChunks(slices.DeleteFunc(slices.Clone(pages), func(p storedPage) bool { return !p.private }))
	for i := range note {
		note[i].private = true
	}
	return append(makeChunks(withoutPrivate(pages)), note...)
}

// makeChunks cuts the text into parts of about chunkSize characters, between
// paragraphs, lines or sentences where possible. Each one starts with the end of
// the one before, so that a thought across the border is found, too.
func makeChunks(pages []storedPage) (out []chunk) {
	var pieces []piece
	for _, p := range pages {
		for para := range strings.SplitSeq(p.text, "\n\n") {
			if para = strings.TrimSpace(para); para != "" {
				for _, t := range split(para, chunkSize-chunkOverlap) {
					pieces = append(pieces, piece{p.n, t})
				}
			}
		}
	}
	var now []piece
	size, fresh := 0, 0
	flush := func() {
		if fresh == 0 {
			return
		}
		texts := make([]string, len(now))
		for i, p := range now {
			texts[i] = p.text
		}
		out = append(out, chunk{from: now[0].page, to: now[len(now)-1].page, text: strings.Join(texts, "\n\n")})
		last := now[len(now)-1]
		now = []piece{{last.page, tail(last.text, chunkOverlap)}}
		size, fresh = utf8.RuneCountInString(now[0].text), 0
	}
	for _, p := range pieces {
		n := utf8.RuneCountInString(p.text)
		if size+n > chunkSize {
			flush()
		}
		now, size, fresh = append(now, p), size+n, fresh+1
	}
	flush()
	return out
}

// split cuts a text longer than limit characters.
func split(s string, limit int) (out []string) {
	for utf8.RuneCountInString(s) > limit {
		end := 0 // byte offset of the character at limit
		for range limit {
			_, n := utf8.DecodeRuneInString(s[end:])
			end += n
		}
		cut := end
		for _, sep := range []string{"\n", ". ", " "} {
			if i := strings.LastIndex(s[:end], sep); i > end/2 {
				cut = i + len(sep)
				break
			}
		}
		out = append(out, strings.TrimSpace(s[:cut]))
		s = strings.TrimSpace(s[cut:])
	}
	if s != "" {
		out = append(out, s)
	}
	return out
}

// tail returns about the last n characters, from the start of a word.
func tail(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	s = string(r[len(r)-n:])
	if i := strings.IndexAny(s, " \n"); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}

// writeChunks replaces the chunks. If the text is the same, they and their
// vectors stay.
func writeChunks(ctx context.Context, tx pgx.Tx, tenant, document model.ID, chunks []chunk) error {
	rows, err := tx.Query(ctx, `select page_from, page_to, text, owner_only from chunks where document_id = $1 order by idx`, document)
	if err != nil {
		return err
	}
	old, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (c chunk, err error) {
		return c, r.Scan(&c.from, &c.to, &c.text, &c.private)
	})
	if err != nil || slices.Equal(old, chunks) {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from chunks where document_id = $1`, document); err != nil {
		return err
	}
	at := 0
	for part := range slices.Chunk(chunks, 200) {
		idx, from, to := make([]int, len(part)), make([]int, len(part)), make([]int, len(part))
		text, private := make([]string, len(part)), make([]bool, len(part))
		for i, c := range part {
			idx[i], from[i], to[i], text[i], private[i] = at, c.from, c.to, c.text, c.private
			at++
		}
		if _, err := tx.Exec(ctx, `insert into chunks (tenant_id, document_id, idx, page_from, page_to, text, owner_only)
			select $1::uuid, $2::uuid, * from unnest($3::integer[], $4::integer[], $5::integer[], $6::text[], $7::boolean[])`,
			tenant, document, idx, from, to, text, private); err != nil {
			return err
		}
	}
	return nil
}
