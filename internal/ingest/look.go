package ingest

// MailLook is a mail for somebody who decides whether to keep it.
type MailLook struct {
	From, To, Subject, Text string
	Files                   []MailFile
}

// MailFile is an attachment, or a picture within the text.
type MailFile struct {
	Name string
	Data []byte
}

// LookAt reads a mail without keeping anything. The text is plain: it has no
// markup and loads nothing from elsewhere.
func LookAt(raw []byte) MailLook {
	m := parseMail(raw)
	l := MailLook{From: m.origin.from, To: m.to, Subject: m.origin.subject, Text: m.body()}
	for _, p := range m.parts {
		l.Files = append(l.Files, MailFile{Name: orElse(p.name, p.mime), Data: p.data})
	}
	return l
}
