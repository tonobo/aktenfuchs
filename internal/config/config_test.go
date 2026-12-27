package config_test

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"aktenfuchs/internal/config"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func valid() map[string]string {
	return map[string]string{
		"AKTENFUCHS_DATABASE_URL": "postgres://localhost/x",
		"AKTENFUCHS_SECRET_KEY":   base64.StdEncoding.EncodeToString(make([]byte, 32)),
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	m := valid()
	file := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(file, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m["AKTENFUCHS_HETZNER_API_KEY_FILE"] = file
	m["AKTENFUCHS_BASE_URL"] = "https://docs.example.org/"
	c, err := config.Load(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.HetznerAPIKey != "from-file" || c.BaseURL != "https://docs.example.org" || !c.Secure() || !c.LocalLogin ||
		c.OCRProvider != config.OCRTesseract || c.MigrateDatabaseURL != c.DatabaseURL {
		t.Errorf("config = %+v", c)
	}
}

func TestLoadReportsAllMistakes(t *testing.T) {
	t.Parallel()
	_, err := config.Load(env(map[string]string{
		"AKTENFUCHS_SECRET_KEY":   "short",
		"AKTENFUCHS_JOB_WORKERS":  "many",
		"AKTENFUCHS_OCR_PROVIDER": "mistral",
	}))
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"SECRET_KEY", "DATABASE_URL", "JOB_WORKERS", "MISTRAL_API_KEY"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%q is missing in: %v", want, err)
		}
	}
}

func TestSeal(t *testing.T) {
	t.Parallel()
	c := &config.Config{SecretKey: make([]byte, 32)}
	sealed, err := c.Seal("channel:1", []byte("hunter2"))
	if err != nil || bytes.Contains(sealed, []byte("hunter2")) {
		t.Fatalf("sealed %q, err %v", sealed, err)
	}
	plain, err := c.Open("channel:1", sealed)
	if err != nil || string(plain) != "hunter2" {
		t.Fatalf("plain %q, err %v", plain, err)
	}
	if _, err := c.Open("channel:2", sealed); !errors.Is(err, config.ErrSealed) {
		t.Errorf("opened in another context: %v", err)
	}
	if _, err := c.Open("channel:1", sealed[:5]); !errors.Is(err, config.ErrSealed) {
		t.Errorf("opened a fragment: %v", err)
	}
	other := &config.Config{SecretKey: bytes.Repeat([]byte{1}, 32)}
	if _, err := other.Open("channel:1", sealed); !errors.Is(err, config.ErrSealed) {
		t.Errorf("opened with another key: %v", err)
	}
}

func TestVAPIDKeyIsStable(t *testing.T) {
	t.Parallel()
	c := &config.Config{SecretKey: make([]byte, 32)}
	a, err := c.VAPIDKey()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := c.VAPIDKey()
	if !a.Equal(b) {
		t.Error("the key changes")
	}
}

func TestOutboundDeny(t *testing.T) {
	t.Parallel()
	load := func(v string) (*config.Config, error) {
		m := valid()
		m["AKTENFUCHS_OUTBOUND_DENY"] = v
		return config.Load(env(m))
	}
	for in, want := range map[string]string{
		"": "[]", " , ": "[]", "192.0.2.7/24, 2001:db8::1/32": "[192.0.2.0/24 2001:db8::/32]", "192.0.2.7,2001:db8::1": "[192.0.2.7/32 2001:db8::1/128]",
	} {
		if c, err := load(in); err != nil || fmt.Sprint(c.OutboundDeny) != want {
			t.Errorf("%q: %v", in, err)
		}
	}
	for _, in := range []string{"cluster", "192.0.2.0/33", "192.0.2.0/24;192.0.3.0/24", "::ffff:192.0.2.0/120", "fe80::1%eth0"} {
		if _, err := load(in); err == nil || !strings.Contains(err.Error(), "AKTENFUCHS_OUTBOUND_DENY") {
			t.Errorf("%q: %v", in, err)
		}
	}
}

func TestChannelAllow(t *testing.T) {
	t.Parallel()
	load := func(v string) (*config.Config, error) {
		m := valid()
		m["AKTENFUCHS_CHANNEL_ALLOW"] = v
		return config.Load(env(m))
	}
	for in, want := range map[string]string{
		"": "[]", "192.0.2.7": "[{192.0.2.7/32 0}]", "192.0.2.7:443, 192.0.2.0/24:80": "[{192.0.2.7/32 443} {192.0.2.0/24 80}]",
		"2001:db8::7,[2001:db8::7]:443,[2001:db8::/32]:993": "[{2001:db8::7/128 0} {2001:db8::7/128 443} {2001:db8::/32 993}]",
	} {
		if c, err := load(in); err != nil || fmt.Sprint(c.ChannelAllow) != want {
			t.Errorf("%q: %v", in, err)
		}
	}
	for _, in := range []string{"printer", "printer:443", ":443", "443", "192.0.2.7:", "192.0.2.7:0", "192.0.2.7:65536", "192.0.2.7:-1", "[192.0.2.7]:443",
		"[2001:db8::7:443", "2001:db8::7]:443", "[2001:db8::7]", "192.0.2.0/33", "::ffff:192.0.2.7", "fe80::1%eth0", "192.0.2.7 192.0.2.8"} {
		if _, err := load(in); err == nil || !strings.Contains(err.Error(), "AKTENFUCHS_CHANNEL_ALLOW") {
			t.Errorf("%q: %v", in, err)
		}
	}
}

// Back to passwords, with the groups still set: they must not end the access of
// everybody who can no longer sign in at the service.
func TestNoGroupsWithoutASignOnService(t *testing.T) {
	t.Parallel()
	m := valid()
	for _, name := range []string{"ALLOWED", "ADMIN", "APPROVED", "AI"} {
		m["AKTENFUCHS_OIDC_"+name+"_GROUP"] = "family"
	}
	m["AKTENFUCHS_OIDC_GROUP_MAP"] = `{"family":{"tenant":"x","role":"viewer"}}`
	groups := func() string {
		c, err := config.Load(env(m))
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprint(c.OIDCAllowedGroup, c.OIDCAdminGroup, c.OIDCApprovedGroup, c.OIDCAIGroup, len(c.OIDCGroupMap))
	}
	if got := groups(); got != "0" {
		t.Errorf("groups without a service: %s", got)
	}
	m["AKTENFUCHS_OIDC_ISSUER"], m["AKTENFUCHS_OIDC_CLIENT_ID"] = "https://login.example.org", "aktenfuchs"
	if got := groups(); got != "familyfamilyfamilyfamily1" {
		t.Errorf("groups with a service: %s", got)
	}
}

func TestModelsAndEffort(t *testing.T) {
	t.Parallel()
	const flash, qwen = "zai-org/GLM-5.3-Flash", "Qwen/Qwen4-35B-A3B"
	for name, c := range map[string]struct {
		set                  map[string]string
		sort, effort, refuse string
	}{
		"nothing set":            {nil, flash, "low", ""},
		"sort follows extract":   {map[string]string{"MODEL_EXTRACT": qwen, "MODEL_EXTRACT_EFFORT": "none"}, qwen, "none", ""},
		"another model for sort": {map[string]string{"MODEL_EXTRACT_EFFORT": "max", "MODEL_SORT": qwen}, qwen, "none", ""},
		"Qwen does not think":    {map[string]string{"MODEL_EXTRACT": qwen}, qwen, "none", ""},
		"unknown to the model":   {map[string]string{"MODEL_SORT": qwen, "MODEL_SORT_EFFORT": "medium"}, "", "", "MODEL_SORT_EFFORT"},
		"a typing mistake":       {map[string]string{"MODEL_CHAT_EFFORT": "lwo"}, "", "", "MODEL_CHAT_EFFORT"},
	} {
		m := valid()
		for k, v := range c.set {
			m["AKTENFUCHS_"+k] = v
		}
		got, err := config.Load(env(m))
		switch {
		case c.refuse != "":
			if err == nil || !strings.Contains(err.Error(), c.refuse) {
				t.Errorf("%s: %v", name, err)
			}
		case err != nil:
			t.Errorf("%s: %v", name, err)
		case got.ModelSort != c.sort || got.EffortSort != c.effort:
			t.Errorf("%s: %s %s", name, got.ModelSort, got.EffortSort)
		}
	}
}

func TestMailServer(t *testing.T) {
	t.Parallel()
	for in, good := range map[string]bool{"": true, "mail.example.org": true, "mail.example.org:8443": true, "https://mail.example.org": false, "mail.example.org/x": false, "a@mail.example.org": false} {
		m := valid()
		m["AKTENFUCHS_MAIL_SERVER"] = in
		c, err := config.Load(env(m))
		if (err == nil) != good || good && (c.MailServer != in || c.MailServerName != in) {
			t.Errorf("%q: %v", in, err)
		}
	}
}
