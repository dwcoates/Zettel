package workspaceapi

import (
	"fmt"
)

// Originator is the kind of workspace a hook list is for, decided only by who
// created the workspace (zettel.v1.WorkspaceOriginator).
type Originator int

// The kinds. THE ZERO VALUE IS NO KIND: every creator states its originator,
// so a create that left it unset is a defect, never a default.
const (
	// OriginatorUserOrWorkspace is a workspace the user or another
	// workspace created.
	OriginatorUserOrWorkspace Originator = iota + 1
	// OriginatorEmojiAck is a workspace the Slack emoji-ack system created.
	OriginatorEmojiAck
)

// String is the kind's key in the config file, and its spelling in records.
func (o Originator) String() string {
	switch o {
	case OriginatorUserOrWorkspace:
		return "user_or_workspace"
	case OriginatorEmojiAck:
		return "emoji_ack"
	}
	panic(fmt.Sprintf("lifecycleconfig: no originator %d", int(o)))
}
