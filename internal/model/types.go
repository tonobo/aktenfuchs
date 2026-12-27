package model

import (
	"encoding/json"
	"fmt"
	"time"
)

// Values of the enumerations in docs/api.md.
const (
	RoleViewer Role = "viewer"
	RoleEditor Role = "editor"
	RoleAdmin  Role = "admin"

	AIStandard AIPolicy = "standard"
	AINone     AIPolicy = "none"

	TenantPerson   TenantKind = "person"
	TenantBusiness TenantKind = "business"
	TenantVirtual  TenantKind = "virtual"

	StatusProcessing DocStatus = "processing"
	StatusInbox      DocStatus = "inbox"
	StatusFiled      DocStatus = "filed"
	StatusTrashed    DocStatus = "trashed"
	StatusPart       DocStatus = "part" // behind the document that it was joined to

	FactMoney  FactType = "money"
	FactDate   FactType = "date"
	FactText   FactType = "text"
	FactNumber FactType = "number"
	FactIBAN   FactType = "iban"

	FactFromEInvoice FactSource = "einvoice"
	FactFromAI       FactSource = "ai"
	FactFromUser     FactSource = "user"
	FactFromImport   FactSource = "import"
	FactFromLocal    FactSource = "local"

	SourceUpload      SourceKind = "upload"
	SourceShareTarget SourceKind = "share_target"
	SourceCamera      SourceKind = "camera"
	SourceMail        SourceKind = "mail"
	SourceSMTP        SourceKind = "smtp"
	SourceWatch       SourceKind = "watch"
	SourceESCL        SourceKind = "escl"
	SourceImport      SourceKind = "import"

	ChannelSMTP   ChannelKind = "smtp"
	ChannelJMAP   ChannelKind = "jmap"
	ChannelIMAP   ChannelKind = "imap"
	ChannelWatch  ChannelKind = "watch"
	ChannelESCL   ChannelKind = "escl"
	ChannelUpload ChannelKind = "upload"
	ChannelImport ChannelKind = "import"

	AutoFileOff       AutoFile = "off"
	AutoFileConfident AutoFile = "confident"
	AutoFileAlways    AutoFile = "always"

	FileOriginal  FileRole = "original"
	FileArchive   FileRole = "archive"
	FileRendered  FileRole = "rendered"
	FileThumbnail FileRole = "thumbnail"
	FilePageImage FileRole = "page_image" // internal, not in the API

	SuggestShare           SuggestionKind = "share"
	SuggestOwner           SuggestionKind = "owner"
	SuggestAutoFileSkipped SuggestionKind = "auto_file_skipped"

	LinkDocument LinkKind = "document"
	LinkURL      LinkKind = "url"
	LinkFirefly  LinkKind = "firefly"
	LinkMail     LinkKind = "mail"

	ShareOfDocument ShareSubject = "document"
	ShareOfTag      ShareSubject = "tag"
	ShareOfChannel  ShareSubject = "channel"

	PermissionRead Permission = "read"
	PermissionEdit Permission = "edit"

	DeadlineDue      DeadlineKind = "due"
	DeadlineCancelBy DeadlineKind = "cancel_by"
	DeadlineWarranty DeadlineKind = "warranty"
	DeadlineReminder DeadlineKind = "reminder"

	MatchText   MatchKind = "text"
	MatchExact  MatchKind = "exact"
	MatchVector MatchKind = "vector"

	// What the assistant may do in a chat.
	ChatRead ChatMode = "read" // only read
	ChatAsk  ChatMode = "ask"  // propose every change
	ChatEdit ChatMode = "edit" // make small changes that can be undone, propose the others
	ChatAuto ChatMode = "auto" // propose only what nothing brings back or what others get to see

	ActionOpen     ActionState = "open"
	ActionRunning  ActionState = "running"
	ActionDone     ActionState = "done"
	ActionFailed   ActionState = "failed"
	ActionRejected ActionState = "rejected"
	ActionUndoing  ActionState = "undoing"
	ActionUndone   ActionState = "undone"

	JobQueued  JobState = "queued"
	JobRunning JobState = "running"
	JobDone    JobState = "done"
	JobDead    JobState = "dead"
)

// Built-in fact keys. The type is fixed per key; see FactTypes.
const (
	FactGross            = "gross"
	FactNet              = "net"
	FactTax              = "tax"
	FactInvoiceNumber    = "invoice_number"
	FactDueDate          = "due_date"
	FactIBANKey          = "iban"
	FactContractEnd      = "contract_end"
	FactNoticePeriodDays = "notice_period_days"
	FactCancelBy         = "cancel_by"
	FactWarrantyUntil    = "warranty_until"
	FactCustomerNumber   = "customer_number"
	FactRecipient        = "recipient"   // only of a document for somebody who is not here
	FactAmountKind       = "amount_kind" // what the amount is, one of AmountKinds
)

