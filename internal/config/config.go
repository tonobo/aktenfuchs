// Package config reads the settings from environment variables. All of them
// start with AKTENFUCHS_. For every variable X, X_FILE may name a file with the
// value instead, for mounted secrets.
package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const prefix = "AKTENFUCHS_"

// Values of Config.OCRProvider.
const (
	OCRMistral   = "mistral"
	OCRTesseract = "tesseract"
)

// Config holds all settings. The comment names the variable without prefix.
type Config struct {
	DatabaseURL        string // DATABASE_URL, the application login
	MigrateDatabaseURL string // MIGRATE_DATABASE_URL, the owner; default DATABASE_URL
	DatabaseMaxConns   int    // DATABASE_MAX_CONNS, default 10
	Listen             string // LISTEN, default :8080
	MetricsListen      string // METRICS_LISTEN, default :9090, "off" disables it
	MetricsUsers       int    // METRICS_USERS, people with metrics of their own, default 20
	BaseURL            string // BASE_URL, public address without trailing slash
	SecretKey          []byte // SECRET_KEY, base64 of 32 random bytes
	LogLevel           string // LOG_LEVEL: debug, info, warn, error
	LogFormat          string // LOG_FORMAT: json, text

	// TrustedProxies is how many reverse proxies in front append to
	// X-Forwarded-For. TRUSTED_PROXIES, default 0: use the peer address.
	TrustedProxies int
	SessionTTL     time.Duration // SESSION_TTL, default 720h, renewed while in use
	// SessionMax (SESSION_MAX) ends a session however much it is used. The
	// default is 2160h, with OIDC 168h: only a new login asks the issuer again.
	SessionMax time.Duration
	Demo       bool // DEMO, shown by /auth/config
	// MCPOAuth (MCP_OAUTH, default true) lets people connect apps with /mcp by
	// signing in. Without it only tokens made by hand work there.
	MCPOAuth bool

	LocalLogin    bool   // LOCAL_LOGIN, default true if OIDC is not configured
	AdminEmail    string // ADMIN_EMAIL and ADMIN_PASSWORD create the first admin
	AdminPassword string

	OIDCIssuer       string // OIDC_ISSUER
	OIDCClientID     string // OIDC_CLIENT_ID
	OIDCClientSecret string // OIDC_CLIENT_SECRET, empty for a public client
	OIDCScopes       []string
	OIDCGroupsClaim  string // OIDC_GROUPS_CLAIM, default groups
	OIDCAllowedGroup string // OIDC_ALLOWED_GROUP, empty: everybody the issuer lets in
	OIDCAdminGroup   string // OIDC_ADMIN_GROUP makes instance admins

	// Each of these decides at every login, like the admin group. Empty: the
	// admins decide in the app.
	OIDCApprovedGroup string // OIDC_APPROVED_GROUP, members need no approval
	OIDCAIGroup       string // OIDC_AI_GROUP, members may use AI at the cost of the installation
	// OIDCGroupsTTL (OIDC_GROUPS_TTL) is how long what these two give counts
	// after a login, default 720h.
	OIDCGroupsTTL time.Duration

	// OIDCTrustEmail (OIDC_TRUST_EMAIL) accepts addresses the issuer does not
	// call verified. Only for issuers where people cannot choose their address.
	OIDCTrustEmail bool
	// OIDCGroupMap invites members of a group: OIDC_GROUP_MAP is JSON,
	// {"group":{"tenant":"<id>","role":"viewer"}}.
	OIDCGroupMap map[string]GroupTarget

	HetznerURL    string // HETZNER_URL
	HetznerAPIKey string // HETZNER_API_KEY, empty: no AI
	ModelChat     string // MODEL_CHAT
	ModelExtract  string // MODEL_EXTRACT
	ModelSort     string // MODEL_SORT, for quick questions with a short answer; default: MODEL_EXTRACT
	// How much the models think: MODEL_CHAT_EFFORT, MODEL_EXTRACT_EFFORT and MODEL_SORT_EFFORT.
	EffortChat, EffortExtract, EffortSort string
	ModelEmbed                            string // MODEL_EMBED, must give 1024 dimensions
	AIRequestsMin                         int    // AI_REQUESTS_PER_MINUTE per provider, default 100
	// EURPerUSD (EUR_PER_USD, default 0.9) turns prices in dollars into euros
	// for the caps and the overview. An estimate.
	EURPerUSD float64
	// AIPrices adds or replaces prices of models. AI_PRICES is JSON,
	// {"<model>":{"in":0.63,"cached":0.158,"out":2.52,"page":0}}, in the currency
	// of the provider for a million tokens or 1000 pages.
	AIPrices map[string]AIPrice

	OCRProvider   string // OCR_PROVIDER: mistral or tesseract, default tesseract
	MistralURL    string // MISTRAL_URL
	MistralAPIKey string // MISTRAL_API_KEY
	ModelOCR      string // MODEL_OCR
	TesseractLang string // TESSERACT_LANG, default: what is installed of deu+eng

	GotenbergURL string // GOTENBERG_URL, empty: no Office preview

	SMTPListen      string // SMTP_LISTEN, e.g. :2525; empty: no SMTP receiver
	SMTPTLSListen   string // SMTP_TLS_LISTEN, implicit TLS
	SMTPDomain      string // SMTP_DOMAIN, name in the greeting
	SMTPTLSCertFile string // SMTP_TLS_CERT and SMTP_TLS_KEY, paths
	SMTPTLSKeyFile  string
	// SMTPInsecureAuth (SMTP_INSECURE_AUTH) allows logins without TLS, for old
	// printers in a trusted network.
	SMTPInsecureAuth bool
	// SMTPPublic (SMTP_PUBLIC) is what people type into the printer, as
	// security://host:port with tls, starttls or none, for example
	// starttls://scan.example.org:587. Empty: not known.
	SMTPPublic string

	WatchRoot  string // WATCH_ROOT, watch folders must lie below it
	ExportDir  string // EXPORT_DIR, where export volumes are written
	TempDir    string // TEMP_DIR, default the system's
	MaxUpload  int64  // MAX_UPLOAD_MB, default 100
	JobWorkers int    // JOB_WORKERS, default 4

	// AllowPrivateHooks lets webhooks, Firefly and push reach private addresses.
	AllowPrivateHooks bool // ALLOW_PRIVATE_HOOKS
	// OutboundDeny are networks that no address entered by a user may lead to,
	// whatever else is allowed.
	OutboundDeny []netip.Prefix // OUTBOUND_DENY
	// ChannelAllow are devices and servers in our own network that the channels
	// of everybody may reach. OutboundDeny wins, except over a Single one.
	ChannelAllow []Endpoint // CHANNEL_ALLOW
	VAPIDSubject string     // VAPID_SUBJECT, contact for push services, mailto: or https:

	// Google and Microsoft let people sign in to their mailboxes. Each needs both
	// values; without them the way is closed.
	Google    OAuthClient // GOOGLE_CLIENT_ID, GOOGLE_CLIENT_SECRET
	Microsoft OAuthClient // MICROSOFT_CLIENT_ID, MICROSOFT_CLIENT_SECRET
	// MailServer is the mail server of the people here, a name with or without a
	// port. They sign in to it with one tap, under MailServerName.
	MailServer     string // MAIL_SERVER
	MailServerName string // MAIL_SERVER_NAME, default its host
}

