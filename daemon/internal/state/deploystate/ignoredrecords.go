package deploystate

import (
	"strings"
	"time"
)

// IgnoredRecordKind is one kind of log record the deploy checks leave out.
type IgnoredRecordKind struct {
	// Operation is the record's operation, exactly. Required.
	Operation string
	// MessageContains is text the record's message must hold, or empty for
	// every record of the operation.
	MessageContains string
	// Why says why a record of this kind is no problem a deploy caused.
	Why string
	// AddedAt is when the kind was recorded.
	AddedAt time.Time
}

// Matches reports whether a record of OPERATION saying MESSAGE is of this
// kind.
func (k IgnoredRecordKind) Matches(operation, message string) bool {
	return operation == k.Operation && strings.Contains(message, k.MessageContains)
}