// What an amount is. Only costs are counted as spent, and so is an amount of
// which nobody has said what it is.
const (
	AmountCost     = "cost"
	AmountFinanced = "financed" // a purchase that a loan, a lease or instalments pay for
	AmountOffer    = "offer"
	AmountLoan     = "loan"
	AmountIncome   = "income"
	AmountOther    = "other"
)

const dateLayout = "2006-01-02"

// FactTypes gives the type of each built-in fact key.
var FactTypes = map[string]FactType{
	FactGross: FactMoney, FactNet: FactMoney, FactTax: FactMoney,
	FactInvoiceNumber: FactText, FactCustomerNumber: FactText, FactRecipient: FactText,
	FactDueDate: FactDate, FactContractEnd: FactDate, FactCancelBy: FactDate, FactWarrantyUntil: FactDate,
	FactNoticePeriodDays: FactNumber, FactIBANKey: FactIBAN, FactAmountKind: FactText,
}

var AmountKinds = []string{AmountCost, AmountFinanced, AmountOffer, AmountLoan, AmountIncome, AmountOther}

// String enumerations of the API.
type (
	Role           string
	AIPolicy       string
	TenantKind     string
	DocStatus      string
	FactType       string
	FactSource     string
	SourceKind     string
	ChannelKind    string
	AutoFile       string
	FileRole       string
	SuggestionKind string
	LinkKind       string
	ShareSubject   string
	Permission     string
	DeadlineKind   string
	MatchKind      string
	ChatMode       string
	ActionState    string
	JobState       string
)

// Date is a calendar day, YYYY-MM-DD. The empty Date is SQL NULL; use *Date
// where JSON allows null.
type Date string

// ParseDate checks s.
func ParseDate(s string) (Date, error) {
	if _, err := time.Parse(dateLayout, s); err != nil {
		return "", fmt.Errorf("invalid date %q", s)
	}
	return Date(s), nil
}

// DateOf returns the day of t in t's location.
func DateOf(t time.Time) Date { return Date(t.Format(dateLayout)) }

// Time returns midnight UTC of the day, or the zero time.
func (d Date) Time() time.Time {
	t, _ := time.Parse(dateLayout, string(d))
	return t
}

// Ptr returns nil for the empty Date.
func (d Date) Ptr() *Date {
	if d == "" {
		return nil
	}
	return &d
}

// UnmarshalText validates dates from JSON and query strings. Empty is allowed.
func (d *Date) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*d = ""
		return nil
	}
	v, err := ParseDate(string(text))
	*d = v
	return err
}

// Page is the envelope of every list.
type Page[T any] struct {
	Items      []T     `json:"items"`
	NextCursor *string `json:"nextCursor"`
	Total      int     `json:"total"`
}

type Tenant struct {
	ID              ID         `json:"id"`
	Kind            TenantKind `json:"kind"`
	Name            string     `json:"name"`
	Color           string     `json:"color"`
	Role            *Role      `json:"role"`
	HasLogin        bool       `json:"hasLogin"`
	AIPolicyDefault AIPolicy   `json:"aiPolicyDefault"`
	Members         []Member   `json:"members,omitempty"`
}

type Member struct {
	UserID  ID     `json:"userId"`
	Name    string `json:"name"`
	Email   string `json:"email"`
	Role    Role   `json:"role"`
	Pending bool   `json:"pending"`
}

type User struct {
	ID               ID     `json:"id"`
	Name             string `json:"name"`
	Email            string `json:"email"`
	Locale           string `json:"locale"` // de, en
	Theme            string `json:"theme"`  // system, light, dark
	Mascot           string `json:"mascot"` // full, quiet, off
	IsAdmin          bool   `json:"isAdmin"`
	PersonalTenantID ID     `json:"personalTenantId"`
}

type Me struct {
	User        User     `json:"user"`
	Tenants     []Tenant `json:"tenants"`
	InboxCount  int      `json:"inboxCount"`
	Invitations []Tenant `json:"invitations"`
	Features    Features `json:"features"`
	// WaitingAccounts is how many people wait for approval, for instance admins.
	WaitingAccounts int `json:"waitingAccounts"`
	// SignIn is set for whom a group of the sign-on service gives something.
	SignIn *SignIn `json:"signIn"`
	// RestoredTo is set after a restore, until the person has seen it: what
	// they ended after this moment counts again.
	RestoredTo *time.Time `json:"restoredTo"`
	// RestoredOff is what of theirs is off since then: calendar, tokens,
	// webhooks, firefly.
	RestoredOff []string `json:"restoredOff"`
}

