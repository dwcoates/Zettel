package wsm

// NewSummaryID mints the name of one summary asked of a shim
// (shim.v1.SummarizeConversationRequest.summary_id).
func NewSummaryID() string { return mint() }
