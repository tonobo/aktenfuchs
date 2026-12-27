package feed

import (
	"errors"
	"net/url"
	"strconv"

	"aktenfuchs/internal/config"
)

// SMTPAccess is what people type into a printer.
type SMTPAccess struct {
	Host     string
	Port     int
	Security string // tls, starttls or none
}

// PublicSMTP reads AKTENFUCHS_SMTP_PUBLIC. Nil means that nobody has said how
// printers reach this server; a guess would only cost them time.
func PublicSMTP(cfg *config.Config) (*SMTPAccess, error) {
	if cfg.SMTPPublic == "" {
		return nil, nil
	}
	wrong := errors.New("AKTENFUCHS_SMTP_PUBLIC must look like starttls://scan.example.org:587, with tls, starttls or none in front")
	u, err := url.Parse(cfg.SMTPPublic)
	if err != nil || u.User != nil || u.Path != "" && u.Path != "/" || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
		return nil, wrong
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 || u.Scheme != "tls" && u.Scheme != "starttls" && u.Scheme != "none" {
		return nil, wrong
	}
	return &SMTPAccess{Host: u.Hostname(), Port: port, Security: u.Scheme}, nil
}