// SignIn is until when somebody has to sign in again. After that sessions,
// tokens, calendar and connected apps rest, or without Access only AI.
type SignIn struct {
	By     time.Time `json:"by"`
	Soon   bool      `json:"soon"` // or it has passed
	Access bool      `json:"access"`
}

type Features struct {
	AI             bool   `json:"ai"`
	OCR            bool   `json:"ocr"`
	Push           bool   `json:"push"`
	VAPIDPublicKey string `json:"vapidPublicKey,omitempty"`
	Scan           bool   `json:"scan"`
	Mail           bool   `json:"mail"`    // addresses of this instance receive mail
	Connect        bool   `json:"connect"` // apps can be connected with /mcp by signing in
}

type Tag struct {
	ID            ID     `json:"id"`
	TenantID      ID     `json:"tenantId"`
	Name          string `json:"name"`
	Color         string `json:"color"`
	ParentID      *ID    `json:"parentId"`
	DocumentCount *int   `json:"documentCount,omitempty"`
}

type Correspondent struct {
	ID            ID       `json:"id"`
	TenantID      ID       `json:"tenantId"`
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases"`
	EmailDomains  []string `json:"emailDomains"`
	IBANs         []string `json:"ibans"`
	DocumentCount *int     `json:"documentCount,omitempty"`
}

type Category struct {
	ID       ID      `json:"id"`
	TenantID ID      `json:"tenantId"`
	Key      *string `json:"key"` // set for built-ins, the UI translates it
	Name     string  `json:"name"`
	Color    string  `json:"color"`
}

type Fact struct {
	ID         ID         `json:"id"`
	Key        string     `json:"key"`
	Type       FactType   `json:"type"`
	Value      string     `json:"value"` // canonical: 89.90, 2025-01-31, IBAN without spaces
	Currency   string     `json:"currency,omitempty"`
	Source     FactSource `json:"source"`
	Confidence float64    `json:"confidence"`
}

type Access struct {
	Owner     bool        `json:"owner"`
	CanEdit   bool        `json:"canEdit"`
	SharedVia []SharedVia `json:"sharedVia"`
}

type SharedVia struct {
	ShareID        ID     `json:"shareId"`
	TargetTenantID ID     `json:"targetTenantId"`
	TargetName     string `json:"targetName"`
}

// CorrespondentRef has no ID when the document is only shared with the viewer.
type CorrespondentRef struct {
	ID   *ID    `json:"id"`
	Name string `json:"name"`
}

// CategoryRef is the viewer's own category, else the owner's without ID.
type CategoryRef struct {
	ID   *ID     `json:"id"`
	Name string  `json:"name"`
	Key  *string `json:"key"`
}

// Source says how a document arrived. It is stored in documents.source_kind
// and, without Kind, in documents.source.
type Source struct {
	Kind        SourceKind `json:"kind"`
	ChannelID   ID         `json:"channelId,omitempty"`
	ChannelName string     `json:"channelName,omitempty"`
	From        string     `json:"from,omitempty"`
	Subject     string     `json:"subject,omitempty"`
	MessageID   string     `json:"messageId,omitempty"`
	MailKey     string     `json:"mailKey,omitempty"` // of a mail from a list, see mailbox_mails
	Date        Date       `json:"date,omitempty"`    // when the mail was sent
}

type Processing struct {
	Step  string `json:"step"`
	Error string `json:"error,omitempty"`
}

type Document struct {
	ID                ID                `json:"id"`
	TenantID          ID                `json:"tenantId"`
	TenantName        string            `json:"tenantName"`
	Title             string            `json:"title"`
	DocDate           *Date             `json:"docDate"`
	AddedAt           time.Time         `json:"addedAt"`
	Status            DocStatus         `json:"status"`
	AIPolicy          AIPolicy          `json:"aiPolicy"`
	Lang              *string           `json:"lang"` // de, en
	PageCount         int               `json:"pageCount"`
	MIME              string            `json:"mime"`
	Size              int64             `json:"size"`
	Correspondent     *CorrespondentRef `json:"correspondent"`
	Category          *CategoryRef      `json:"category"`
	Tags              []Tag             `json:"tags"`
	SuggestedTags     []Tag             `json:"suggestedTags"`
	Facts             []Fact            `json:"facts"`
	Source            Source            `json:"source"`
	Access            Access            `json:"access"`
	Processing        *Processing       `json:"processing,omitempty"`
	HasEInvoice       bool              `json:"hasEInvoice"`
	MissingAttachment bool              `json:"missingAttachment"`
	DuplicateOf       ID                `json:"duplicateOf,omitempty"`
}

