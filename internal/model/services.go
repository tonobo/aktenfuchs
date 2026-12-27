package model

import (
	"encoding/json"
	"io"
	"time"
)

// Values of ChatTurn.Role.
const (
	TurnSystem    = "system"
	TurnUser      = "user"
	TurnAssistant = "assistant"
	TurnTool      = "tool"
)

// Values of FactsQuery.Aggregate and FactsQuery.GroupBy.
const (
	AggregateSum   = "sum"
	AggregateCount = "count"
	AggregateAvg   = "avg"
	AggregateMin   = "min"
	AggregateMax   = "max"
	AggregateList  = "list" // no aggregation, one row per document

	GroupMonth         = "month"
	GroupYear          = "year"
	GroupCategory      = "category"
	GroupCorrespondent = "correspondent"
	GroupTenant        = "tenant"
	GroupTag           = "tag" // a document counts once per tag
)

// Kinds of Notification. package push renders them to PushPayload in the
// receiver's language.
const (
	NotifyInbox      = "inbox"      // documents wait in the inbox; params: title, count
	NotifyDeadline   = "deadline"   // params: kind, title, date, amount, currency
	NotifyShared     = "shared"     // params: title, from
	NotifyInvitation = "invitation" // params: tenant, from
	NotifyHandover   = "handover"   // params: title, from
	NotifyRemoved    = "removed"    // from an archive or a group; params: tenant
	NotifyFailed     = "failed"     // params: title
	NotifySignIn     = "sign_in"    // a new login is needed soon
)

// AIScope says whose content a request to a provider carries. Exactly one of
// Docs and NoDocuments must be set; anything else is a programming error and is
// refused. The guard reads the AI policy of every document right before the
// call.
type AIScope struct {
	Docs        []ID // every document any part of the request was derived from
	NoDocuments bool // nothing in the request comes from a document
	Tenant      ID   // whose usage this is; for a user their person tenant
	// Mailbox is the channel in which a mail lies that is not a document yet. The
	// guard then looks whether the person still allows the AI to judge its mails.
	Mailbox ID
	// Mails are those of Docs of which the text or the subject of the mail that
	// they came with goes along. A document that is a mail need not be named.
	Mails []ID
	// Trash are those of Docs that may lie in the trash: the person has asked to
	// look there. All others in it count as gone.
	Trash []ID
}

// ChatTurn is a message to or from the model.
type ChatTurn struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"toolCalls,omitempty"`  // of role assistant
	ToolCallID string     `json:"toolCallId,omitempty"` // of role tool
}

type ToolCall struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"` // as sent by the model, not validated
}

type ToolDef struct {
	Name        string
	Description string
	Parameters  json.RawMessage // JSON schema
}

// What a model is for. The configuration has a model and an effort for each.
const (
	UseChat    = "chat"
	UseExtract = "extract" // reads documents
	UseSort    = "sort"    // quick questions with a short answer
)

type ChatRequest struct {
	Scope     AIScope
	Messages  []ChatTurn
	Tools     []ToolDef
	MaxTokens int    // 0: default of the implementation
	Use       string // empty: UseChat
	Answer    ID     // requests for the same answer; it may end if it reaches a cap
}

type ChatResult struct {
	Message      ChatTurn // role assistant, with text or tool calls or both
	FinishReason string   // stop, tool_calls, length
	Usage        AIUsage
}

type AIUsage struct {
	Provider  string
	Model     string
	TokensIn  int64
	TokensOut int64
	Pages     int
	Cost      string // decimal, estimated
	Currency  string
}

type ExtractRequest struct {
	Scope      AIScope
	System     string
	Prompt     string
	SchemaName string
	Schema     json.RawMessage // JSON schema of the answer
	Use        string          // empty: UseExtract
}

type EmbedRequest struct {
	Scope AIScope
	Texts []string // any number, the implementation makes batches
}

type EmbedResult struct {
	Vectors [][]float32 // same order as Texts, 1024 dimensions each
	Model   string      // store it in chunks.embed_model
	Usage   AIUsage
}

type OCRRequest struct {
	Scope    AIScope
	Data     []byte // PDF or image
	MIME     string
	Filename string
	Lang     string // de, en, or empty if unknown
	Local    bool   // use Tesseract whatever is configured
	Pages    int    // how many Data has, for the cost
}

type OCRResult struct {
	Pages []OCRPage
	// Source is the value for pages.source: mistral_ocr or tesseract.
	Source string
	Usage  AIUsage
}

type OCRPage struct {
	N          int // from 1
	Text       string
	Confidence *float64 // 0 to 1, nil if unknown
}

// IngestRequest hands over files that belong together, for example the
// attachments of one mail. Every useful file becomes a document.
type IngestRequest struct {
	Channel  ID // decides tenant, AI policy, tags and auto filing
	Tenant   ID // without Channel: the upload channel of this tenant
	Files    []IngestFile
	Source   Source    // ChannelID and ChannelName are filled in
	AIPolicy AIPolicy  // stricter than or in place of the default; empty: channel or tenant decide
	Preset   *Preset   // known values, from an import
	AddedAt  time.Time // zero: now
}

type IngestFile struct {
	Name string
	MIME string // a hint, the content decides
	Data io.Reader
}

// Preset is what an import already knows. Set values are not asked from the AI.
type Preset struct {
	Title         string
	DocDate       Date
	Lang          string
	Correspondent string
	Tags          []string // by name, created if missing, confirmed
	Category      string   // key or name
	Facts         []Fact   // Source import
	Pages         []string // text per page; then no OCR
	Links         []Link
	Filed         bool // into the archive instead of the inbox
	// ArchivePDF is a PDF version made elsewhere, if any.
	ArchivePDF io.Reader
	// Classify asks the AI for what is missing, e.g. category and facts.
	Classify bool
}

