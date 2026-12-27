package workspacestate

// The standings a workspace is counted under (WorkspaceCount.Standing): a
// closed workspace is closed whether or not it is also backlogged.
const (
	StandingOpen       = "open"
	StandingBacklogged = "backlogged"
	StandingClosed     = "closed"
)

// WorkspaceCount is how many of the roster's members (listRosterMembers) one
// repository holds in one standing.
type WorkspaceCount struct {
	// Repository is the repository's name, the zettel home's included.
	Repository string
	// Standing is StandingOpen, StandingBacklogged or StandingClosed.
	Standing string
	Count    int
}
