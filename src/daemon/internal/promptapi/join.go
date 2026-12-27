package promptapi

import (
	"errors"
)

// ErrNoTurnToJoin is the SHIM's own refusal of a prompt sent to join the
// running turn because no turn is open there to join
// (StartTurnFailure.no_turn_to_join): the running turn already left the shim
// and its terminal is on its way. The sender's typed refusal answers errors.Is
// against it, and the prompt is held for the running turn's end exactly as
// under ErrAskOpen.
var ErrNoTurnToJoin = errors.New("promptqueue: the shim holds no turn to join")
