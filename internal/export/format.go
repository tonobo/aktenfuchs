package export

import (
	"encoding/json"
	"time"

	"aktenfuchs/internal/export/files"
	"aktenfuchs/internal/export/names"
	"aktenfuchs/internal/model"
)

const (
	formatName    = files.Format
	formatVersion = 2 // 1 had a folder for each document, see files.PathOf

	manifestName  = files.Manifest
	checksumsName = "SHA256SUMS"
	metadataName  = names.Metadata

	warning = "This export is not encrypted. Everybody who has the files can read them. " +
		"Documents marked aiPolicy=none are included."
)

// Manifest is manifest.json of a volume. Checksums of everything in the volume,
// the manifest included, are also in SHA256SUMS for sha256sum -c.
type Manifest struct {
	Format    string     `json:"format"`
	Version   int        `json:"version"`
	Warning   string     `json:"warning"`
	App       string     `json:"app"`
	CreatedAt time.Time  `json:"createdAt"`
	Tenant    Owner      `json:"tenant"`
	Volume    int        `json:"volume"`
	Volumes   int        `json:"volumes"`
	Since     *time.Time `json:"since,omitempty"` // only what changed after it
	// Existing lists all documents there are, in an export with Since. What an
	// older export has beyond it was deleted, moved or put into the trash.
	Existing   []model.ID         `json:"existing,omitempty"`
	Documents  []ManifestDocument `json:"documents"`
	Files      []ManifestFile     `json:"files"`
	Vocabulary Vocabulary         `json:"vocabulary"`
}

// Owner is the tenant an export belongs to.
type Owner struct {
	ID   model.ID         `json:"id"`
	Kind model.TenantKind `json:"kind"`
	Name string           `json:"name"`
}

type ManifestDocument struct {
	ID    model.ID `json:"id"`
	Path  string   `json:"path"` // directory of metadata.json
	Title string   `json:"title"`
}

type ManifestFile struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Vocabulary holds what the lists of the owner know beyond the names.
type Vocabulary struct {
	Tags           []VocabularyTag           `json:"tags"`
	Correspondents []VocabularyCorrespondent `json:"correspondents"`
	Categories     []VocabularyCategory      `json:"categories"`
}

type VocabularyTag struct {
	Name   string `json:"name"`
	Color  string `json:"color"`
	Parent string `json:"parent,omitempty"`
}

type VocabularyCorrespondent struct {
	Name         string   `json:"name"`
	Aliases      []string `json:"aliases,omitempty"`
	EmailDomains []string `json:"emailDomains,omitempty"`
	IBANs        []string `json:"ibans,omitempty"`
}

type VocabularyCategory struct {
	Name  string `json:"name"`
	Key   string `json:"key,omitempty"`
	Color string `json:"color"`
}

// Metadata is metadata.json: everything known about one document.
type Metadata struct {
	Version           int              `json:"version"`
	ID                model.ID         `json:"id"`
	Title             string           `json:"title"`
	DocDate           model.Date       `json:"docDate,omitempty"`
	AddedAt           time.Time        `json:"addedAt"`
	FiledAt           *time.Time       `json:"filedAt,omitempty"`
	UpdatedAt         time.Time        `json:"updatedAt"`
	Status            model.DocStatus  `json:"status"`
	AIPolicy          model.AIPolicy   `json:"aiPolicy"`
	Lang              string           `json:"lang,omitempty"`
	PageCount         int              `json:"pageCount"`
	Correspondent     string           `json:"correspondent,omitempty"`
	Category          string           `json:"category,omitempty"`
	CategoryKey       string           `json:"categoryKey,omitempty"`
	HasEInvoice       bool             `json:"hasEInvoice"`
	MissingAttachment bool             `json:"missingAttachment"`
	ProcessingError   string           `json:"processingError,omitempty"`
	SourceKind        model.SourceKind `json:"sourceKind"`
	Source            json.RawMessage  `json:"source"`
	Files             []File           `json:"files"`
	Tags              []Tag            `json:"tags"`
	Facts             []Fact           `json:"facts"`
	Links             []Link           `json:"links"`
	Origins           []Origin         `json:"origins"`
	Reminders         []Reminder       `json:"reminders"`
	// Deadlines says which deadlines are done or were reminded of. Their dates
	// come from the facts.
	Deadlines []Deadline `json:"deadlines,omitempty"`
	// PartOf is set if the document was joined to another one with others, or is a
	// duplicate of it. Then its status is "part".
	PartOf *PartOf `json:"partOf,omitempty"`
	// Refusals: documents with the same one do not belong together, as somebody has said.
	Refusals []Refusal `json:"refusals,omitempty"`
	// KeepBoth: two documents with the same id are no duplicates, as somebody has said.
	KeepBoth []model.ID     `json:"keepBoth,omitempty"`
	History  []HistoryEntry `json:"history"`
	Pages    []Page         `json:"pages"`
	// Machine is missing in exports from before it was written.
	Machine *Machine `json:"machine,omitempty"`
}

