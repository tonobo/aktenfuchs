package model

// Shared vocabulary of docs/api.md. The UI has a text for exactly these values.
const (
	StepProcess  = "process"
	StepDecrypt  = "decrypt"
	StepOCR      = "ocr"
	StepClassify = "classify"
	StepEmbed    = "embed"

	ProblemPDFEncrypted  = "pdf_encrypted"
	ProblemPDFBroken     = "pdf_broken"
	ProblemEmpty         = "empty"
	ProblemUnsupported   = "unsupported"
	ProblemAIUnavailable = "ai_unavailable"
	ProblemAINotAllowed  = "ai_not_allowed" // waits for the permission, goes on by itself
	ProblemAICap         = "ai_cap"         // waits for the next month or a higher cap
	ProblemAIOwn         = "ai_own"         // waits for the own AI of the tenant
	ProblemOCRFailed     = "ocr_failed"
	ProblemProcessing    = "processing_failed" // may work later, tried again
	ProblemTooDemanding  = "too_demanding"     // the server stopped at it twice

	ProblemPagesLeft = "pages_left" // too many to recognize without being asked

	// The mail or archive was kept because a part of it did not become a
	// document.
	ProblemLeftEncrypted   = "left_encrypted"
	ProblemLeftLimit       = "left_limit"
	ProblemLeftBroken      = "left_broken"
	ProblemLeftUnsupported = "left_unsupported"
	ProblemLeftOffice      = "left_office" // with a password; there is no way to open it here

	ReasonNamedPerson   = "named_person"
	ReasonLowConfidence = "low_confidence"
	ReasonTagShares     = "tag_shares"
	ReasonOtherChannel  = "other_channel"
	ReasonDuplicate     = "duplicate" // the copy is shared, see app_duplicate_gives
	ReasonNewOwner      = "new_owner" // whose tag or channel is shared

	TipDeadlinesWeek     = "deadlines_week"
	TipMissingAttachment = "missing_attachment" // count
	TipShareSuggested    = "share_suggested"    // title, name
	TipHandoverWaiting   = "handover_waiting"   // count
	TipStacksFound       = "stacks_found"       // count
	TipDuplicatesFound   = "duplicates_found"   // count
	TipInboxWaiting      = "inbox_waiting"      // count
	TipChannelError      = "channel_error"      // name
	TipChannelLogin      = "channel_login"      // name
	TipAICapNear         = "ai_cap_near"        // 80 % of the own cap for AI
	TipAICapReached      = "ai_cap_reached"
	TipAIOwnProblem      = "ai_own_problem" // the own account does not work; count of documents
	TipAIMoved           = "ai_moved"       // name of the other admin, archives whose documents go to another AI now
	TipAITotalNear       = "ai_total_near"  // of the installation, for its admins
	TipAITotalReached    = "ai_total_reached"
	TipAccountWaiting    = "account_waiting" // count, for instance admins
	TipArchiveManaged    = "archive_managed" // names of those who are in the own archive as well

	HistoryCreated          = "created"
	HistoryFiled            = "filed"
	HistoryUnfiled          = "unfiled"
	HistoryUpdated          = "updated"
	HistoryTrashed          = "trashed"
	HistoryJoined           = "joined"        // it became a part of a stack
	HistoryMadeOf           = "made_of"       // the stack itself
	HistoryApart            = "apart"         // it is no part any more
	HistoryDuplicateOf      = "duplicate_of"  // it stands behind another one now
	HistoryHasDuplicate     = "has_duplicate" // the other one
	HistoryNoDuplicate      = "no_duplicate"  // of both, when that ended
	HistoryRestored         = "restored"
	HistoryMoved            = "moved"
	HistoryShared           = "shared"
	HistoryUnshared         = "unshared"
	HistoryFactsChanged     = "facts_changed"
	HistoryPagesChanged     = "pages_changed"
	HistoryPolicyChanged    = "policy_changed"
	HistoryHandoverOffered  = "handover_offered"
	HistoryHandoverAccepted = "handover_accepted" // written by app_accept_handover
	HistoryHandoverDeclined = "handover_declined"
	HistoryReprocessed      = "reprocessed"
	HistoryOriginAdded      = "origin_added"
	HistoryUnlocked         = "unlocked"
)