// IngestResult has one item per file, in order. A file that was already there
// has DuplicateOf and no DocumentID. Item errors are codes, not texts.
type IngestResult struct {
	Items []UploadResult `json:"items"`
}

// ReprocessOptions say what to do again. Text and fields set by a user are kept.
type ReprocessOptions struct {
	OCR bool // also recognize the text again with the current provider
}

// SearchRequest is a search with the rights of the actor.
type SearchRequest struct {
	Query  string
	Filter DocumentFilter
	Limit  int    // 0: 50
	Cursor string // NextCursor of the page before
	// NoPeriod switches off the recognition of periods in Query.
	NoPeriod bool
	// ExcludeNoAI leaves out documents with AI policy none. The chat sets it.
	ExcludeNoAI bool
	// Passages returns the text of the hits for the chat instead of snippets.
	Passages bool
	// QueryDocs are the documents that Query was derived from. The chat sets it,
	// because the model writes the query after reading documents; empty if a
	// person typed it.
	QueryDocs []ID
	// QueryMails is the same for AIScope.Mails.
	QueryMails []ID
}

// Passage is a piece of a document found for the chat.
type Passage struct {
	DocumentID ID
	Title      string
	PageFrom   int
	PageTo     int
	Text       string
	Mail       bool // of the mail that the document came with
}

type SearchResponse struct {
	SearchResult
	Passages []Passage // only with SearchRequest.Passages, best first
	// ExcludedNoAI counts documents left out because of ExcludeNoAI.
	ExcludedNoAI int
}

// FactsQuery aggregates one fact over documents. All arithmetic is done in SQL.
// The same file owned and shared counts once.
type FactsQuery struct {
	Filter      DocumentFilter
	Key         string // a fact key, usually gross
	AmountKind  string // of amounts: only this one. Empty: a list has all, everything else only costs
	Aggregate   string
	GroupBy     []string
	OwnOnly     bool // without documents shared with the viewer
	ExcludeNoAI bool // chat: true, statistics: false
	Limit       int  // rows, 0: 200
}

type FactsRow struct {
	Group      map[string]string // GroupBy value → label; month is YYYY-MM
	Key        *string           // built-in key of the category when grouped by it
	Currency   string            // amounts of different currencies are never added
	Value      string            // decimal; for list the value of the fact
	AmountKind string            // only for list of amounts, empty if unknown
	Count      int               // documents behind the value
	DocumentID ID                // only for list
	Title      string            // only for list
	Date       *Date             // only for list
}

type FactsResult struct {
	Rows         []FactsRow
	Documents    []ID // the documents behind the rows, at most 200, for citations
	ExcludedNoAI int
	Truncated    bool
}

// EInvoiceFile is the XML found in a PDF or given directly.
type EInvoiceFile struct {
	Name    string // name of the attachment, empty for a plain XML file
	Syntax  string // cii, ubl
	Profile string // e.g. EN 16931, EXTENDED, XRechnung; may be empty
	XML     []byte
}

// EInvoice is the content of an electronic invoice. Amounts are decimals as
// written in the file.
type EInvoice struct {
	Number      string
	TypeCode    string // UNTDID 1001: 380 invoice, 381 credit note, ...
	CreditNote  bool
	IssueDate   Date
	DueDate     Date
	Currency    string
	Seller      InvoiceParty
	Buyer       InvoiceParty
	NetTotal    string
	TaxTotal    string
	GrossTotal  string
	Prepaid     string
	Payable     string
	IBAN        string
	BIC         string
	PaymentRef  string
	PaymentNote string
	Notes       []string
	Lines       []InvoiceLine
	Taxes       []InvoiceTax

	BuyerReference   string // e.g. the Leitweg-ID
	OrderRef         string
	ContractRef      string
	PrecedingInvoice string // the invoice that this one corrects or follows
	DeliveryDate     Date
	PeriodStart      Date // billing period
	PeriodEnd        Date
	PaymentMeans     string // UNTDID 4461 code: 58 SEPA transfer, 59 direct debit, ...
	LineTotal        string // sum of the lines, before allowances and charges
	AllowanceTotal   string
	ChargeTotal      string
	Rounding         string
	Allowances       []InvoiceAllowance // of the whole document
}

type InvoiceParty struct {
	Name     string
	Street   string
	PostCode string
	City     string
	Country  string
	VATID    string
	TaxID    string
	Email    string
}

type InvoiceLine struct {
	Position    string
	Name        string
	Description string
	Quantity    string
	Unit        string // UN/ECE code
	UnitPrice   string
	TaxRate     string
	Total       string

	PeriodStart Date
	PeriodEnd   Date
	Allowances  []InvoiceAllowance // already part of Total
}

// InvoiceAllowance is a discount, or a surcharge if Charge is set. Amount has
// no sign of its own: an allowance is subtracted, a charge is added.
type InvoiceAllowance struct {
	Charge  bool
	Reason  string
	Amount  string
	TaxRate string
}

type InvoiceTax struct {
	Category string
	Rate     string
	Base     string
	Amount   string
}

// Notification is a message to people. Set either User or Tenant.
type Notification struct {
	Kind     string         // one of the Notify constants
	User     ID             // one person
	Tenant   ID             // everybody with access to the tenant
	Document ID             // optional
	Params   map[string]any // see the constants
	Href     string         // path in the UI
	// DedupeKey replaces a waiting notification and, on the device, an old one.
	DedupeKey string
}
