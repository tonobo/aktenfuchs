package model

import "time"

// Rhythms of RecurringCost.
const (
	EveryMonth    = "month"
	EveryQuarter  = "quarter"
	EveryHalfYear = "half_year"
	EveryYear     = "year"
)

// Lists of GET /stats/documents: the documents behind a number.
const (
	StatsFiled     = "filed"
	StatsCorrected = "corrected"
	StatsLate      = "late"
	StatsOpen      = "open"
	StatsRead      = "read"
	StatsLargest   = "largest"
)

// SpendingStats is the answer of GET /stats/spending.
type SpendingStats struct {
	Compared       *Comparison     `json:"compared"` // nil if the period cannot be compared
	Totals         []SpendTotal    `json:"totals"`
	Months         []SpendChange   `json:"months"` // Name is the month of the later year, YYYY-MM
	Categories     []SpendChange   `json:"categories"`
	Correspondents []SpendChange   `json:"correspondents"`
	Recurring      []RecurringCost `json:"recurring"`
}

// Comparison names two spans of the same length, a year apart. The later one
// ends today at the latest.
type Comparison struct {
	From       Date `json:"from"`
	To         Date `json:"to"`
	BeforeFrom Date `json:"beforeFrom"`
	BeforeTo   Date `json:"beforeTo"`
}

type SpendTotal struct {
	Currency    string `json:"currency"`
	Total       string `json:"total"`
	Before      string `json:"before"`
	Count       int    `json:"count"` // bills
	BeforeCount int    `json:"beforeCount"`
}

type SpendChange struct {
	ID       *ID     `json:"id"` // nil if the row stands for several or none
	Name     string  `json:"name"`
	Key      *string `json:"key,omitempty"` // of a built-in category
	Total    string  `json:"total"`
	Before   string  `json:"before"`
	Currency string  `json:"currency"`
}

// RecurringCost is a bill that comes at regular intervals and is still coming.
type RecurringCost struct {
	CorrespondentID *ID     `json:"correspondentId"`
	Name            string  `json:"name"`
	CategoryName    string  `json:"categoryName,omitempty"`
	CategoryKey     *string `json:"categoryKey"`
	Every           string  `json:"every"`
	Amount          string  `json:"amount"` // the last one
	Currency        string  `json:"currency"`
	PerYear         string  `json:"perYear"` // estimate
	Varies          bool    `json:"varies"`  // the amount is a different one most of the time
	First           Date    `json:"first"`
	Last            Date    `json:"last"`
	Count           int     `json:"count"`
	// The amount before the last change, and since when the present one counts.
	// Only for amounts that stay the same for a while.
	Before string `json:"before,omitempty"`
	Since  *Date  `json:"since"`
}

// FilingStats is the answer of GET /stats/filing. It is about documents of the
// viewer's own tenants, except for SharedWithMe.
type FilingStats struct {
	// Documents that the viewer has filed in the period, and nobody else's
	// filing: that would tell what others do.
	Filed       int `json:"filed"`
	WaitSeconds int `json:"waitSeconds"` // median from arrival to filing
	Recognized  int `json:"recognized"`  // of Filed: those the AI had filled in
	Corrected   int `json:"corrected"`   // of Recognized: somebody changed what it had found

	// Deadlines of the period that are over, without those of other people.
	DeadlinesMet  int `json:"deadlinesMet"`
	DeadlinesLate int `json:"deadlinesLate"`
	DeadlinesOpen int `json:"deadlinesOpen"`

	// The state of now, whatever the period.
	Inbox        int             `json:"inbox"`
	OldestInbox  *time.Time      `json:"oldestInbox"`
	SharedWithMe []SharedCount   `json:"sharedWithMe"` // by owner
	SharedByMe   int             `json:"sharedByMe"`
	SharedTo     []SharedCount   `json:"sharedTo"` // a document can be in several rows
	Storage      []TenantStorage `json:"storage"`
}

type SharedCount struct {
	TenantID ID     `json:"tenantId"`
	Name     string `json:"name"`
	Count    int    `json:"count"`
}

type TenantStorage struct {
	TenantID ID    `json:"tenantId"`
	Bytes    int64 `json:"bytes"`
}

// FipsStats is the answer of GET /stats/fips. It is only about the person who
// asks for it.
type FipsStats struct {
	Questions int    `json:"questions"`
	Chats     int    `json:"chats"`     // with these questions
	Documents int    `json:"documents"` // read for the answers and still visible
	Cost      string `json:"cost"`      // estimate in EUR, for questions and search by meaning
}

type StatsDocument struct {
	ID       ID     `json:"id"`
	Title    string `json:"title"`
	TenantID ID     `json:"tenantId"`
	Date     Date   `json:"date"` // of the filing, the deadline or the document
	Size     int64  `json:"size"`
}
