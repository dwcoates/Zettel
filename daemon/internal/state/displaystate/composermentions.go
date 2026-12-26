package displaystate

import (
	"zettel/daemon/internal/ids"
)

// ComposerMentionKind is what a composer mention names.
type ComposerMentionKind string

// The two kinds, spelled as the table's CHECK spells them.
const (
	// ComposerMentionCommand is a slash command, by name without the slash.
	ComposerMentionCommand ComposerMentionKind = "command"
	// ComposerMentionWorkspace is a workspace, by name.
	ComposerMentionWorkspace ComposerMentionKind = "workspace"
)

// ComposerMention is one name a workspace's final responses mentioned, and
// the instant (epoch ms) the latest response mentioning it settled.
type ComposerMention struct {
	Workspace     ids.WorkspaceID
	Kind          ComposerMentionKind
	Name          string
	MentionedAtMs int64
}
