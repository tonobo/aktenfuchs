package mail

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/emersion/go-sasl"
	"github.com/emersion/go-smtp"
	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/metrics"
	"aktenfuchs/internal/model"
)

const (
	smtpKey = "smtp:" // prefix in mail_seen

	maxRecipients = 20
	maxLine       = 1 << 20 // some devices write base64 without line breaks
	writeTimeout  = time.Minute
	lookupTimeout = 10 * time.Second
	storeTimeout  = 6 * time.Minute // for all recipients; storing one is limited to 5
	stopGrace     = 20 * time.Second

	// A device that got no answer sends the same bytes again.
	repeatWindow = 7 * 24 * time.Hour

	failureWindow   = 15 * time.Minute
	loginsPerPair   = 10  // of one user from one address
	loginsPerPeer   = 200 // many devices may share an address
	loginsPerUser   = 100
	unknownPerPeer  = 50
	failedLoginWait = time.Second
)

// The library sends errors to the other side as they are, so sessions return
// nothing but these.
var (
	errTrouble   = &smtp.SMTPError{Code: 451, EnhancedCode: smtp.EnhancedCode{4, 3, 0}, Message: "Something went wrong here, please try again later"}
	errStopping  = &smtp.SMTPError{Code: 421, EnhancedCode: smtp.EnhancedCode{4, 3, 2}, Message: "The server is restarting, please try again"}
	errLogin     = &smtp.SMTPError{Code: 535, EnhancedCode: smtp.EnhancedCode{5, 7, 8}, Message: "User or password is wrong. The user is the full address."}
	errThrottled = &smtp.SMTPError{Code: 454, EnhancedCode: smtp.EnhancedCode{4, 7, 0}, Message: "Too many failed attempts, please try again in 15 minutes"}
	// One answer for all reasons, so that addresses cannot be tried out.
	errRecipient = &smtp.SMTPError{Code: 550, EnhancedCode: smtp.EnhancedCode{5, 1, 1}, Message: "Unknown recipient, or login or sender not accepted"}
)

// receiver is the mail server for printers and forwarded mail. It delivers to
// channels only and never relays.
type receiver struct {
	app         *app.App
	pairs       *feed.Throttle // failed logins by address and user
	peers       *feed.Throttle // failed logins by address
	users       *feed.Throttle // failed logins by user
	strangers   *feed.Throttle // refused recipients by address
	loginWait   time.Duration
	onListening func(plain, encrypted net.Addr) // for tests

	ctx    context.Context // of all sessions, ends when stop gives up
	cancel context.CancelFunc

	mu       sync.Mutex
	stopping bool
	active   sync.WaitGroup
}

func newReceiver(a *app.App) *receiver {
	ctx, cancel := context.WithCancel(context.Background())
	return &receiver{app: a, ctx: ctx, cancel: cancel, loginWait: failedLoginWait, pairs: feed.NewThrottle(loginsPerPair, failureWindow), peers: feed.NewThrottle(loginsPerPeer, failureWindow),
		users: feed.NewThrottle(loginsPerUser, failureWindow), strangers: feed.NewThrottle(unknownPerPeer, failureWindow)}
}

