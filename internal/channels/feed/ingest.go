package feed

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"slices"
	"time"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/model"
)

const ingestTimeout = 5 * time.Minute

// ErrTooLarge comes from Spool.
var ErrTooLarge = errors.New("larger than allowed")

var (
	// Item errors that may be gone next time. All others are final.
	passing = []string{"internal", "unavailable", "ai_unavailable", "rate_limited"}

	refusals = map[string]string{
		"empty":         "it is empty",
		"too_large":     "it is too large",
		"unsupported":   "this kind of file is not supported",
		"pdf_broken":    "the PDF is damaged",
		"pdf_encrypted": "the PDF is locked",
		"deadly":        "the program ended several times while it was read",
	}
)

// Got are the documents in a file or mail: new because of it, and there already.
type Got struct{ Made, Known []model.ID }

// Refused means that a file will not be accepted, however often it comes.
type Refused struct{ Code string }

func (r Refused) Error() string {
	if s, ok := refusals[r.Code]; ok {
		return s
	}
	return Clean(r.Code)
}

// Spooled is a file on disk, deleted by Close.
type Spooled struct {
	*os.File
	Size   int64
	SHA256 string
}

// Spool writes r to a temporary file and returns it at the beginning. More
// than limit bytes are ErrTooLarge.
func Spool(a *app.App, r io.Reader, limit int64) (*Spooled, error) {
	f, err := os.CreateTemp(a.Config.TempDir, "channel-*")
	if err != nil {
		return nil, err
	}
	s := &Spooled{File: f}
	h := sha256.New()
	s.Size, err = io.Copy(io.MultiWriter(f, h), io.LimitReader(r, limit+1))
	if err == nil && s.Size > limit {
		err = ErrTooLarge
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		_ = s.Close()
		return nil, err
	}
	s.SHA256 = hex.EncodeToString(h.Sum(nil))
	return s, nil
}

// Close deletes the file.
func (s *Spooled) Close() error { return errors.Join(s.File.Close(), os.Remove(s.Name())) }

// Take hands one file, or one mail, to the Ingestor. Without error it is
// committed. Refused is final, everything else may work later.
func (c Channel) Take(ctx context.Context, a *app.App, src model.Source, name, mime string, data io.Reader) (got Got, err error) {
	// Once it has begun it is finished, also when the process stops.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), ingestTimeout)
	defer cancel()
	res, err := a.Services.Ingestor().Ingest(c.Acting(ctx), model.IngestRequest{
		Channel: c.ID, Source: src, Files: []model.IngestFile{{Name: name, MIME: mime, Data: data}},
	})
	if err != nil {
		return got, err
	}
	code, good := "", 0
	for _, it := range res.Items {
		switch {
		case it.Error == "":
			good++
			got.Made, got.Known = append(got.Made, it.Made...), append(got.Known, it.Known...)
		case code == "" || slices.Contains(passing, it.Error):
			code = it.Error
		}
	}
	switch {
	case slices.Contains(passing, code):
		return got, errors.New("ingest: " + code) // what is stored already is recognized next time
	case code != "" && good == 0:
		return Got{}, Refused{code}
	case code != "":
		a.Log.Warn("a part of a mail was not taken in", "channel", c.ID, "code", code)
	}
	return got, nil
}