// OAuthClient is how this instance is registered at a provider.
type OAuthClient struct {
	ID     string
	Secret string
	// ForTests replaces the provider. No variable sets it: where people sign in
	// and where their tokens go is fixed in the code.
	ForTests *OAuthStandIn
}

// OAuthStandIn is a provider on this machine, for tests.
type OAuthStandIn struct {
	AuthURL  string
	TokenURL string
	Host     string // of the mail server
	Port     int
	Pin      string // its certificate
}

// ReceivesMail reports whether mail can arrive at addresses of this instance.
// The process that asks need not be the one that listens: SMTP_PUBLIC tells it
// that another one does.
func (c *Config) ReceivesMail() bool {
	return c.SMTPListen != "" || c.SMTPTLSListen != "" || c.SMTPPublic != ""
}

// Configured reports whether people can sign in.
func (c OAuthClient) Configured() bool { return c.ID != "" && c.Secret != "" }

// Endpoint is a network and one of its ports.
type Endpoint struct {
	Net  netip.Prefix
	Port uint16 // 0: all
}

// Contains reports whether ap is part of e.
func (e Endpoint) Contains(ap netip.AddrPort) bool {
	return e.Net.Contains(ap.Addr().Unmap()) && (e.Port == 0 || e.Port == ap.Port())
}