// run serves until ctx ends, then lets mails that are being stored finish.
func (r *receiver) run(ctx context.Context) error {
	cfg := r.app.Config
	if cfg.SMTPListen == "" && cfg.SMTPTLSListen == "" {
		return nil
	}
	tlsConfig, err := serverTLS(cfg.SMTPTLSCertFile, cfg.SMTPTLSKeyFile, func(end time.Time) {
		r.app.Metrics.SMTPCertificate.WithLabelValues().Set(float64(end.Unix()))
	})
	if err != nil {
		return fmt.Errorf("certificate for receiving mail: %w", err)
	}
	if cfg.SMTPTLSListen != "" && tlsConfig == nil {
		return errors.New("AKTENFUCHS_SMTP_TLS_LISTEN needs AKTENFUCHS_SMTP_TLS_CERT and AKTENFUCHS_SMTP_TLS_KEY")
	}
	switch {
	case cfg.SMTPInsecureAuth:
		r.app.Log.Warn("printers may log in without encryption: passwords and scans can be read in the network. Unset AKTENFUCHS_SMTP_INSECURE_AUTH when all devices use TLS")
	case tlsConfig == nil:
		r.app.Log.Warn("receiving mail without a certificate: nobody can log in, only channels without password work. Set AKTENFUCHS_SMTP_TLS_CERT and AKTENFUCHS_SMTP_TLS_KEY")
	}

	srv := smtp.NewServer(smtp.BackendFunc(func(c *smtp.Conn) (smtp.Session, error) {
		return &session{r: r, conn: c.Conn(), peer: peer(c.Conn().RemoteAddr())}, nil
	}))
	srv.Domain = cfg.SMTPDomain
	srv.TLSConfig = tlsConfig
	srv.AllowInsecureAuth = cfg.SMTPInsecureAuth
	srv.MaxRecipients = maxRecipients
	srv.MaxMessageBytes = maxMessage(r.app)
	srv.MaxLineLength = maxLine
	srv.ReadTimeout = readIdle // applied by conn
	srv.WriteTimeout = writeTimeout
	srv.ErrorLog = slog.NewLogLogger(r.app.Log.With("part", "smtp").Handler(), slog.LevelInfo)

	var plain, encrypted net.Listener
	if cfg.SMTPListen != "" {
		if plain, err = net.Listen("tcp", cfg.SMTPListen); err != nil {
			return err
		}
		plain = r.limit(plain)
		defer func() { _ = plain.Close() }()
	}
	if cfg.SMTPTLSListen != "" {
		if encrypted, err = net.Listen("tcp", cfg.SMTPTLSListen); err != nil {
			return err
		}
		encrypted = tls.NewListener(r.limit(encrypted), tlsConfig)
		defer func() { _ = encrypted.Close() }()
	}

	ended := make(chan error, 2)
	var wg sync.WaitGroup
	var addrs [2]net.Addr
	for i, l := range []net.Listener{plain, encrypted} {
		if l != nil {
			addrs[i] = l.Addr()
			r.app.Log.Info("receiving mail", "addr", l.Addr().String(), "tls", i == 1, "starttls", i == 0 && tlsConfig != nil)
			wg.Go(func() { ended <- srv.Serve(l) })
		}
	}
	if r.onListening != nil {
		r.onListening(addrs[0], addrs[1])
	}
	select {
	case <-ctx.Done():
	case err = <-ended:
	}
	r.stop()
	_ = srv.Close() // ends listeners and connections
	// It does not know a listener whose Serve has only just begun, which would
	// then wait for connections forever.
	for _, l := range []net.Listener{plain, encrypted} {
		if l != nil {
			_ = l.Close()
		}
	}
	wg.Wait()
	return err
}

func (r *receiver) limit(l net.Listener) net.Listener {
	limited := limit(l)
	limited.count = r.app.Metrics.SMTPConnections.Add
	return limited
}

// stop refuses new mails and waits for those being stored.
func (r *receiver) stop() {
	r.mu.Lock()
	r.stopping = true
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.active.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(stopGrace):
	}
	r.cancel()
}

func (r *receiver) begin() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.stopping {
		return false
	}
	r.active.Add(1)
	return true
}

// login finds the channel of a user. The password is compared in the same way
// for users that do not exist.
func (r *receiver) login(peer, user, password string) (c feed.Channel, err error) {
	defer func() {
		result := metrics.Error
		switch {
		case err == nil:
			result = metrics.OK
		case errors.Is(err, errLogin):
			result = metrics.Refused
		case errors.Is(err, errThrottled):
			result = metrics.Limited
			r.app.Metrics.RateLimited.WithLabelValues("smtp").Inc()
		}
		r.app.Metrics.SMTPLogins.WithLabelValues(result).Inc()
	}()
	user = strings.ToLower(strings.TrimSpace(user))
	pair := peer + " " + user
	if r.pairs.Blocked(pair) || r.peers.Blocked(peer) || r.users.Blocked(user) {
		return feed.Channel{}, errThrottled
	}
	ctx, cancel := context.WithTimeout(r.ctx, lookupTimeout)
	defer cancel()
	c, err = feed.ByAddress(ctx, r.app, user)
	if err != nil && !errors.Is(err, feed.ErrNoChannel) {
		r.app.Log.Error("look up smtp user", "err", err)
		return feed.Channel{}, errTrouble
	}
	want, got := sha256.Sum256([]byte(c.Password)), sha256.Sum256([]byte(password))
	if subtle.ConstantTimeCompare(want[:], got[:]) != 1 || err != nil || c.Password == "" {
		r.pairs.Allow(pair)
		r.peers.Allow(peer)
		r.users.Allow(user)
		r.app.Log.Warn("smtp login refused", "remote", peer, "channel", c.ID)
		time.Sleep(r.loginWait)
		return feed.Channel{}, errLogin
	}
	return c, nil
}

