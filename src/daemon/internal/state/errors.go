package state

import (
	"errors"
	"fmt"
)

// ErrNotFound is returned when a lookup names a record that does not exist.
// It is never softened into a zero value: an unknown id is a refusal.
var ErrNotFound = errors.New("wsm: not found")

// ErrReadOnly is returned by every write on a handle opened with
// OpenReadOnly. The read-only mode is guaranteed to change nothing, so the
// refusal happens before any statement is prepared.
var ErrReadOnly = errors.New("wsm: handle is read-only")

// DecodeError fails a WHOLE load because one row could not be decoded. Reads
// are all-or-nothing: a corrupt row never degrades into a partial list or a
// fabricated default, so this error names the table and the row that failed.
type DecodeError struct {
	// Table is the table the bad row lives in.
	Table string
	// Row is the row's primary key, as text.
	Row string
	// Field is the column that could not be decoded, empty when the row failed
	// as a whole.
	Field string
	// Err is the underlying cause.
	Err error
}

// Error implements error.
func (e *DecodeError) Error() string {
	if e.Field != "" {
		return fmt.Sprintf("wsm: decode %s row %q field %q: %v", e.Table, e.Row, e.Field, e.Err)
	}
	return fmt.Sprintf("wsm: decode %s row %q: %v", e.Table, e.Row, e.Err)
}

// Unwrap exposes the cause.
func (e *DecodeError) Unwrap() error { return e.Err }
