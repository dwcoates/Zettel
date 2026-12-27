package deployapi

import (
	"fmt"
)

// ErrMidWorkRefused is a successor's refusal of a mid-work adoption it cannot
// make safely: the adopted shim is from before the contract a mid-work
// adoption relies on (it reported no build, or it never re-announced its
// session facts). The incumbent takes the workspace back and transfers it
// again at FREENESS, which is never unsafe. It is a not_yet_adopted answer to
// a participant, whose retry lands on that later transfer.
var ErrMidWorkRefused = fmt.Errorf("rollout: the adopted shim cannot be adopted mid-work; the incumbent transfers the workspace at freeness instead: %w", ErrNotYetAdopted)
