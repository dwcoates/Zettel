package mergeapi

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
)

// DirectLanding is land-direct.sh's report of a landing it made.
type DirectLanding struct {
	// Repository is the repository landed on.
	Repository RepositoryScope
	// Branch is the branch it landed.
	Branch string
	// Head is the main branch's commit once it was done.
	Head string
	// Caller is the workspace whose landing it was, empty when no workspace
	// ran the script.
	Caller ids.WorkspaceID
}

// LandingsWindow is one repository's landings in a window.
type LandingsWindow struct {
	// Repository is the repository read.
	Repository workspacestate.Repository
	// ThroughQueue are the landings its merge queue made, oldest first.
	ThroughQueue []mergestate.MergeLanding
	// Otherwise are every other landing on its main branch, oldest first.
	Otherwise []mergestate.MergeLanding
	// RecordingBegan is when the daemon began recording landings.
	RecordingBegan time.Time
}
