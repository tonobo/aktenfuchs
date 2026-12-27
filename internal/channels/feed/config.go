package feed

import (
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net"
	"net/mail"
	"net/netip"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"aktenfuchs/internal/config"
	"aktenfuchs/internal/model"
)

const (
	// DefaultKeyword marks fetched mails in the mailbox.
	DefaultKeyword = "aktenfuchs"
	defaultFolder  = "INBOX"
	// AllFolders stands for all folders of a mailbox but drafts, sent mails, junk and trash.
	AllFolders       = "*"
	defaultIMAPPort  = 993
	defaultSinceDays = 30

	maxValue   = 500
	maxSenders = 200
	maxFolders = 200

	// Reasons for wrong fields.
	required = "required"
	invalid  = "invalid"
	unknown  = "unknown"
)

var (
	keywordPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)
	hostPattern    = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)

	// The keys a client may write, by kind. The password is not among them.
	configKeys = map[model.ChannelKind][]string{
		model.ChannelSMTP:  {"address", "allowedSenders"},
		model.ChannelIMAP:  {"host", "port", "username", "folder", "keyword", "moveTo", "sinceDays", "choose", "certSha256", "allowLocal"},
		model.ChannelJMAP:  {"url", "username", "folder", "folders", "keyword", "moveTo", "sinceDays", "choose", "certSha256", "allowLocal"},
		model.ChannelWatch: {"path"},
		model.ChannelESCL:  {"url", "certSha256", "allowLocal"},
	}
	// Filled in by the server and ignored when they come back.
	readOnlyKeys = []string{"hasPassword", "smtpHost", "smtpPort", "smtpSecurity", "auth", "accountId", "provider"}
)

// Config holds the settings of all kinds; each uses its own part.
type Config struct {
	Address        string   `json:"address,omitempty"` // stored in its own column
	AllowedSenders []string `json:"allowedSenders,omitempty"`

	Host     string `json:"host,omitempty"`
	Port     int    `json:"port,omitzero"`
	URL      string `json:"url,omitempty"`
	Username string `json:"username,omitempty"`
	// Auth names who signs the user in, package signin; empty: a password. Only
	// the server sets it, together with Host and Port.
	Auth string `json:"auth,omitempty"`
	// AccountID is the mailbox at a JMAP server; empty: the main one of the user.
	// Only the server sets it.
	AccountID string `json:"accountId,omitempty"`
	Folder    string `json:"folder,omitempty"`
	// Folders are several folders of a JMAP mailbox with Choose, instead of Folder.
	Folders []string `json:"folders,omitempty"`
	Keyword string   `json:"keyword,omitempty"` // set on fetched mails
	MoveTo  string   `json:"moveTo,omitempty"`  // folder for fetched mails, instead of the keyword
	// SinceDays is how old mails may be that are there at the start; 0 takes
	// all. Later ones are always taken.
	SinceDays *int `json:"sinceDays,omitempty"`
	// Choose makes a list of the mailbox, of which a person chooses. Without
	// it every mail is taken. Then no keyword means that nothing is marked.
	Choose bool `json:"choose,omitzero"`

	Path string `json:"path,omitempty"` // below WATCH_ROOT

	// CertSHA256 accepts exactly this certificate, for devices that signed
	// theirs themselves.
	CertSHA256 string `json:"certSha256,omitempty"`
	// AllowLocal is for a device or server in our own network, see Dialer. Only
	// an instance admin may set it, for one address.
	AllowLocal bool `json:"allowLocal,omitzero"`

	deny  []netip.Prefix    // OUTBOUND_DENY
	allow []config.Endpoint // CHANNEL_ALLOW
}

// ParseConfig checks what a client sent. The second result names wrong fields.
func ParseConfig(kind model.ChannelKind, in map[string]any) (c Config, wrong map[string]string) {
	wrong = map[string]string{}
	for k, v := range in {
		if slices.Contains(readOnlyKeys, k) || k == "password" || (k == "username" || k == "generatePassword") && kind == model.ChannelSMTP || v == nil {
			continue
		}
		if !slices.Contains(configKeys[kind], k) {
			wrong[k] = unknown
			continue
		}
		if s, ok := v.(string); ok && (len(s) > maxValue || Clean(s) != s) {
			wrong[k] = invalid
			continue
		}
		// One at a time, to name the wrong one.
		if b, err := json.Marshal(map[string]any{k: v}); err != nil || json.Unmarshal(b, &c) != nil {
			wrong[k] = invalid
		}
	}
	if len(wrong) == 0 {
		c.normalize(kind, wrong)
	}
	return c, wrong
}