type DocumentDetail struct {
	Document
	Suggestions []Suggestion   `json:"suggestions"`
	Files       []DocumentFile `json:"files"`
	Links       []Link         `json:"links"`
	MadeOf      []Part         `json:"madeOf"`
	PartOf      *Part          `json:"partOf"`
	Duplicates  []Part         `json:"duplicates"` // the same paper once more, behind this one
	Shares      []Share        `json:"shares"`
	History     []HistoryEntry `json:"history"`
}

// Part is a document of a stack, or the stack itself.
type Part struct {
	ID        ID     `json:"id"`
	Title     string `json:"title"`
	PageCount int    `json:"pageCount"`
}

type Suggestion struct {
	Kind       SuggestionKind `json:"kind"`
	TenantID   ID             `json:"tenantId,omitempty"`
	TenantName string         `json:"tenantName,omitempty"`
	Reason     string         `json:"reason"`
}

type DocumentFile struct {
	Role     FileRole `json:"role"`
	MIME     string   `json:"mime"`
	Size     int64    `json:"size"`
	Filename string   `json:"filename"`
	Version  int      `json:"version"`
	// Protection of the original: "password", "restricted" or nothing.
	Protection Protection `json:"protection,omitempty"`
	// Own is set for a PDF that was made here and is not the original itself.
	Own bool `json:"own,omitempty"`
}

type HistoryEntry struct {
	At     time.Time      `json:"at"`
	Actor  string         `json:"actor"`
	Action string         `json:"action"`
	Detail map[string]any `json:"detail"`
}

type Handover struct {
	ID           ID        `json:"id"`
	DocumentID   ID        `json:"documentId"`
	Title        string    `json:"title"`
	FromTenantID ID        `json:"fromTenantId"`
	FromName     string    `json:"fromName"`
	ToTenantID   ID        `json:"toTenantId"`
	ToName       string    `json:"toName"`
	CreatedAt    time.Time `json:"createdAt"`
}

type Link struct {
	ID       ID       `json:"id"`
	Kind     LinkKind `json:"kind"`
	TargetID string   `json:"targetId,omitempty"` // document id, or the id in the other system
	Title    string   `json:"title"`
	URL      string   `json:"url,omitempty"`
}

type Share struct {
	ID             ID           `json:"id"`
	Subject        ShareSubject `json:"subject"`
	SubjectID      ID           `json:"subjectId"`
	SubjectName    string       `json:"subjectName"`
	OwnerTenantID  ID           `json:"ownerTenantId"`
	TargetTenantID ID           `json:"targetTenantId"`
	TargetName     string       `json:"targetName"`
	TargetKind     TenantKind   `json:"targetKind"`
	Permission     Permission   `json:"permission"`
	CreatedAt      time.Time    `json:"createdAt"`
}

type Channel struct {
	ID            ID             `json:"id"`
	TenantID      ID             `json:"tenantId"`
	Kind          ChannelKind    `json:"kind"`
	Name          string         `json:"name"`
	Enabled       bool           `json:"enabled"`
	AIPolicy      AIPolicy       `json:"aiPolicy"`
	DefaultTagIDs []ID           `json:"defaultTagIds"`
	AutoFile      AutoFile       `json:"autoFile"`
	Config        map[string]any `json:"config"` // never contains the secret
	LastOKAt      *time.Time     `json:"lastOkAt"`
	LastError     *string        `json:"lastError"`
	Problem       *string        `json:"problem"` // a word for LastError, if there is one
	Mine          bool           `json:"mine"`    // false for a mailbox that somebody else has signed in to
}

type PDFPassword struct {
	ID        ID        `json:"id"`
	TenantID  ID        `json:"tenantId"`
	Label     string    `json:"label"`
	Sender    string    `json:"sender"` // only for mails from this address or @domain; empty: for all files
	CreatedAt time.Time `json:"createdAt"`
}

type SearchHit struct {
	Document Document    `json:"document"`
	Snippets []Snippet   `json:"snippets"`
	Score    float64     `json:"score"`
	Matched  []MatchKind `json:"matched"`
}

type Snippet struct {
	Page int    `json:"page"`
	HTML string `json:"html"` // escaped, only <mark>
}

