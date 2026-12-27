package mail

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maxConns        = 100
	crowded         = maxConns / 2 // from here on one connection per address
	maxConnsPerPeer = 5
	readIdle        = time.Minute
	strangerSession = time.Minute // until a login or an accepted recipient
	maxSession      = 20 * time.Minute
)

// Old printers know TLS 1.2 but often no AES-GCM, so CBC with SHA-1 stays. TLS
// 1.0, 1.1 and key exchange without forward secrecy are out.
var cipherSuites = []uint16{
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384, tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
	tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305_SHA256, tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305_SHA256,
	tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA, tls.TLS_ECDHE_RSA_WITH_AES_128_CBC_SHA,
	tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA, tls.TLS_ECDHE_RSA_WITH_AES_256_CBC_SHA,
}

// certificate reads a key pair again when the files have changed, so that a
// renewed certificate needs no restart.
type certificate struct {
	certFile, keyFile string
	loaded            func(end time.Time) // may be nil

	mu      sync.Mutex
	changed time.Time
	pair    *tls.Certificate
}

func (c *certificate) get() (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, err := newest(c.certFile, c.keyFile)
	if err == nil && c.pair != nil && at.Equal(c.changed) {
		return c.pair, nil
	}
	if err == nil {
		var pair tls.Certificate
		if pair, err = tls.LoadX509KeyPair(c.certFile, c.keyFile); err == nil {
			c.pair, c.changed = &pair, at
			if c.loaded != nil && pair.Leaf != nil {
				c.loaded(pair.Leaf.NotAfter)
			}
		}
	}
	if c.pair != nil {
		return c.pair, nil // half written files: the old one is still good
	}
	return nil, err
}

func newest(files ...string) (t time.Time, err error) {
	for _, f := range files {
		i, err := os.Stat(f)
		if err != nil {
			return t, err
		}
		if i.ModTime().After(t) {
			t = i.ModTime()
		}
	}
	return t, nil
}

// serverTLS returns nil if no certificate is configured.
func serverTLS(certFile, keyFile string, loaded func(end time.Time)) (*tls.Config, error) {
	if certFile == "" && keyFile == "" {
		return nil, nil
	}
	if certFile == "" || keyFile == "" {
		return nil, errors.New("AKTENFUCHS_SMTP_TLS_CERT and AKTENFUCHS_SMTP_TLS_KEY belong together")
	}
	c := &certificate{certFile: certFile, keyFile: keyFile, loaded: loaded}
	if _, err := c.get(); err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12, CipherSuites: cipherSuites,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return c.get() },
	}, nil
}

// listener limits connections and gives each one a read timeout that starts
// again with every piece that arrives. The SMTP library would count a whole
// mail as one read, which is too short for a slow printer. A few addresses
// cannot take all places, and somebody unknown does not keep one for long.
type listener struct {
	net.Listener
	idle, stranger, session time.Duration
	count                   func(float64) // open connections, by the change

	mu    sync.Mutex
	conns map[string]int
	total int
}

func limit(l net.Listener) *listener {
	return &listener{Listener: l, idle: readIdle, stranger: strangerSession, session: maxSession, conns: map[string]int{}, count: func(float64) {}}
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		who := peer(c.RemoteAddr())
		if !l.enter(who) {
			_ = c.Close()
			continue
		}
		now := time.Now()
		o := &conn{Conn: c, idle: l.idle, known: now.Add(l.session), leave: sync.OnceFunc(func() { l.leave(who) })}
		o.end.Store(new(now.Add(l.stranger)))
		return o, nil
	}
}

func (l *listener) enter(who string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	most := maxConnsPerPeer
	if l.total >= crowded {
		most = 1
	}
	if l.total >= maxConns || l.conns[who] >= most {
		return false
	}
	l.total++
	l.count(1)
	l.conns[who]++
	return true
}

func (l *listener) leave(who string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.total--
	l.count(-1)
	if l.conns[who]--; l.conns[who] == 0 {
		delete(l.conns, who)
	}
}

type conn struct {
	net.Conn
	idle  time.Duration
	end   atomic.Pointer[time.Time]
	known time.Time // end once trusted
	leave func()
}

// trust gives a connection the time for a slow device.
func trust(c net.Conn) {
	if t, ok := c.(*tls.Conn); ok {
		c = t.NetConn()
	}
	if c, ok := c.(*conn); ok {
		c.end.Store(&c.known)
	}
}

func (c *conn) Read(b []byte) (int, error) {
	t := time.Now().Add(c.idle)
	if end := *c.end.Load(); t.After(end) {
		t = end
	}
	if err := c.Conn.SetReadDeadline(t); err != nil {
		return 0, err
	}
	return c.Conn.Read(b)
}

func (c *conn) SetReadDeadline(time.Time) error { return nil }

func (c *conn) Close() error {
	c.leave()
	return c.Conn.Close()
}