func (c *Config) normalize(kind model.ChannelKind, wrong map[string]string) {
	check := func(field, value string, ok bool) {
		if value == "" {
			wrong[field] = required
		} else if !ok {
			wrong[field] = invalid
		}
	}
	for _, s := range []*string{&c.Address, &c.Host, &c.URL, &c.Username, &c.Folder, &c.MoveTo, &c.Path, &c.Keyword} {
		*s = strings.TrimSpace(*s)
	}
	c.Address, c.Host = strings.ToLower(c.Address), strings.ToLower(c.Host)

	switch kind {
	case model.ChannelSMTP:
		check("address", c.Address, isAddress(c.Address))
		c.normalizeSenders(wrong)
	case model.ChannelIMAP:
		_, err := netip.ParseAddr(c.Host)
		check("host", c.Host, err == nil || hostPattern.MatchString(c.Host))
		if c.Port == 0 {
			c.Port = defaultIMAPPort
		}
		if c.Port < 0 || c.Port > 65535 {
			wrong["port"] = invalid
		}
		c.normalizeMailbox(wrong)
		if c.Folder == AllFolders { // each folder would need a state of its own
			wrong["folder"] = invalid
		}
	case model.ChannelJMAP:
		// The password goes over this connection, so http is only for a server that
		// an instance admin has allowed.
		check("url", c.URL, isURL(c.URL) && (c.AllowLocal || strings.HasPrefix(c.URL, "https:")))
		c.normalizeFolders(wrong)
		c.normalizeMailbox(wrong)
		if c.Folder == AllFolders && (!c.Choose || c.MoveTo != "") {
			wrong["folder"] = invalid
		}
	case model.ChannelWatch:
		p := path.Clean(strings.ReplaceAll(c.Path, `\`, "/"))
		check("path", c.Path, p != "." && fs.ValidPath(p))
		c.Path = p
	case model.ChannelESCL:
		check("url", c.URL, isURL(c.URL))
	}
	if c.CertSHA256 != "" {
		pin := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(c.CertSHA256))
		if b, err := hex.DecodeString(pin); err != nil || len(b) != 32 {
			wrong["certSha256"] = invalid
		}
		c.CertSHA256 = pin
	}
}

func (c *Config) normalizeSenders(wrong map[string]string) {
	var senders []string
	for _, s := range c.AllowedSenders {
		s = strings.ToLower(strings.TrimSpace(s))
		domain, wild := strings.CutPrefix(s, "*@")
		if wild && !hostPattern.MatchString(domain) || !wild && !isAddress(s) {
			wrong["allowedSenders"] = invalid
		}
		if !slices.Contains(senders, s) {
			senders = append(senders, s)
		}
	}
	if len(senders) > maxSenders {
		wrong["allowedSenders"] = invalid
	}
	c.AllowedSenders = senders
}

// normalizeFolders leaves Folders only if there are several.
func (c *Config) normalizeFolders(wrong map[string]string) {
	var folders []string
	for _, f := range c.Folders {
		f = strings.TrimSpace(f)
		if f == "" || len(f) > maxValue || Clean(f) != f {
			wrong["folders"] = invalid
		}
		if !slices.ContainsFunc(folders, func(x string) bool { return strings.EqualFold(x, f) }) {
			folders = append(folders, f)
		}
	}
	switch len(folders) {
	case 0:
		c.Folders = nil
	case 1:
		c.Folder, c.Folders = folders[0], nil
	default:
		if len(folders) > maxFolders || slices.Contains(folders, AllFolders) || !c.Choose || c.MoveTo != "" {
			wrong["folders"] = invalid
		}
		c.Folder, c.Folders = "", folders
	}
}

func (c *Config) normalizeMailbox(wrong map[string]string) {
	if c.Username == "" {
		wrong["username"] = required
	}
	if c.Folder == "" && len(c.Folders) == 0 {
		c.Folder = defaultFolder
	}
	if c.Keyword == "" && !c.Choose {
		c.Keyword = DefaultKeyword
	}
	if c.Keyword != "" && !keywordPattern.MatchString(c.Keyword) {
		wrong["keyword"] = invalid
	}
	if c.MoveTo != "" && strings.EqualFold(c.MoveTo, c.Folder) {
		wrong["moveTo"] = invalid
	}
	if c.SinceDays == nil {
		days := defaultSinceDays
		c.SinceDays = &days
	}
	if *c.SinceDays < 0 || *c.SinceDays > 36500 {
		wrong["sinceDays"] = invalid
	}
}

// SameAddress reports whether c leads to the same place as old. AllowLocal is
// for one address only.
func (c Config) SameAddress(old Config) bool {
	return c.Host == old.Host && c.Port == old.Port && c.URL == old.URL
}

// SameServer reports whether a password typed for old may go to c. Otherwise a
// stored password could be sent to a server of somebody's choice.
func (c Config) SameServer(old Config) bool {
	return c.SameAddress(old) && c.CertSHA256 == old.CertSHA256
}

// Allows reports whether mails from this sender are welcome. Without a list
// everybody is.
func (c Config) Allows(sender string) bool {
	if len(c.AllowedSenders) == 0 {
		return true
	}
	sender = strings.ToLower(sender)
	_, domain, _ := strings.Cut(sender, "@")
	return slices.Contains(c.AllowedSenders, sender) || domain != "" && slices.Contains(c.AllowedSenders, "*@"+domain)
}

// HostPort is the address of an IMAP server.
func (c Config) HostPort() string { return net.JoinHostPort(c.Host, strconv.Itoa(c.Port)) }

func isAddress(s string) bool {
	a, err := mail.ParseAddress(s)
	if err != nil || a.Address != s || strings.ContainsAny(s, " \"<>") {
		return false
	}
	_, domain, _ := strings.Cut(s, "@")
	return hostPattern.MatchString(domain)
}

func isURL(s string) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Hostname() != "" && u.User == nil && u.Fragment == "" && u.RawQuery == ""
}
