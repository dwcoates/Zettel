package landedbranch

import "zettel/shared/ids"

// expiredRefPrefix is where the preservation commit of an expired worktree
// that IS A WORKSPACE'S lives, under the workspace's id: the id outlives the
// worktree, so a reopen finds what the expiry preserved (PreservedRefs).
const expiredRefPrefix = "refs/zettel/expired/"

// PreservedRefs is the prefix every preservation of WS's expired worktree
// lives under, for `for-each-ref`. The Resource Manager's expiry writes there
// and the daemon's reopen reads there.
func PreservedRefs(ws ids.WorkspaceID) string {
	return expiredRefPrefix + string(ws) + "/"
}
