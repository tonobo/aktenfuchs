package model

import "regexp"

// Values of DocumentFilter.Shared.
const (
	SharedWithMe = "with_me"
	SharedByMe   = "by_me"
)

var amount = regexp.MustCompile(`^-?[0-9]{1,15}(\.[0-9]{1,6})?$`)

// DocumentFilter selects documents. Zero fields do not filter, except that the
// trash is left out unless Status asks for it. db.DocumentWhere turns it into
// SQL, so that lists, search, chat and statistics mean the same.
type DocumentFilter struct {
	Status        DocStatus
	Tenant        ID   // owner
	Tags          []ID // all of them, confirmed
	Correspondent ID   // or the same name at another owner
	Category      ID   // the viewer's own category wins over the owner's
	From, To      Date // document date, else the day it was added; inclusive
	AmountMin     string
	AmountMax     string
	MIME          string // prefix, e.g. image/
	Source        SourceKind
	Own           bool   // only of the viewer's tenants, nothing that others share
	Shared        string // SharedWithMe, SharedByMe
	AI            AIPolicy
	ForAI         bool // only what the AI that answers may see
	AIClosed      []ID // owners who keep to another AI
	IDs           []ID // if not nil, only these

	Sort string // added (default), date, title, amount; used by lists
	Dir  string // desc (default), asc
}

// ValidAmount reports whether s is a plain decimal such as 89.90.
func ValidAmount(s string) bool { return amount.MatchString(s) }
