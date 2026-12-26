package mergeapi

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
)

// DeployJudgment is how the deploy that carried its landings ended.
type DeployJudgment struct {
	// Repo is the checked repository's queue key.
	Repo mergestate.RepoKey
	// Landed are the workspaces whose landings the deploy carried.
	Landed []ids.WorkspaceID
	// Deployed reports that the build carrying them runs. False is a rollout
	// that stopped short, or a check released as escalated whose deploy's
	// ending was never recorded.
	Deployed bool
	// Outcome is how the deploy ended (deploystate.DeployEnding), or how its check did
	// (DeployCheck*) when no ending was recorded.
	Outcome string
}