// session is one connection.
type session struct {
	r    *receiver
	conn net.Conn
	peer string
	user *feed.Channel // after login
	from string
	to   []feed.Channel
}

func (s *session) Reset()        { s.from, s.to = "", nil }
func (s *session) Logout() error { return nil }

func (s *session) AuthMechanisms() []string { return []string{sasl.Plain, sasl.Login} }

func (s *session) Auth(mech string) (sasl.Server, error) {
	if s.r.peers.Blocked(s.peer) {
		s.r.app.Metrics.SMTPLogins.WithLabelValues(metrics.Limited).Inc()
		s.r.app.Metrics.RateLimited.WithLabelValues("smtp").Inc()
		return nil, errThrottled
	}
	login := func(user, password string) error {
		c, err := s.r.login(s.peer, user, password)
		if err != nil {
			return err
		}
		s.user = &c
		trust(s.conn)
		return nil
	}
	switch mech {
	case sasl.Plain:
		return sasl.NewPlainServer(func(_, user, password string) error { return login(user, password) }), nil
	case sasl.Login:
		return &loginServer{login: login}, nil
	}
	return nil, smtp.ErrAuthUnknownMechanism
}

func (s *session) Mail(from string, _ *smtp.MailOptions) error {
	s.Reset()
	s.from = from
	return nil
}

func (s *session) Rcpt(to string, _ *smtp.RcptOptions) error {
	if s.user == nil && s.r.strangers.Blocked(s.peer) {
		s.r.app.Metrics.RateLimited.WithLabelValues("smtp").Inc()
		return errThrottled
	}
	ctx, cancel := context.WithTimeout(s.r.ctx, lookupTimeout)
	defer cancel()
	c, err := feed.ByAddress(ctx, s.r.app, strings.ToLower(to))
	if err != nil && !errors.Is(err, feed.ErrNoChannel) {
		s.r.app.Log.Error("look up smtp recipient", "err", err)
		return errTrouble
	}
	if reason := s.refuse(c, err); reason != "" {
		if s.user == nil {
			s.r.strangers.Allow(s.peer)
		}
		s.r.app.Metrics.SMTPRefused.WithLabelValues(reason).Inc()
		s.r.app.Log.Warn("smtp recipient refused", "remote", s.peer, "channel", c.ID, "reason", reason)
		return errRecipient
	}
	if !slices.ContainsFunc(s.to, func(o feed.Channel) bool { return o.ID == c.ID }) {
		s.to = append(s.to, c)
	}
	trust(s.conn)
	return nil
}

// refuse checks each recipient by itself. A login counts for all channels of
// the same owner, because a printer has one login and an address book. The
// reasons are those of docs/metrics.md.
func (s *session) refuse(c feed.Channel, err error) (reason string) {
	switch {
	case err != nil:
		return "unknown"
	case c.Password == "" && len(c.Config.AllowedSenders) == 0:
		return "not_ready"
	case c.Password != "" && (s.user == nil || s.user.Tenant != c.Tenant):
		return "login"
	case !c.Config.Allows(s.from):
		return "sender"
	}
	return ""
}

// Data answers 250 only after every recipient has the mail for good. If one
// fails, the device sends the mail again and the others recognize it.
func (s *session) Data(in io.Reader) error {
	if !s.r.begin() {
		return errStopping
	}
	defer s.r.active.Done()
	a := s.r.app
	f, err := feed.Spool(a, in, maxMessage(a))
	if err != nil {
		if tooLarge := smtp.ErrDataTooLarge; errors.Is(err, tooLarge) || errors.Is(err, feed.ErrTooLarge) {
			return tooLarge
		}
		a.Log.Warn("receive mail", "remote", s.peer, "err", err)
		return errTrouble
	}
	defer func() { _ = f.Close() }()
	src, err := describe(model.SourceSMTP, f)
	if err != nil {
		a.Log.Error("read mail", "err", err)
		return errTrouble
	}
	if src.From == "" {
		src.From = feed.Clean(s.from)
	}

	ctx, cancel := context.WithTimeout(s.r.ctx, storeTimeout)
	defer cancel()
	var refused error
	for _, c := range s.to {
		err := s.r.deliver(ctx, c, src, f)
		var no feed.Refused
		switch {
		case err == nil:
		case errors.As(err, &no):
			refused = &smtp.SMTPError{Code: 554, EnhancedCode: smtp.EnhancedCode{5, 6, 0}, Message: "The mail was not accepted: " + no.Error()}
		default:
			a.Log.Error("store mail", "channel", c.ID, "err", err)
			return errTrouble
		}
	}
	return refused
}

