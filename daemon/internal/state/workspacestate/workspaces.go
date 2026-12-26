package workspacestate

import (
	"strings"

	"zettel/daemon/internal/ids"
)

// OriginatorEmojiAck is the stored spelling of the emoji-ack originator
// (lifecycleconfig.OriginatorEmojiAck.String()), which emojiAckColumn matches.
const OriginatorEmojiAck = "emoji_ack"

// vacatedDirMark joins a landed row's former directory to its id in the
// directory it is moved to (VacatedDir). A colon never appears in a git
// branch name, so no name a create is given derives a directory holding it.
const vacatedDirMark = ":landed-"

// VacatedDir answers the directory a LANDED workspace's row moves to when a
// create claims the directory it held, DIR (RegisterWorkspace): unique to
// the row, and never a directory any create derives (vacatedDirMark).
func VacatedDir(dir string, id ids.WorkspaceID) string {
	return dir + vacatedDirMark + string(id)
}

// IsVacatedDir reports whether DIR is one VacatedDir answered: the row was
// moved off its directory, which a later workspace now holds.
func IsVacatedDir(dir string) bool {
	return strings.Contains(dir, vacatedDirMark)
}

// Registry is every workspace and every repository, read as ONE snapshot
// (ReadRegistry). Read apart, a repository and its first workspace
// registered between the two reads left the workspace naming a repository
// the list did not hold (2026-11-22, FindWorkspaces on a shared test daemon).
type Registry struct {
	Workspaces   []Workspace
	Repositories []Repository
}
