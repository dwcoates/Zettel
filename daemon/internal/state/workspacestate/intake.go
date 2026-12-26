package workspacestate

import (
	"zettel/daemon/internal/ids"
)

// IntakeCard is the feed card a `?` question's intake workspace was made for:
// the card's row on the feed of the workspace that asked.
type IntakeCard struct {
	Asker ids.WorkspaceID
	Row   string
}

// CardAddressees is what already addresses one feed card's `?` questions.
type CardAddressees struct {
	// Work is the newest open workspace an intake made for the card asked
	// to be created (its requested_by), never itself an intake workspace;
	// nil when none is open.
	Work *ids.WorkspaceID
	// OpenIntake is the newest of the card's intake workspaces still open,
	// nil when every one has been retired.
	OpenIntake *ids.WorkspaceID
}