type Chat struct {
	ID          ID        `json:"id"`
	Title       string    `json:"title"`
	TenantScope *ID       `json:"tenantScope"`
	DocumentID  *ID       `json:"documentId"`
	Mode        ChatMode  `json:"mode"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

type ChatDetail struct {
	Chat
	Messages []ChatMessage `json:"messages"`
}

type Citation struct {
	N          int    `json:"n"`
	DocumentID ID     `json:"documentId"`
	Title      string `json:"title"`
	Page       *int   `json:"page"`
	Available  bool   `json:"available"`
}

type ToolCallSummary struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

// ChatAction is a change that the assistant proposes or has made.
type ChatAction struct {
	ID        ID               `json:"id"`
	Kind      string           `json:"kind"` // the tool; older ones are tag_document and create_reminder
	Op        string           `json:"op"`   // what exactly, may be empty
	Summary   string           `json:"summary"`
	State     ActionState      `json:"state"`
	Documents []ActionDocument `json:"documents"` // the first ones that the person can open
	Count     int              `json:"count"`     // of all documents
	Failed    []BulkFailure    `json:"failed"`    // single documents that stayed as they were
	Error     string           `json:"error,omitempty"`
	CanUndo   bool             `json:"canUndo"`
	Ask       bool             `json:"ask"` // waits for the person in every mode: look at it on its own
}

type ActionDocument struct {
	ID    ID     `json:"id"`
	Title string `json:"title"`
}

type ChatMessage struct {
	ID        ID                `json:"id"`
	Role      string            `json:"role"` // user, assistant
	Content   string            `json:"content"`
	Citations []Citation        `json:"citations"`
	ToolCalls []ToolCallSummary `json:"toolCalls"`
	// Actions belong to the question. They stand at its answer, or at the
	// question itself as long as there is none.
	Actions      []ChatAction `json:"actions"`
	ExcludedNoAI int          `json:"excludedNoAi"`
	Error        string       `json:"error,omitempty"`
	Stopped      bool         `json:"stopped"` // Content is only the beginning
	CreatedAt    time.Time    `json:"createdAt"`
}

type Deadline struct {
	ID            ID           `json:"id"`
	DocumentID    ID           `json:"documentId"`
	DocumentTitle string       `json:"documentTitle"`
	TenantID      ID           `json:"tenantId"`
	Kind          DeadlineKind `json:"kind"`
	Date          Date         `json:"date"`
	Amount        string       `json:"amount,omitempty"`
	Currency      string       `json:"currency,omitempty"`
	Done          bool         `json:"done"`
	Note          string       `json:"note,omitempty"`
}

// AISpent is estimated cost of this month in euros.
type AISpent struct {
	Chat      float64 `json:"chat"`
	Documents float64 `json:"documents"`
	Search    float64 `json:"search"`
	Total     float64 `json:"total"`
}

// MyAI is what somebody sees of their own use of AI.
type MyAI struct {
	Enabled bool     `json:"enabled"` // there is a provider
	Allowed bool     `json:"allowed"`
	Cap     *float64 `json:"cap"` // nil: none
	Spent   AISpent  `json:"spent"`
	// Refusal says why nothing goes out now: not_allowed, cap, cap_total or nil.
	Refusal   *string  `json:"refusal"`
	Waiting   int      `json:"waiting"`   // documents
	PaysFor   []string `json:"paysFor"`   // names of the tenants
	Admins    []string `json:"admins"`    // who can change it
	Priced    bool     `json:"priced"`    // false: a price is a guess
	EURPerUSD *float64 `json:"eurPerUsd"` // if some of it was in dollars
	Month     Date     `json:"month"`
	Resumes   Date     `json:"resumes"` // when the next month begins

	OwnAllowed bool       `json:"ownAllowed"` // people may bring their own AI
	Own        *OwnAI     `json:"own"`        // nil: none; then everything above counts
	Tenants    []AITenant `json:"tenants"`    // that the person manages
}

// OwnAI is the account that somebody has at a provider, without its keys.
type OwnAI struct {
	Kind       string `json:"kind"` // hetzner, other
	BaseURL    string `json:"baseUrl"`
	HasScanKey bool   `json:"hasScanKey"`
	ModelChat  string `json:"modelChat"`
	// ModelExtract reads documents.
	ModelExtract string     `json:"modelExtract"`
	Meaning      bool       `json:"meaning"` // search by meaning works
	Cap          *float64   `json:"cap"`
	Spent        AISpent    `json:"spent"`
	Priced       bool       `json:"priced"`
	EURPerUSD    *float64   `json:"eurPerUsd"`
	Problem      *string    `json:"problem"` // key, budget, model, unreachable, answer
	ProblemAt    *time.Time `json:"problemAt"`
	Refusal      *string    `json:"refusal"` // own_cap, own_off or nil
	Waiting      int        `json:"waiting"` // documents
}

// AITenant says where the documents of a tenant go.
type AITenant struct {
	ID     ID     `json:"id"`
	Name   string `json:"name"`
	Person bool   `json:"person"` // the user's own
	Goes   string `json:"goes"`   // installation, mine, other, stopped
	Owner  string `json:"owner"`  // of the account
	Others bool   `json:"others"` // the AI of others may read what is shared
	// The provider of the account, if it is an own one.
	Kind    string `json:"kind"`
	BaseURL string `json:"baseUrl"`
	// Who has decided it last; empty and null if nobody ever did.
	SetBy   string     `json:"setBy"`
	SetByMe bool       `json:"setByMe"`
	SetAt   *time.Time `json:"setAt"`
}

// AITest says what works with a provider.
type AITest struct {
	Usable bool       `json:"usable"` // enough to be saved
	Items  []AITested `json:"items"`
}

type AITested struct {
	What    string `json:"what"` // chat, tools, structured, meaning, scans
	OK      bool   `json:"ok"`
	Problem string `json:"problem,omitempty"` // as in OwnAI, or missing: not offered
}

// AICosts is what an instance admin sees: amounts, never contents.
type AICosts struct {
	Enabled         bool         `json:"enabled"`
	NewUsersAllowed bool         `json:"newUsersAllowed"`
	OwnAllowed      bool         `json:"ownAllowed"` // people may bring their own AI
	UserCap         *float64     `json:"userCap"`
	TotalCap        *float64     `json:"totalCap"`
	TotalCapChosen  bool         `json:"totalCapChosen"` // false: the one that every installation starts with
	Spent           AISpent      `json:"spent"`
	EURPerUSD       *float64     `json:"eurPerUsd"`
	Month           Date         `json:"month"`
	Resumes         Date         `json:"resumes"`
	Items           []AIPerson   `json:"items"`
	Unpriced        []AIUnpriced `json:"unpriced"`
}

type AIPerson struct {
	UserID   *ID      `json:"userId"` // nil: what belongs to nobody
	Name     string   `json:"name"`
	Disabled bool     `json:"disabled"`
	Allowed  bool     `json:"allowed"`
	Lapsed   bool     `json:"lapsed"`  // allowed, but it rests until the next login
	Managed  bool     `json:"managed"` // a group of the identity provider decides about Allowed
	CapMode  string   `json:"capMode"` // default, none, own
	OwnCap   *float64 `json:"ownCap"`
	Cap      *float64 `json:"cap"` // that counts, nil: none
	Spent    AISpent  `json:"spent"`
	Waiting  int      `json:"waiting"` // documents
}

// AIUnpriced is a model whose price nobody has told us.
type AIUnpriced struct {
	Provider string  `json:"provider"`
	Model    string  `json:"model"`
	Cost     float64 `json:"cost"`
}

type Tip struct {
	Key    string         `json:"key"`
	Once   bool           `json:"once"`   // closing it is enough for this month
	Params map[string]any `json:"params"` // strings and numbers
	Href   string         `json:"href,omitempty"`
}

type Job struct {
	ID         ID        `json:"id"`
	Kind       string    `json:"kind"`
	DocumentID *ID       `json:"documentId"`
	State      JobState  `json:"state"`
	Attempts   int       `json:"attempts"`
	Error      string    `json:"error,omitempty"`
	UpdatedAt  time.Time `json:"updatedAt"`
}

// AuthConfig is the answer of GET /auth/config.
type AuthConfig struct {
	OIDC  bool `json:"oidc"`
	Local bool `json:"local"`
	Demo  bool `json:"demo"`
}

// Directory lists valid targets for shares and invitations.
type Directory struct {
	Users   []DirectoryUser   `json:"users"`
	Tenants []DirectoryTenant `json:"tenants"`
}

type DirectoryUser struct {
	ID   ID     `json:"id"`
	Name string `json:"name"`
}

type DirectoryTenant struct {
	ID   ID         `json:"id"`
	Name string     `json:"name"`
	Kind TenantKind `json:"kind"`
	// Managed says that others look after this person's archive and see what is
	// shared with it.
	Managed bool `json:"managed"`
}

// UploadResult is the answer of POST /documents for one file.
type UploadResult struct {
	Filename    string `json:"filename"`
	DocumentID  ID     `json:"documentId,omitempty"`
	DuplicateOf ID     `json:"duplicateOf,omitempty"`
	Error       string `json:"error,omitempty"`

	// One file can hold several documents, for example a mail. These are all of
	// them: made because of this file, and there already.
	Made  []ID `json:"-"`
	Known []ID `json:"-"`
}

type BulkResult struct {
	OK     []ID          `json:"ok"`
	Failed []BulkFailure `json:"failed"`
	// ShareIDs are the shares that the action "share" made, for undo.
	ShareIDs []ID `json:"shareIds"`
}

type BulkFailure struct {
	ID   ID     `json:"id"`
	Code string `json:"code"`
}

type PageText struct {
	N      int    `json:"n"`
	Text   string `json:"text"`
	Source string `json:"source"`
}

// Interpreted shows how a search query was understood.
type Interpreted struct {
	From Date `json:"from,omitempty"`
	To   Date `json:"to,omitempty"`
	// PeriodText is the wording taken for a period, e.g. "letztes Jahr".
	PeriodText string   `json:"periodText,omitempty"`
	Phrases    []string `json:"phrases"`
}

// Values of SearchResult.DegradedReason.
const (
	DegradedNotConfigured = "not_configured"
	DegradedProvider      = "provider"
	DegradedNotAllowed    = "ai_not_allowed"
	DegradedCap           = "ai_cap"     // of the person or the installation
	DegradedOwn           = "ai_own"     // the own account cannot be used
	DegradedNoMeaning     = "no_meaning" // the own provider has no vectors that fit
)

type SearchResult struct {
	Items       []SearchHit `json:"items"`
	Interpreted Interpreted `json:"interpreted"`
	Total       int         `json:"total"`
	Degraded    bool        `json:"degraded"` // without vector search
	// DegradedReason is one of Degraded... or nil.
	DegradedReason *string `json:"degradedReason"`
	NextCursor     *string `json:"nextCursor"`
}

type QuickResult struct {
	Documents      []Document      `json:"documents"`
	Tags           []Tag           `json:"tags"`
	Correspondents []Correspondent `json:"correspondents"`
}

type Stats struct {
	DocumentsPerMonth    []MonthCount         `json:"documentsPerMonth"`
	SpendByCategory      []CategorySpend      `json:"spendByCategory"`
	SpendByCorrespondent []CorrespondentSpend `json:"spendByCorrespondent"`
	SpendPerMonth        []MonthSpend         `json:"spendPerMonth"`
	BySource             []SourceCount        `json:"bySource"`
	Processing           ProcessingStats      `json:"processing"`
	AI                   []AIUsageStats       `json:"ai"`
}

type MonthCount struct {
	Month string `json:"month"` // YYYY-MM
	Count int    `json:"count"`
}

type CategorySpend struct {
	ID           *ID     `json:"id"` // nil if the row stands for several or none
	CategoryName string  `json:"categoryName"`
	Key          *string `json:"key"`
	Total        string  `json:"total"`
	Currency     string  `json:"currency"`
}

type CorrespondentSpend struct {
	ID       *ID    `json:"id"` // nil if the row stands for several or none
	Name     string `json:"name"`
	Total    string `json:"total"`
	Currency string `json:"currency"`
}

type MonthSpend struct {
	Month    string `json:"month"`
	Total    string `json:"total"`
	Currency string `json:"currency"`
}

type SourceCount struct {
	Kind  SourceKind `json:"kind"`
	Count int        `json:"count"`
}

type ProcessingStats struct {
	Queued int `json:"queued"`
	Dead   int `json:"dead"`
}

type AIUsageStats struct {
	Month    string `json:"month"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Tokens   int64  `json:"tokens"`
	Pages    int    `json:"pages"`
	Cost     string `json:"cost"`
}

