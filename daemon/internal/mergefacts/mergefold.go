package mergefacts

// MergeFoldOutcome is what became of a reader's fold (the feed's
// SetMergeFold). Its zero value is no outcome, so a caller that switches over it
// fails on one.
type MergeFoldOutcome int

const (
	// MergeFoldKept is a fold the bubble's head now carries. A served
	// workspace's head carries it whether or not its record could be written,
	// as every durable row stands (the feed's encodeDurable); a released
	// workspace's is kept by its record alone.
	MergeFoldKept MergeFoldOutcome = iota + 1
	// MergeFoldNoHead is a row that is not a merge head this daemon holds, or,
	// for a released workspace, one the store does not.
	MergeFoldNoHead
	// MergeFoldStoreFailed is a released workspace's fold that was not kept
	// because the store could not be read or written. The feed has recorded
	// the failure at ERROR with its cause, so a caller records it no more.
	MergeFoldStoreFailed
)
