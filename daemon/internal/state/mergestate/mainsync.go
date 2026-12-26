package mergestate

import (
	"time"
)

// This file is the durable half of the MAIN SYNC's telling
// (internal/mainsync): the one failure of each repository's fast-forward its
// main workspace was last told, so the same failure found by the next sweep,
// or after a restart, is not told again. Its table is part of layout 96
// (pullRequestsDDL).

// MainSyncTold is the failure a repository's main workspace was last told.
type MainSyncTold struct {
	// UpstreamSHA is the upstream commit the failed fast-forward was to
	// reach.
	UpstreamSHA string
	// Cause names the failure's kind ("diverged", "local_changes",
	// "git_failed").
	Cause string
	At    time.Time
}
