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
