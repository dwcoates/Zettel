package promptstate

// OwedRevision is one revised final response the workspace's agent has yet to
// be told of.
type OwedRevision struct {
	// Unit is the response's activity unit (conversation.v1.AgentActivityId).
	Unit string
	// Original is the response as the agent wrote it.
	Original string
	// Revised is what the response says now.
	Revised string
	// OwedAtNs is when the latest revision of it landed, epoch ns: the order
	// a prompt tells them in.
	OwedAtNs int64
}
