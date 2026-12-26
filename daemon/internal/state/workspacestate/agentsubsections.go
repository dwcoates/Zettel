package workspacestate

import (
	"errors"
)

// ErrNoOpenConstituent refuses an agent-created subsection none of whose
// members is open: it would be removed by the very write that created it.
// Nothing is written.
var ErrNoOpenConstituent = errors.New("wsm: an agent-created subsection would have no open workspace")