// Single reports whether e is one port of one address, which nobody lists by
// accident.
func (e Endpoint) Single() bool { return e.Net.IsSingleIP() && e.Port != 0 }

// AIPrice is what a model costs: a million tokens or 1000 pages.
type AIPrice struct {
	In     float64 `json:"in"`
	Cached float64 `json:"cached"`
	Out    float64 `json:"out"`
	Page   float64 `json:"page"`
}

// GroupTarget is where members of an OIDC group are invited.
type GroupTarget struct {
	Tenant string `json:"tenant"`
	Role   string `json:"role"`
}

type reader struct {
	getenv func(string) string
	errs   []error
}

// Load reads the environment. getenv is os.Getenv outside tests.
func Load(getenv func(string) string) (*Config, error) {
	r := &reader{getenv: getenv}
	c := &Config{
		DatabaseURL:      r.str("DATABASE_URL", ""),
		DatabaseMaxConns: r.int("DATABASE_MAX_CONNS", 10),
		Listen:           r.str("LISTEN", ":8080"),
		MetricsListen:    r.str("METRICS_LISTEN", ":9090"),
		MetricsUsers:     r.int("METRICS_USERS", 20),
		BaseURL:          strings.TrimRight(r.str("BASE_URL", "http://localhost:8080"), "/"),
		LogLevel:         r.str("LOG_LEVEL", "info"),
		LogFormat:        r.str("LOG_FORMAT", "json"),
		TrustedProxies:   r.int("TRUSTED_PROXIES", 0),
		SessionTTL:       r.duration("SESSION_TTL", 30*24*time.Hour),
		Demo:             r.bool("DEMO", false),
		MCPOAuth:         r.bool("MCP_OAUTH", true),
		AdminEmail:       strings.ToLower(r.str("ADMIN_EMAIL", "")),
		AdminPassword:    r.str("ADMIN_PASSWORD", ""),
		OIDCIssuer:       r.str("OIDC_ISSUER", ""),
		OIDCClientID:     r.str("OIDC_CLIENT_ID", ""),
		OIDCClientSecret: r.str("OIDC_CLIENT_SECRET", ""),
		OIDCScopes:       strings.Fields(r.str("OIDC_SCOPES", "openid profile email")),
		OIDCGroupsClaim:  r.str("OIDC_GROUPS_CLAIM", "groups"),
		OIDCAllowedGroup: r.str("OIDC_ALLOWED_GROUP", ""),
		OIDCAdminGroup:   r.str("OIDC_ADMIN_GROUP", ""),
		OIDCTrustEmail:   r.bool("OIDC_TRUST_EMAIL", false),
		HetznerURL:       strings.TrimRight(r.str("HETZNER_URL", "https://inference.hetzner.com/v1"), "/"),
		HetznerAPIKey:    r.str("HETZNER_API_KEY", ""),
		ModelChat:        r.str("MODEL_CHAT", "zai-org/GLM-5.3"),
		ModelExtract:     r.str("MODEL_EXTRACT", "zai-org/GLM-5.3-Flash"),
		ModelEmbed:       r.str("MODEL_EMBED", "BAAI/bge-m3"),
		AIRequestsMin:    r.int("AI_REQUESTS_PER_MINUTE", 100),
		EURPerUSD:        r.rate("EUR_PER_USD", 0.9),
		OCRProvider:      r.str("OCR_PROVIDER", OCRTesseract),
		MistralURL:       strings.TrimRight(r.str("MISTRAL_URL", "https://api.mistral.ai/v1"), "/"),
		MistralAPIKey:    r.str("MISTRAL_API_KEY", ""),
		ModelOCR:         r.str("MODEL_OCR", "mistral-ocr-latest"),
		TesseractLang:    r.str("TESSERACT_LANG", ""),
		GotenbergURL:     strings.TrimRight(r.str("GOTENBERG_URL", ""), "/"),
		SMTPListen:       r.str("SMTP_LISTEN", ""),
		SMTPTLSListen:    r.str("SMTP_TLS_LISTEN", ""),
		SMTPDomain:       r.str("SMTP_DOMAIN", "localhost"),
		SMTPTLSCertFile:  r.str("SMTP_TLS_CERT", ""),
		SMTPTLSKeyFile:   r.str("SMTP_TLS_KEY", ""),
		SMTPInsecureAuth: r.bool("SMTP_INSECURE_AUTH", false),
		SMTPPublic:       r.str("SMTP_PUBLIC", ""),
		WatchRoot:        r.str("WATCH_ROOT", ""),
		ExportDir:        r.str("EXPORT_DIR", ""),
		TempDir:          r.str("TEMP_DIR", os.TempDir()),
		MaxUpload:        int64(r.int("MAX_UPLOAD_MB", 100)) << 20,
		JobWorkers:       r.int("JOB_WORKERS", 4),

		AllowPrivateHooks: r.bool("ALLOW_PRIVATE_HOOKS", false),
		OutboundDeny:      r.networks("OUTBOUND_DENY"),
		ChannelAllow:      r.endpoints("CHANNEL_ALLOW"),
		VAPIDSubject:      r.str("VAPID_SUBJECT", ""),
		Google:            OAuthClient{ID: r.str("GOOGLE_CLIENT_ID", ""), Secret: r.str("GOOGLE_CLIENT_SECRET", "")},
		Microsoft:         OAuthClient{ID: r.str("MICROSOFT_CLIENT_ID", ""), Secret: r.str("MICROSOFT_CLIENT_SECRET", "")},
	}
	c.MailServer = r.str("MAIL_SERVER", "")
	c.MailServerName = r.str("MAIL_SERVER_NAME", c.MailServer)
	c.MigrateDatabaseURL = r.str("MIGRATE_DATABASE_URL", c.DatabaseURL)
	c.LocalLogin = r.bool("LOCAL_LOGIN", c.OIDCIssuer == "")
	c.OIDCApprovedGroup, c.OIDCAIGroup = r.str("OIDC_APPROVED_GROUP", ""), r.str("OIDC_AI_GROUP", "")
	c.OIDCGroupsTTL = r.duration("OIDC_GROUPS_TTL", 30*24*time.Hour)
	sessionMax := 90 * 24 * time.Hour
	if c.OIDCIssuer != "" {
		sessionMax = 7 * 24 * time.Hour
	}
	c.SessionMax = r.duration("SESSION_MAX", sessionMax)
	if c.VAPIDSubject == "" {
		c.VAPIDSubject = c.BaseURL
	}
	if s := r.str("OIDC_GROUP_MAP", ""); s != "" {
		if err := json.Unmarshal([]byte(s), &c.OIDCGroupMap); err != nil {
			r.fail("OIDC_GROUP_MAP", err)
		}
	}
	if c.OIDCIssuer == "" {
		// Without the service there are no groups. Whoever goes back to passwords
		// and leaves these set would lock out everybody who can no longer sign in there.
		c.OIDCAllowedGroup, c.OIDCAdminGroup, c.OIDCApprovedGroup, c.OIDCAIGroup, c.OIDCGroupMap = "", "", "", "", nil
	}
	if s := r.str("AI_PRICES", ""); s != "" {
		err := json.Unmarshal([]byte(s), &c.AIPrices)
		for _, p := range c.AIPrices {
			if min(p.In, p.Cached, p.Out, p.Page) < 0 || max(p.In, p.Cached, p.Out, p.Page) > 1e6 {
				err = errors.New("has a price that cannot be right")
			}
		}
		if err != nil {
			r.fail("AI_PRICES", err)
		}
	}
	// Another model may not know the effort of MODEL_EXTRACT.
	c.EffortChat = r.str("MODEL_CHAT_EFFORT", leastEffort(c.ModelChat))
	c.EffortExtract = r.str("MODEL_EXTRACT_EFFORT", leastEffort(c.ModelExtract))
	c.ModelSort = r.str("MODEL_SORT", c.ModelExtract)
	c.EffortSort = c.EffortExtract
	if c.ModelSort != c.ModelExtract {
		c.EffortSort = leastEffort(c.ModelSort)
	}
	c.EffortSort = r.str("MODEL_SORT_EFFORT", c.EffortSort)
	for _, m := range [][3]string{{"MODEL_CHAT_EFFORT", c.ModelChat, c.EffortChat}, {"MODEL_EXTRACT_EFFORT", c.ModelExtract, c.EffortExtract}, {"MODEL_SORT_EFFORT", c.ModelSort, c.EffortSort}} {
		if known := efforts(m[1]); !slices.Contains(known, m[2]) {
			r.fail(m[0], fmt.Errorf("must be one of %s for %s", strings.Join(known, ", "), m[1]))
		}
	}
	if s := r.str("SECRET_KEY", ""); s != "" {
		key, err := base64.StdEncoding.DecodeString(s)
		if err != nil || len(key) != 32 {
			r.fail("SECRET_KEY", errors.New("must be the base64 of 32 bytes, e.g. from: openssl rand -base64 32"))
		}
		c.SecretKey = key
	} else {
		r.fail("SECRET_KEY", errors.New("is required"))
	}
	if c.DatabaseURL == "" {
		r.fail("DATABASE_URL", errors.New("is required"))
	}
	if u, err := url.Parse(c.BaseURL); err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		r.fail("BASE_URL", errors.New("must be an http or https URL"))
	}
	if !slices.Contains([]string{OCRMistral, OCRTesseract}, c.OCRProvider) {
		r.fail("OCR_PROVIDER", errors.New("must be mistral or tesseract"))
	}
	if c.OCRProvider == OCRMistral && c.MistralAPIKey == "" {
		r.fail("MISTRAL_API_KEY", errors.New("is required for OCR_PROVIDER=mistral"))
	}
	if c.OIDCIssuer != "" && c.OIDCClientID == "" {
		r.fail("OIDC_CLIENT_ID", errors.New("is required with OIDC_ISSUER"))
	}
	if u, err := url.Parse("https://" + c.MailServer); c.MailServer != "" && (err != nil || u.Host != c.MailServer || u.Hostname() == "") {
		r.fail("MAIL_SERVER", errors.New("must be a host such as mail.example.org, without https://"))
	}
	for name, client := range map[string]OAuthClient{"GOOGLE": c.Google, "MICROSOFT": c.Microsoft} {
		if (client.ID == "") != (client.Secret == "") {
			r.fail(name+"_CLIENT_ID", errors.New("and _CLIENT_SECRET belong together"))
		}
	}
	return c, errors.Join(r.errs...)
}