// Webhook is called when a document is filed.
type Webhook struct {
	ID         ID         `json:"id"`
	TenantID   ID         `json:"tenantId"`
	URL        string     `json:"url"`
	Enabled    bool       `json:"enabled"`
	LastStatus *int       `json:"lastStatus"`       // HTTP status, 0 if there was no answer
	LastAt     *time.Time `json:"lastAt"`           // last delivery
	Secret     string     `json:"secret,omitempty"` // only in the answer to POST
	// CreatedBy is who set it up. It stops when this person no longer manages
	// the tenant.
	CreatedBy *DirectoryUser `json:"createdBy"`
}

// Firefly holds the settings of GET and PUT /integrations/firefly.
type Firefly struct {
	Enabled  bool   `json:"enabled"`
	BaseURL  string `json:"baseUrl"`
	Token    string `json:"token,omitempty"` // only in PUT; empty keeps the old one
	HasToken bool   `json:"hasToken"`
	// CreatedBy is who entered the token. It stops when this person no longer
	// manages the tenant.
	CreatedBy *DirectoryUser `json:"createdBy"`
}

// PushPayload is what the service worker gets, in the user's language.
type PushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	URL   string `json:"url"`
	Tag   string `json:"tag"`
}

// ExportRequest says what app.Exporter writes.
type ExportRequest struct {
	Tenant     ID
	Year       int   // only documents of this year, by their date or else their arrival; 0: all
	ByYear     bool  // no part has documents of two years
	VolumeSize int64 // largest size of a part in bytes; 0: no limit
}

