package sessionstate

import (
	conversationv1 "zettel/proto/conversation/v1"
)

// ContextUsageRecord is a workspace's last-known context fact: Usage is the
// last reading, or Cut reports a cut has discarded it with no fresh reading
// since. Exactly one holds.
type ContextUsageRecord struct {
	// Usage is the vendor's last get_context_usage answer, nil when Cut.
	Usage *conversationv1.SessionContextUsage
	// Cut reports a context cut stands with no fresh reading.
	Cut bool
	// BankedTokens is the context every earlier cut discarded, summed: the
	// part of the workspace's total session context the live context is not.
	BankedTokens int64
}