// MaxMail is the size of a mail whose attachment has the largest size allowed:
// base64 with line breaks needs 78 bytes for 57.
func (c *Config) MaxMail() int64 { return c.MaxUpload/57*78 + 1<<20 }

// Secure reports whether users reach the application over https.
func (c *Config) Secure() bool { return strings.HasPrefix(c.BaseURL, "https://") }

func (r *reader) fail(name string, err error) {
	r.errs = append(r.errs, fmt.Errorf("%s%s %w", prefix, name, err))
}

func (r *reader) str(name, def string) string {
	if v := r.getenv(prefix + name); v != "" {
		return v
	}
	if file := r.getenv(prefix + name + "_FILE"); file != "" {
		b, err := os.ReadFile(file)
		if err != nil {
			r.fail(name+"_FILE", err)
			return def
		}
		return strings.TrimSpace(string(b))
	}
	return def
}

func (r *reader) int(name string, def int) int {
	s := r.str(name, "")
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 0 {
		r.fail(name, errors.New("must be a number"))
	}
	return n
}

// rate reads a positive number.
func (r *reader) rate(name string, def float64) float64 {
	s := r.str(name, "")
	if s == "" {
		return def
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || !(f > 0) || f > 1000 {
		r.fail(name, errors.New("must be a number above 0 such as 0.9"))
	}
	return f
}

func (r *reader) bool(name string, def bool) bool {
	s := r.str(name, "")
	if s == "" {
		return def
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		r.fail(name, errors.New("must be true or false"))
	}
	return b
}

// networks reads a comma-separated list of CIDRs and single addresses.
func (r *reader) networks(name string) (list []netip.Prefix) {
	for s := range strings.SplitSeq(r.str(name, ""), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		p, ok := network(s)
		if !ok {
			r.fail(name, fmt.Errorf("%q is not a network such as 192.0.2.0/24 or 2001:db8::/32", s))
			continue
		}
		list = append(list, p)
	}
	return list
}

// network reads a CIDR or a single address.
func network(s string) (netip.Prefix, bool) {
	p, err := netip.ParsePrefix(s)
	if ip, aerr := netip.ParseAddr(s); aerr == nil && ip.Zone() == "" {
		p, err = netip.PrefixFrom(ip, ip.BitLen()), nil
	}
	return p.Masked(), err == nil && !p.Addr().Is4In6()
}

func (r *reader) endpoints(name string) (list []Endpoint) {
	for s := range strings.SplitSeq(r.str(name, ""), ",") {
		if s = strings.TrimSpace(s); s == "" {
			continue
		}
		p, ok := network(s)
		var port uint64
		if !ok { // with a port, IPv6 in brackets
			i := strings.LastIndexByte(s, ':')
			var err error
			port, err = strconv.ParseUint(s[i+1:], 10, 16)
			host := s[:max(i, 0)]
			inner, open := strings.CutPrefix(host, "[")
			inner, closed := strings.CutSuffix(inner, "]")
			p, ok = network(inner)
			ok = ok && err == nil && port > 0 && open == closed && open == p.Addr().Is6()
		}
		if !ok {
			r.fail(name, fmt.Errorf("%q is not an address such as 192.0.2.7, 192.0.2.7:443, 192.0.2.0/24 or [2001:db8::7]:443", s))
			continue
		}
		list = append(list, Endpoint{Net: p, Port: uint16(port)})
	}
	return list
}

func (r *reader) duration(name string, def time.Duration) time.Duration {
	s := r.str(name, "")
	if s == "" {
		return def
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		r.fail(name, errors.New("must be a duration such as 720h"))
	}
	return d
}

const (
	effortLow  = "low"
	effortNone = "none"
)

// leastEffort is the level at which a model thinks least. Without one GLM thinks
// at the level max and Qwen a little, which counts as output. At GLM "none"
// means the same as nothing; "low" is known to all chat models at Hetzner.
func leastEffort(name string) string {
	if isQwen(name) {
		return effortNone
	}
	return effortLow
}

func isQwen(name string) bool { return strings.HasPrefix(strings.ToLower(name), "qwen/") }

// efforts returns what a model accepts as reasoning_effort. A wrong one would
// make every request fail, so it has to be noticed at the start.
func efforts(name string) []string {
	if isQwen(name) {
		return []string{effortNone, effortLow, "high", "xhigh"}
	}
	return []string{effortNone, "minimal", effortLow, "medium", "high", "xhigh", "max"}
}
