package sessionstate

import (
	"slices"

	"zettel/daemon/internal/dlog"
	idspkg "zettel/daemon/internal/ids"
)

// ServingRelease is one serving row ReleaseOthersServing or ReleaseEndedServing
// cleared: the workspace, and the instance its row named.
type ServingRelease struct {
	Workspace idspkg.WorkspaceID
	Instance  idspkg.InstanceID
}

// ReleasedServingContext is the log context of a release of other instances'
// serving rows: how many rows, their workspaces, and the distinct instances
// they named. The cold boot's release and the takeover's record it alike.
func ReleasedServingContext(released []ServingRelease) dlog.Context {
	workspaces := make([]string, 0, len(released))
	instances := make([]string, 0, len(released))
	for _, r := range released {
		workspaces = append(workspaces, string(r.Workspace))
		if !slices.Contains(instances, string(r.Instance)) {
			instances = append(instances, string(r.Instance))
		}
	}
	return dlog.Context{"released": len(released), "workspaces": workspaces, "gone_instances": instances}
}

// ServingClaim is the answer of ClaimUnownedServing and of
// ClaimUnownedServingEvenFinished.
type ServingClaim struct {
	// Claimed reports that the claim stands: the row names the claimant.
	Claimed bool
	// Holder is the other instance that serves the workspace, empty when none
	// does.
	Holder idspkg.InstanceID
	// Finished reports that the workspace is finished. ClaimUnownedServing
	// claims no such workspace, whose finish freed the row.
	Finished bool
}
