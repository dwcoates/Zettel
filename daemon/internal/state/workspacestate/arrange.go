package workspacestate

import (
	"errors"
)

// ErrBlankSubsectionName refuses a subsection name that is empty or only
// whitespace. Nothing is written.
var ErrBlankSubsectionName = errors.New("wsm: a subsection name is blank")
