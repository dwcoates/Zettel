package displaystate

// ComposerSelectionKind is the completion a composer selection was taken from.
type ComposerSelectionKind string

// The three kinds, spelled as the table's CHECK spells them.
const (
	// ComposerSelectionCommand is a slash command, by name without the slash.
	ComposerSelectionCommand ComposerSelectionKind = "command"
	// ComposerSelectionWorkspace is a workspace, by name.
	ComposerSelectionWorkspace ComposerSelectionKind = "workspace"
	// ComposerSelectionChannel is a Slack channel, by name without the hash.
	ComposerSelectionChannel ComposerSelectionKind = "channel"
)

// Known reports whether K is one of the three kinds.
func (k ComposerSelectionKind) Known() bool {
	return k == ComposerSelectionCommand || k == ComposerSelectionWorkspace || k == ComposerSelectionChannel
}

// ComposerSelection is one candidate the reader took, and the instant (epoch
// ms, stamped by the daemon) it was last taken.
type ComposerSelection struct {
	Kind         ComposerSelectionKind
	Name         string
	SelectedAtMs int64
}
