package viewapi

// A CARD ASKED ABOUT. Every card the feed draws carries a question-mark
// control (endpoint_ask_about_response.proto), so the question about it must
// be able to quote any card on any of the workspace's feeds: the root feed,
// a subagent's, a merge's, a shell's.

// CardKind is what a quoted card is, so the question's preamble can say so.
type CardKind int

const (
	// CardResponse is a landed response bubble of the agent's.
	CardResponse CardKind = iota
	// CardPrompt is a prompt bubble: a user's, or one agent's to another.
	CardPrompt
	// CardRow is every other card, quoted as the row it was drawn from.
	CardRow
)

// CardText is one card as a question quotes it.
type CardText struct {
	// Kind is what the card is.
	Kind CardKind
	// Arm is the FeedRow arm the card was drawn from (`activity`,
	// `permission`, ...), with the activity's unit for an activity row
	// (`activity.simple_tool_call`), so the preamble can name the card.
	Arm string
	// Text is the quoted card: a bubble's markdown verbatim, every other
	// card's row as multi-line protojson.
	Text string
}
