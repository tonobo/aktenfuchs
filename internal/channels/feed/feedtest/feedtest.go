// Package feedtest has stand-ins for tests of the ways in.
package feedtest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"aktenfuchs/internal/app"
	"aktenfuchs/internal/app/apptest"
	"aktenfuchs/internal/channels/feed"
	"aktenfuchs/internal/db"
	"aktenfuchs/internal/dbtest"
	"aktenfuchs/internal/model"
	"aktenfuchs/internal/tenancy"
)

func init() { feed.LoopbackForTests.Store(true) }

// Taken is a file that arrived at the Ingestor.
type Taken struct {
	Tenant  model.ID
	Channel model.ID
	Source  model.Source
	Name    string
	MIME    string
	Data    []byte
	Again   bool // it was there already
}

// Ingestor keeps what it gets and knows the same file per tenant, like the
// real one.
type Ingestor struct {
	app.Ingestor // what no channel needs
	mu           sync.Mutex
	taken        []Taken
	known        map[string]model.ID
	// Answer may refuse a file: with an error for the whole call or a code for
	// the item. It is called without lock.
	Answer func(t Taken) (code string, err error)
}

// Register is a module that installs the stand-in.
func (i *Ingestor) Register(a *app.App) error {
	a.Services.SetIngestor(i)
	return nil
}

// Ingest implements app.Ingestor.
func (i *Ingestor) Ingest(ctx context.Context, r model.IngestRequest) (res model.IngestResult, err error) {
	actor, _ := tenancy.For(ctx)
	if len(actor.Admin) != 1 || actor.UserID != "" || r.Channel == "" {
		return res, errors.New("feedtest: want a channel and the actor of one tenant")
	}
	for _, f := range r.Files {
		data, err := io.ReadAll(f.Data)
		if err != nil {
			return res, err
		}
		t := Taken{Tenant: actor.Admin[0], Channel: r.Channel, Source: r.Source, Name: f.Name, MIME: f.MIME, Data: data}
		item := model.UploadResult{Filename: f.Name}
		if i.Answer != nil {
			if item.Error, err = i.Answer(t); err != nil {
				return res, err
			}
		}
		if item.Error == "" {
			i.keep(&t, &item)
		}
		res.Items = append(res.Items, item)
	}
	return res, nil
}

func (i *Ingestor) keep(t *Taken, item *model.UploadResult) {
	i.mu.Lock()
	defer i.mu.Unlock()
	sum := sha256.Sum256(t.Data)
	key := string(t.Tenant) + hex.EncodeToString(sum[:])
	if i.known == nil {
		i.known = map[string]model.ID{}
	}
	if id, ok := i.known[key]; ok {
		t.Again, item.DuplicateOf, item.Known = true, id, []model.ID{id}
	} else {
		i.known[key] = model.NewID()
		item.DocumentID, item.Made = i.known[key], []model.ID{i.known[key]}
	}
	i.taken = append(i.taken, *t)
}

// Reprocess implements app.Ingestor.
func (i *Ingestor) Reprocess(context.Context, pgx.Tx, model.ID, model.ReprocessOptions) error {
	return errors.New("feedtest: not expected")
}

// Taken returns everything that arrived, repetitions included.
func (i *Ingestor) Taken() []Taken {
	i.mu.Lock()
	defer i.mu.Unlock()
	return append([]Taken(nil), i.taken...)
}

// Channel stores a channel as it is, without the checks of the API.
func Channel(t testing.TB, s *apptest.Server, owner dbtest.Person, kind model.ChannelKind, c feed.Config, password string) feed.Channel {
	t.Helper()
	id := model.NewID()
	var secret []byte
	if password != "" {
		var err error
		if secret, err = s.App.Config.Seal(feed.SecretContext(id), []byte(password)); err != nil {
			t.Fatal(err)
		}
	}
	address := c.Address
	c.Address = ""
	s.Exec(`insert into channels (id, tenant_id, kind, name, address, config, secret) values ($1, $2, $3, $4, nullif($5, ''), $6::jsonb, $7)`,
		id, owner.Tenant, string(kind), string(kind), address, db.JSON(c), secret)
	return Reload(t, s, id)
}

// Reload reads a channel again, with its state.
func Reload(t testing.TB, s *apptest.Server, id model.ID) feed.Channel {
	t.Helper()
	c, err := feed.Load(t.Context(), s.App, id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Cert is a self-signed certificate for 127.0.0.1.
type Cert struct {
	TLS      tls.Certificate
	Pin      string // for Config.CertSHA256
	CertFile string
	KeyFile  string
}

// NewCert makes a certificate. Old printers know RSA only.
func NewCert(t testing.TB, useRSA bool) Cert {
	t.Helper()
	fail := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: "test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"scan.example.org"}}
	var key, public any
	if useRSA {
		k, err := rsa.GenerateKey(rand.Reader, 2048)
		fail(err)
		key, public = k, &k.PublicKey
	} else {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		fail(err)
		key, public = k, &k.PublicKey
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, public, key)
	fail(err)
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	fail(err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
	dir := t.TempDir()
	c := Cert{CertFile: filepath.Join(dir, "tls.crt"), KeyFile: filepath.Join(dir, "tls.key")}
	fail(os.WriteFile(c.CertFile, certPEM, 0o600))
	fail(os.WriteFile(c.KeyFile, keyPEM, 0o600))
	c.TLS, err = tls.X509KeyPair(certPEM, keyPEM)
	fail(err)
	sum := sha256.Sum256(der)
	c.Pin = hex.EncodeToString(sum[:])
	return c
}
