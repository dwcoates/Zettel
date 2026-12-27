package deploystate

import (
	"time"
)

// ProblemKey names one group of warnings or errors: its operation and
// message, as the log reader groups them.
type ProblemKey struct {
	Operation string
	Message   string
}

// DeployProblem is one problem a repository's deploy checks keep.
type DeployProblem struct {
	Key ProblemKey
	// OpenedAt is when it was first dispatched or escalated.
	OpenedAt time.Time
	// FixedAt is when the lead's fix of it deployed, nil while the
	// lead is at work on it.
	FixedAt *time.Time
	// Findings is every statement the lead gave of it, oldest first.
	Findings string
	// Fixes is how many of the lead's fixes of it deployed: a problem that comes
	// back after more than two is the user's (owner ruling, 2026-11-16).
	Fixes int
}

// WindowClass is how a check's window found one group against the problems
// the repository keeps.
type WindowClass string

const (
	// WindowNew is a group the span before the window did not hold, and no
	// problem names.
	WindowNew WindowClass = "new"
	// WindowSeenBefore is a group the span before held, which no problem
	// names: an old problem the lead never took on.
	WindowSeenBefore WindowClass = "seen_before"
	// WindowOwned is a group a problem names that the lead is still at
	// work on.
	WindowOwned WindowClass = "owned"
	// WindowRecurred is a group a problem names whose fix deployed: the fix
	// did not end it.
	WindowRecurred WindowClass = "recurred"
)

// CheckWindow is the window of logs a check's intake was told: from Start,
// where the repository's previous check read to, through Through, and its
// groups as the intake was told them.
type CheckWindow struct {
	Start   time.Time
	Through time.Time
	Groups  []WindowGroup
}

// WindowGroup is one group of a check's window, as the intake was told it.
type WindowGroup struct {
	Operation string      `json:"operation"`
	Message   string      `json:"message"`
	Class     WindowClass `json:"class"`
	// Fixes is how many fixes of the group's problem deployed, for an owned
	// or recurred group.
	Fixes int `json:"fixes,omitempty"`
}