// Machine is what the program has filled in or suggested by itself. A value
// that differs by now, or is gone, was changed by a person and stays so when the
// document is read again. The category and tags are named as in the other lists.
type Machine struct {
	Fields map[string]Written `json:"fields"`
	Facts  []string           `json:"facts"` // keys
	Tags   []string           `json:"tags"`
}

type Written struct {
	Value string `json:"value"`
	By    int    `json:"by"`
}

// File is a stored file of a document. Two roles with the same content have the
// same Path.
type File struct {
	Role     model.FileRole `json:"role"`
	Path     string         `json:"path"`           // in the export
	Name     string         `json:"name,omitempty"` // version 1: in the directory of metadata.json
	Filename string         `json:"filename"`
	MIME     string         `json:"mime"`
	Size     int64          `json:"size"`
	SHA256   string         `json:"sha256"`
	Version  int            `json:"version"`
	// Protection of an original with a readable copy: "password" or "restricted".
	Protection model.Protection `json:"protection,omitempty"`
}

type Tag struct {
	Name              string `json:"name"`
	State             string `json:"state"`
	Source            string `json:"source"`
	ConfirmedByFiling bool   `json:"confirmedByFiling,omitempty"`
}

type Fact struct {
	Key        string           `json:"key"`
	Type       model.FactType   `json:"type"`
	Value      string           `json:"value"`
	Currency   string           `json:"currency,omitempty"`
	Source     model.FactSource `json:"source"`
	Confidence float64          `json:"confidence"`
}

// Link to a document carries the checksum of its original, because ids can
// change on the way back.
type Link struct {
	Kind       model.LinkKind `json:"kind"`
	DocumentID model.ID       `json:"documentId,omitempty"`
	SHA256     string         `json:"sha256,omitempty"`
	TargetID   string         `json:"targetId,omitempty"`
	Title      string         `json:"title,omitempty"`
	URL        string         `json:"url,omitempty"`
}

// Refusal has the same id in all documents that it is about. Size is how many
// they were.
type Refusal struct {
	ID   model.ID `json:"id"`
	Size int      `json:"size"`
}

// PartOf names the document that was made of this one and others, as in Link.
type PartOf struct {
	DocumentID model.ID        `json:"documentId"`
	SHA256     string          `json:"sha256"`
	Title      string          `json:"title"`
	Position   int             `json:"position"` // from 1
	Status     model.DocStatus `json:"status"`   // if it is taken apart
	// Closed: it is without AI only because the whole is.
	Closed bool `json:"closed,omitempty"`
	// Copy: it is the same paper as that document, not a part of it.
	Copy bool `json:"copy,omitempty"`
}

type Origin struct {
	Kind      model.SourceKind `json:"kind"`
	Source    json.RawMessage  `json:"source"`
	ArrivedAt time.Time        `json:"arrivedAt"`
}

type Reminder struct {
	Date       model.Date `json:"date"`
	Note       string     `json:"note,omitempty"`
	DoneAt     *time.Time `json:"doneAt,omitempty"`
	RemindedAt *time.Time `json:"remindedAt,omitempty"`
}

// Deadline is the state of a deadline that follows from a fact.
type Deadline struct {
	Kind       model.DeadlineKind `json:"kind"`
	Date       model.Date         `json:"date"`
	DoneAt     *time.Time         `json:"doneAt,omitempty"`
	RemindedAt *time.Time         `json:"remindedAt,omitempty"`
}

type HistoryEntry struct {
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	Detail json.RawMessage `json:"detail"`
}

type Page struct {
	N          int      `json:"n"`
	Text       string   `json:"text"`
	Source     string   `json:"source"`
	Confidence *float64 `json:"confidence,omitempty"`
}
