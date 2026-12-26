package sessionstate

import (
	"zettel/daemon/internal/ids"
)

// PendingFork is a fork the create recorded and the bring-up has not made.
type PendingFork struct {
	// Workspace is the fork.
	Workspace ids.WorkspaceID
	// Parent is the workspace whose conversation it forks.
	Parent ids.WorkspaceID
	// ParentVendorSessionID is the conversation an OWN fork copies (Parent is
	// Workspace), and empty for a fork of another workspace, which forks the
	// conversation that workspace runs.
	ParentVendorSessionID string
	// Transcript is where an own fork of a TRANSCRIPT FILE reads the
	// conversation it copies, and zero for every other fork, whose
	// conversation is filed under its workspace's own directory and root.
	Transcript ForkTranscript
}

// ForkTranscript is where a transcript file's conversation is filed: the
// working directory it ran in and the account root it is filed under
// (account.TranscriptSource).
type ForkTranscript struct {
	Dir         string
	AccountRoot string
}

// IsZero reports whether T names no transcript.
func (t ForkTranscript) IsZero() bool {
	return t == ForkTranscript{}
}

// Own reports whether FORK copies one of its workspace's own conversations.
func (fork PendingFork) Own() bool {
	return fork.ParentVendorSessionID != ""
}

// ForkLineage is one made fork: where its inherited past is read from.
type ForkLineage struct {
	// Workspace is the fork.
	Workspace ids.WorkspaceID
	// Parent is the workspace it was forked from.
	Parent ids.WorkspaceID
	// ParentVendorSessionID is the conversation an OWN fork copied, which the
	// walk continues through; empty for a fork of another workspace, whose
	// walk continues through the conversation that workspace runs. Recorded
	// by ResolveFork from the pending fork, never set by its caller.
	ParentVendorSessionID string
	// ParentBook is the agent the parent's stored history is filed under.
	ParentBook string
	// ThroughMs is the inclusive upper bound, epoch ms, on the places of the
	// parent book's inherited rows.
	ThroughMs int64
	// Uninherited are the parent's turns open at the fork, and those rolled
	// back before it: their rows are not the fork's, wherever they are placed.
	Uninherited []ids.TurnID
}
