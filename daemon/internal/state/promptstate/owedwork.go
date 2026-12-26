package promptstate

// OwedStartWork is the work the next start of a workspace's conversation owes.
// Exactly one of its fields is set.
type OwedStartWork struct {
	// Compact asks the start to compact the conversation it resumes (a
	// compacted fork of the queue conversation).
	Compact bool
	// SummaryOf names another conversation of the workspace whose summary the
	// start carries into the one it resumes (the parked bypass conversation
	// plus a compacted summary of the queue conversation).
	SummaryOf string
}
