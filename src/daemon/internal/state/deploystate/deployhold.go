package deploystate

import (
	"time"
)

// DeployHold is one repository's hold on its deploy stage
// (zettel.v1.UpdateDeployHold): while Held, a deploy into the repository
// runs its pre_deploy stage, skips its deploy hook and records the skip.
type DeployHold struct {
	// Held reports whether the repository's deploy stage is held.
	Held bool
	// Since is when the hold began; zero when not held.
	Since time.Time
	// Skipped is how many deploys skipped their deploy hook since it began.
	Skipped int
}
