package workspacestate

import (
	"time"
)

// QueueLabel is the word the sidebar draws a workspace's merge at work with.
type QueueLabel struct {
	Word string
	// Since is when the workspace was last given the word: what its row's
	// timer counts from.
	Since time.Time
}
