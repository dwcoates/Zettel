package viewapi

// THE SENDER'S END OF A PROMPT ITS AGENT SENT ANOTHER WORKSPACE. The daemon
// takes the send itself (zettel.v1.SubmitPrompt naming `sent_by`), so it
// draws the sent row in the sender's root feed at that moment, headed by the
// recipient workspace's name then a right arrow, as a send reaching another
// workspace is (sentToPeerSession), or by every recipient's name when the one
// send went to several (sentToWorkspaces). The row is DURABLE, so a restart draws it
// where it stood, and it carries NO turn: it is the daemon's record of the
// send, and a durable row stamped with a turn would keep that turn's working
// wave after the turn ended.

// SentFate is how an agent-sent prompt fared, as the sender's row states it.
type SentFate struct {
	// Queued reports the prompt was held behind the recipient's running work.
	Queued bool
	// Refused, when set, is the daemon's sentence for why the send was
	// refused; nothing reached the recipient.
	Refused *string
}

// SentTo is one workspace an agent's prompt was put to: its workspace name, and
// how the send fared there.
type SentTo struct {
	Name string
	Fate SentFate
}
