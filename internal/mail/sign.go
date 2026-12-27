package mail

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/emersion/go-imap/v2"
)

// What a mail shows without AI, see mailbox_mails.sign.
const (
	signLikely  = "likely"
	signUnclear = "unclear"
	signNothing = "nothing"

	// Logos and signatures are smaller, scans and photos of papers larger.
	minPicture = 100_000
)

var (
	// The server looks for these in the whole mail. Some servers, Gmail among
	// them, find whole words only, hence the forms.
	textWords = []string{
		"Rechnung", "Rechnungen", "Rechnungsnummer", "Rechnungsbetrag", "Abrechnung", "Quittung", "Zahlungsbeleg", "Kaufbeleg", "Gutschrift", "Mahnung", "Zahlungserinnerung", "invoice", "receipt",
		"Vertrag", "Verträge", "Vertragsnummer", "Vertragsunterlagen", "Vertragsbestätigung", "Mietvertrag", "Arbeitsvertrag", "Kaufvertrag", "Versicherungsschein", "Kündigung", "Kündigungsbestätigung", "contract", "agreement",
	}
	// Parts of words in a subject or in the name of a file.
	nameWords = []string{
		"rechnung", "quittung", "zahlungsbeleg", "kaufbeleg", "gutschrift", "mahnung", "zahlungserinnerung", "invoice", "receipt",
		"vertrag", "verträge", "versicherungsschein", "kündigung", "contract", "agreement",
	}
	// Files that are papers. For pictures see minPicture.
	paperExts   = []string{".pdf", ".doc", ".docx", ".odt", ".rtf", ".xls", ".xlsx", ".ods", ".xml", ".zip", ".p7m", ".eml"}
	paperTypes  = []string{"application/pdf", "application/msword", "application/rtf", "application/xml", "text/xml", "application/zip", "message/rfc822"}
	pictureExts = []string{".jpg", ".jpeg", ".png", ".tif", ".tiff", ".heic", ".heif", ".webp", ".bmp"}
)

// bulkSender are addresses of newsletters, and of servers that send a mail back.
var bulkSender = regexp.MustCompile(`(^|[@._+-])(news|newsletters?|mailrobot|promotions?[0-9]*|promo|marketing|campaigns?|mailings?|werbung|angebote|offers?|deals|gutschein|friendupdates|pageupdates|mailer-daemon|postmaster)([@._+-]|$)`)

var returned = regexp.MustCompile(`^(mailer-daemon|postmaster)@`)

// anyOf matches mails with one of the words anywhere.
func anyOf(words []string) imap.SearchCriteria {
	if len(words) == 1 {
		return imap.SearchCriteria{Text: words}
	}
	half := len(words) / 2 // balanced, because servers limit the depth
	return imap.SearchCriteria{Or: [][2]imap.SearchCriteria{{anyOf(words[:half]), anyOf(words[half:])}}}
}

func ascii(words []string) []string {
	return slices.DeleteFunc(slices.Clone(words), func(w string) bool {
		return strings.ContainsFunc(w, func(r rune) bool { return r > 127 })
	})
}

// attached is a part of a mail.
type attached struct {
	name, kind string
	size       int64 // decoded, in bytes
}

func (p attached) isPicture() bool {
	kind := strings.ToLower(p.kind)
	return p.size >= minPicture && (strings.HasPrefix(kind, "image/") && kind != "image/gif" || slices.Contains(pictureExts, strings.ToLower(path.Ext(p.name))))
}

func partsOf(mail imap.BodyStructure) (parts []attached) {
	if mail == nil {
		return nil
	}
	mail.Walk(func(_ []int, part imap.BodyStructure) bool {
		if single, ok := part.(*imap.BodyStructureSinglePart); ok {
			size := int64(single.Size)
			if strings.EqualFold(single.Encoding, "base64") {
				size = size * 3 / 4
			}
			parts = append(parts, attached{single.Filename(), single.MediaType(), size})
		}
		return true
	})
	return parts
}

// signOf says what subject, names and kinds of attachments tell. inText means
// that the server has found one of the words somewhere in the mail.
func signOf(subject string, parts []attached, sender string, inText bool) (sign string, files []string) {
	paper, picture := false, false
	for _, p := range parts {
		if p.name != "" {
			files = append(files, p.name)
		}
		paper = paper || slices.Contains(paperExts, strings.ToLower(path.Ext(p.name))) || slices.Contains(paperTypes, strings.ToLower(p.kind))
		picture = picture || p.isPicture()
	}
	named := slices.ContainsFunc(append([]string{subject}, files...), func(s string) bool {
		s = strings.ToLower(s)
		return slices.ContainsFunc(nameWords, func(w string) bool { return strings.Contains(s, w) })
	})
	switch {
	case named && paper:
		return signLikely, files
	case !named && returned.MatchString(sender): // it holds the mail that came back
		return signNothing, files
	case named || paper || (inText || picture) && !bulkSender.MatchString(sender): // advertising is full of both
		return signUnclear, files
	}
	return signNothing, files
}

// signOfOwn is signOf for a mail that the owner of the mailbox has sent. Most of
// these are only answers. But people also send their own papers, often as a
// photo, so all with a file are worth a look.
func signOfOwn(subject string, parts []attached) (sign string, files []string) {
	sign, files = signOf(subject, parts, "", false)
	if sign == signLikely || len(files) > 0 {
		sign = signUnclear
	}
	return sign, files
}
