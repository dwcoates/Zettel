package wsm

import (
	"errors"
	"fmt"
)

// ErrMergeAheadReturned refuses to take a merge off its queue for its merge
// ahead not landing (MergeLeftAheadDidNotLand) when its entry records no such
// departure: the merge ahead was requeued, and the entry waits on it again.
var ErrMergeAheadReturned = errors.New("wsm: the merge ahead stands in the queue again")

// LayoutError refuses a database file whose layout version this build cannot
// interpret. It is NOT the ordinary answer to a version mismatch: a file
// stamped OLDER is migrated forward (see migrate.go), because the workspace
// state is the user's data. This refusal is what is left over — a file stamped
// NEWER, which a downgrade would silently strip, and a file so old that no
// chain of migrations in this build reaches it.
type LayoutError struct {
	// Path is the database file that was refused.
	Path string
	// File is the layout version stamped in the file.
	File int
	// Binary is the layout version this build writes.
	Binary int
	// Reason says why this particular layout could not be interpreted, so the
	// message a person reads names the actual obstacle rather than the
	// mismatch they can already see.
	Reason string
}

// Error implements error.
func (e *LayoutError) Error() string {
	rel := "older than"
	if e.File > e.Binary {
		rel = "newer than"
	}
	reason := e.Reason
	if reason == "" {
		reason = "this build cannot interpret it"
	}
	return fmt.Sprintf("wsm: database %q has layout version %d, %s this build's %d; %s", e.Path, e.File, rel, e.Binary, reason)
}

// MigrationError refuses an open because a migration step failed. The step ran
// in one transaction, so the file is exactly as it was before the step; Backup
// names the copy taken before ANY step ran, so a person has somewhere to go
// back to even if the file is later touched by something else.
type MigrationError struct {
	// Path is the database being migrated.
	Path string
	// From is the layout version the file carried when the open began.
	From int
	// To is the layout version the failing step was carrying it to.
	To int
	// Backup is the pre-migration copy of the file.
	Backup string
	// Err is the underlying cause.
	Err error
}

// Error implements error.
func (e *MigrationError) Error() string {
	return fmt.Sprintf("wsm: migrating database %q from layout version %d to %d failed and was rolled back: %v; the file still stands at layout %d and a pre-migration copy is at %q",
		e.Path, e.From, e.To, e.Err, e.From, e.Backup)
}

// Unwrap exposes the cause.
func (e *MigrationError) Unwrap() error { return e.Err }