type ExportResult struct {
	Documents int
	Volumes   int
	Damaged   int // stored files that are damaged; everything else is in the export
}

type Export struct {
	ID         ID             `json:"id"`
	TenantID   ID             `json:"tenantId"`
	Format     string         `json:"format"` // zip, tar, iso
	State      string         `json:"state"`  // queued, running, done, failed
	Error      string         `json:"error,omitempty"`
	Volumes    []ExportVolume `json:"volumes"`
	CreatedAt  time.Time      `json:"createdAt"`
	FinishedAt *time.Time     `json:"finishedAt"`
}

type ExportVolume struct {
	N        int    `json:"n"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	// The years of the documents, null if there are none.
	FromYear *int `json:"fromYear"`
	ToYear   *int `json:"toYear"`
}

type APIToken struct {
	ID         ID         `json:"id"`
	Name       string     `json:"name"`
	Token      string     `json:"token,omitempty"` // only in the answer to POST
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  *time.Time `json:"expiresAt"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	Off        bool       `json:"off"` // since a restore, until the person switches it on
}

// ConnectRequest is what the consent page gets to see: an app that asks, or the
// address the browser has to go to.
type ConnectRequest struct {
	App      *ConnectingApp `json:"app,omitempty"`
	Redirect string         `json:"redirect,omitempty"`
}

