package mail

import (
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/emersion/go-imap/v2"
	"github.com/emersion/go-imap/v2/imapclient"
)

// What a mail shows without AI, see mailbox_mails.sign.
const (
	signLikely  = "likely"
	signUnclear = "unclear"
	signNothing = "nothing"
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
	// Files that are papers. Pictures are mostly logos.
	paperExts  = []string{".pdf", ".doc", ".docx", ".odt", ".rtf", ".xls", ".xlsx", ".ods", ".xml", ".zip", ".p7m", ".eml"}
	paperTypes = []string{"application/pdf", "application/msword", "application/rtf", "application/xml", "text/xml", "application/zip", "message/rfc822"}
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

// signOf says what subject, names and kinds of attachments tell. inText means
// that the server has found one of the words somewhere in the mail.
func signOf(m *imapclient.FetchMessageBuffer, sender string, inText bool) (sign string, files []string) {
	paper := false
	if m.BodyStructure != nil {
		m.BodyStructure.Walk(func(_ []int, part imap.BodyStructure) bool {
			single, ok := part.(*imap.BodyStructureSinglePart)
			if !ok {
				return true
			}
			name := single.Filename()
			if name != "" {
				files = append(files, name)
			}
			paper = paper || slices.Contains(paperExts, strings.ToLower(path.Ext(name))) || slices.Contains(paperTypes, strings.ToLower(single.MediaType()))
			return true
		})
	}
	named := slices.ContainsFunc(append([]string{m.Envelope.Subject}, files...), func(s string) bool {
		s = strings.ToLower(s)
		return slices.ContainsFunc(nameWords, func(w string) bool { return strings.Contains(s, w) })
	})
	switch {
	case named && paper:
		return signLikely, files
	case !named && returned.MatchString(sender): // it holds the mail that came back
		return signNothing, files
	case named || paper || inText && !bulkSender.MatchString(sender): // advertising is full of such words
		return signUnclear, files
	}
	return signNothing, files
}

// signOfOwn is signOf for a mail that the owner of the mailbox has sent. Most of
// these are only answers. But people also send their own papers, often as a
// photo, so all with a file are worth a look.
func signOfOwn(m *imapclient.FetchMessageBuffer) (sign string, files []string) {
	sign, files = signOf(m, "", false)
	if sign == signLikely || len(files) > 0 {
		sign = signUnclear
	}
	return sign, files
}
