package feed

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"syscall"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/outbound"
)

const maxProblem = 500

// Problem is an error in words for the person who set up the channel. It must
// not hold secrets.
type Problem string

func (p Problem) Error() string { return string(p) }

// Problemf formats a Problem.
func Problemf(format string, args ...any) Problem { return Problem(fmt.Sprintf(format, args...)) }

// Code names a problem that the pages explain in their own words.
type Code string

// Codes are also listed in the migration of channels.last_problem.
const (
	CodeLoginExpired   Code = "login_expired"   // the sign-in at the provider ended
	CodeLoginRefused   Code = "login_refused"   // wrong user name or password
	CodeMailboxRefused Code = "mailbox_refused" // the sign-in is good, but not for this mailbox
	CodeOperator       Code = "operator"        // only the operator can repair it
	CodeFolder         Code = "folder"          // the folder is gone
)

// Coded is a Problem with a code.
type Coded struct {
	Code Code
	Text Problem
}

func (c Coded) Error() string { return string(c.Text) }

// Unwrap makes it a Problem for everybody who does not care.
func (c Coded) Unwrap() error { return c.Text }

// CodeOf returns the code of a problem, if it has one.
func CodeOf(err error) Code {
	var c Coded
	if errors.As(err, &c) {
		return c.Code
	}
	return ""
}

// Explain says in clear words what went wrong. Errors nobody foresaw are not
// shown, because they may tell about the inside of the server; known is false
// then and the caller should log the error.
func Explain(err error) (text string, known bool) {
	var (
		problem Problem
		dns     *net.DNSError
		cert    *tls.CertificateVerificationError
		record  tls.RecordHeaderError
		alert   tls.AlertError
		netErr  net.Error
	)
	switch {
	case errors.As(err, &problem):
		return Clean(string(problem)), true
	case errors.Is(err, app.ErrUnavailable):
		return "Taking in documents is not available right now.", true
	case errors.Is(err, outbound.ErrBlocked):
		return "This address is closed: it belongs to the server itself, to its cloud provider or to a network that the operator has blocked.", true
	case errors.As(err, &dns):
		if dns.IsNotFound {
			return "There is no device or server named " + Clean(dns.Name) + ".", true
		}
		return "The name " + Clean(dns.Name) + " could not be looked up right now.", true
	case errors.As(err, &cert):
		return explainCert(cert), true
	case errors.As(err, &record):
		return "The other side does not speak TLS on this port.", true
	case errors.As(err, &alert):
		return "The encrypted connection failed: " + alert.Error() + ".", true
	case errors.Is(err, syscall.ECONNREFUSED):
		return "The connection was refused. The device or server is there, but nothing answers on this port.", true
	case errors.Is(err, syscall.EHOSTUNREACH), errors.Is(err, syscall.ENETUNREACH), errors.Is(err, syscall.EHOSTDOWN):
		return "The device or server cannot be reached. It may be switched off or in another network.", true
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, os.ErrDeadlineExceeded), errors.As(err, &netErr) && netErr.Timeout():
		return "No answer in time.", true
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.EPIPE), errors.Is(err, net.ErrClosed):
		return "The connection broke off.", true
	}
	return "Something unexpected happened. The log of the server has the details.", false
}

func explainCert(err *tls.CertificateVerificationError) string {
	var (
		host    x509.HostnameError
		invalid x509.CertificateInvalidError
	)
	fingerprint := ""
	if len(err.UnverifiedCertificates) > 0 {
		fingerprint = Fingerprint(err.UnverifiedCertificates[0])
	}
	reason := "is not signed by a known authority"
	switch {
	case errors.Is(err, errPin):
		return "The certificate is not the accepted one. Its SHA-256 fingerprint is " + fingerprint + ". If you replaced it, enter the new one."
	case errors.As(err, &host):
		reason = "is made out to another name"
	case errors.As(err, &invalid) && invalid.Reason == x509.Expired:
		reason = "has expired or is not valid yet"
	}
	return "The certificate " + reason + ". Its SHA-256 fingerprint is " + fingerprint + ". Compare it with the device before you accept it for this way in."
}

// Fingerprint is the SHA-256 of a certificate, as browsers show it.
func Fingerprint(c *x509.Certificate) string {
	return strings.ReplaceAll(fmt.Sprintf("% X", sha256.Sum256(c.Raw)), " ", ":")
}

// Clean makes text from outside fit for the database and the screen.
func Clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	if r := []rune(s); len(r) > maxProblem {
		return string(r[:maxProblem])
	}
	return s
}