func (r *receiver) deliver(ctx context.Context, c feed.Channel, src model.Source, f *feed.Spooled) (err error) {
	result := "taken"
	defer func() {
		var no feed.Refused
		switch {
		case errors.As(err, &no):
			result = metrics.Refused
		case err != nil:
			result = metrics.Failed
		}
		r.app.Metrics.Mails.WithLabelValues("smtp", result).Inc()
	}()
	key := smtpKey + f.SHA256
	seen, err := c.Seen(ctx, r.app, key, repeatWindow)
	if err != nil || seen {
		result = "known"
		return err
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	health := feed.Health{OK: true}
	_, err = c.Take(ctx, r.app, src, fileName(src.Subject), mimeMessage, f)
	var no feed.Refused
	if errors.As(err, &no) {
		health = feed.Health{Problem: "A mail was not accepted: " + no.Error() + "."}
	} else if err != nil {
		return err
	}
	// The mail is stored. What fails from here on must not make the device send
	// it again.
	if err == nil {
		if err := r.app.DB.Tx(c.Acting(ctx), func(ctx context.Context, tx pgx.Tx) error { return c.MarkSeen(ctx, tx, key, src.MessageID) }); err != nil {
			r.app.Log.Error("remember mail", "channel", c.ID, "err", err)
		}
	}
	if err := feed.Report(ctx, r.app, c.ID, health); err != nil {
		r.app.Log.Error("store channel health", "channel", c.ID, "err", err)
	}
	return err
}

// loginServer speaks AUTH LOGIN, which old printers know instead of PLAIN.
type loginServer struct {
	login func(user, password string) error
	step  int
	user  string
}

func (l *loginServer) Next(response []byte) (challenge []byte, done bool, err error) {
	if l.step == 0 && response == nil {
		l.step = 1
		return []byte("Username:"), false, nil
	}
	if l.step < 2 { // the user may come with the command
		l.step, l.user = 2, string(response)
		return []byte("Password:"), false, nil
	}
	if l.step > 2 {
		return nil, false, sasl.ErrUnexpectedClientResponse
	}
	l.step = 3
	return nil, true, l.login(l.user, string(response))
}

// checkSMTP looks at everything on this side; whether the printer is set up
// right shows with the first scan.
func checkSMTP(ctx context.Context, a *app.App, c feed.Channel) (string, error) {
	cfg := a.Config
	if c.Password == "" && len(c.Config.AllowedSenders) == 0 {
		return "", feed.Problem("Set a password or allow at least one sender. Until then nobody can deliver.")
	}
	listens := []string{cfg.SMTPListen, cfg.SMTPTLSListen}
	if !cfg.ReceivesMail() {
		return "", feed.Problem("Receiving mail is not switched on. An administrator has to set AKTENFUCHS_SMTP_LISTEN.")
	}
	if listens[0] == "" && listens[1] == "" {
		return "The address is ready. Mail is received by another process, which was not checked.", nil
	}
	if c.Password != "" && cfg.SMTPTLSCertFile == "" && !cfg.SMTPInsecureAuth {
		return "", feed.Problem("The device cannot log in: the server has no certificate, and logins without encryption are switched off. " +
			"An administrator has to set a certificate or AKTENFUCHS_SMTP_INSECURE_AUTH.")
	}
	for i, l := range listens {
		if l == "" {
			continue
		}
		if err := greets(ctx, l, i == 1); err != nil {
			a.Log.Warn("smtp receiver does not answer", "listen", l, "err", err)
			return "", feed.Problemf("The mail server of aktenfuchs does not answer on %s. The log of the server says why.", l)
		}
	}
	return "The address is ready to receive mail.", nil
}

// greets connects to the server's own listener.
func greets(ctx context.Context, listen string, encrypted bool) error {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); host == "" || ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	ctx, cancel := context.WithTimeout(ctx, lookupTimeout)
	defer cancel()
	c, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(host, port))
	if err != nil {
		return err
	}
	defer func() { _ = c.Close() }()
	if deadline, ok := ctx.Deadline(); ok {
		if err := c.SetDeadline(deadline); err != nil {
			return err
		}
	}
	if encrypted {
		// It is our own port on this machine; the name does not fit anyway.
		c = tls.Client(c, &tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12})
	}
	b := make([]byte, 4)
	if _, err := io.ReadFull(c, b); err != nil {
		return err
	}
	if string(b) != "220 " {
		return fmt.Errorf("unexpected greeting %q", b)
	}
	return nil
}