// ConnectingApp is an app that wants to read the documents of a person.
type ConnectingApp struct {
	Name        string `json:"name"`                  // chosen by the app
	Host        string `json:"host"`                  // where the browser goes back to
	Device      bool   `json:"device"`                // a program on the device of the person
	DescribedAt string `json:"describedAt,omitempty"` // the host that answers for the name
}

// ConnectedApp is an entry of /connected-apps.
type ConnectedApp struct {
	ID          ID         `json:"id"`
	Name        string     `json:"name"`
	Host        string     `json:"host"`
	Tenants     *[]ID      `json:"tenants"` // null: all
	ConnectedAt time.Time  `json:"connectedAt"`
	LastUsedAt  *time.Time `json:"lastUsedAt"`
}

// AdminUser is an entry of /admin/users.
type AdminUser struct {
	ID        ID        `json:"id"`
	Name      string    `json:"name"`
	Email     string    `json:"email"`
	IsAdmin   bool      `json:"isAdmin"`
	Disabled  bool      `json:"disabled"`
	HasOIDC   bool      `json:"hasOidc"`
	HasLocal  bool      `json:"hasLocal"`
	TenantID  ID        `json:"tenantId"`
	CreatedAt time.Time `json:"createdAt"`
	// WaitingSince is set while nobody has let this person in.
	WaitingSince *time.Time `json:"waitingSince"`
	// ByGroup: the sign-on service decides about the approval, not the admins.
	ByGroup bool `json:"byGroup"`
	// AIAllowed: may use AI at the cost of the installation.
	AIAllowed bool `json:"aiAllowed"`
	// SignInBy is until when they have to sign in again, or everything rests.
	SignInBy *time.Time `json:"signInBy"`
}

// AccessSettings is the answer of GET /admin/access.
type AccessSettings struct {
	NewAccounts   string `json:"newAccounts"`   // wait or start
	ApprovedGroup string `json:"approvedGroup"` // of the sign-on service; empty: the admins decide
	AIGroup       string `json:"aiGroup"`
}

// Waiting is the answer of GET /auth/waiting.
type Waiting struct {
	Waiting bool     `json:"waiting"`
	Name    string   `json:"name"`
	Email   string   `json:"email"`
	Admins  []string `json:"admins"`  // up to three who can let the person in
	ByGroup bool     `json:"byGroup"` // decided by the sign-on service, at the next login
}

// AdminStatus is the answer of GET /admin/status.
type AdminStatus struct {
	Version     string            `json:"version"`
	OCRProvider string            `json:"ocrProvider"` // mistral, tesseract
	AI          bool              `json:"ai"`
	Models      map[string]string `json:"models"`  // chat, extract, sort, embed, ocr
	Efforts     map[string]string `json:"efforts"` // chat, extract, sort
	Documents   map[string]int    `json:"documents"`
	Jobs        []JobStats        `json:"jobs"`
	BlobBytes   int64             `json:"blobBytes"`
	BlobCount   int64             `json:"blobCount"`
}

type JobStats struct {
	Kind          string   `json:"kind"`
	State         JobState `json:"state"`
	Count         int      `json:"count"`
	OldestSeconds float64  `json:"oldestSeconds"`
}

// SSE payloads of GET /events.
type (
	DocumentEvent struct {
		ID     ID        `json:"id"`
		Status DocStatus `json:"status"`
		Step   string    `json:"step"`
	}
	InboxEvent struct {
		Count int `json:"count"`
	}
	JobEvent struct {
		ID    ID       `json:"id"`
		State JobState `json:"state"`
	}
)

// RawJSON is stored JSON passed through unchanged.
type RawJSON = json.RawMessage
