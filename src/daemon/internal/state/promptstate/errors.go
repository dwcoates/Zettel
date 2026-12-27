package promptstate

import (
	"errors"
	"fmt"
)

// ErrTurnOfAnotherWorkspace refuses a turn record whose id another
// workspace's turn already holds. A turn id is unique across the daemon (the
// turns table's key) and a turn never changes workspace, so the put changes
// nothing rather than moving the turn out from under its workspace.
var ErrTurnOfAnotherWorkspace = errors.New("wsm: the turn id is another workspace's turn")

// ErrTombstoned is returned when a retired held prompt is written to. A
// tombstoned hold never resurrects.
var ErrTombstoned = errors.New("wsm: held prompt is tombstoned")

// ErrHoldRetired is an update to a standing hold that was retired meanwhile:
// the write raced the prompt's drop, delivery or clear, an ordinary schedule
// rather than a resurrection. It is an ErrTombstoned, so every caller that
// tells a retired prompt apart keeps doing so.
var ErrHoldRetired = fmt.Errorf("wsm: the held prompt was retired before the update: %w", ErrTombstoned)

// Valid reports whether the hold kind is one of the declared arms.
func (h HoldKind) Valid() bool { return h >= HoldShutdown && h <= HoldMerge }

// String names a hold kind, for logs and refusals.
func (h HoldKind) String() string {
	switch h {
	case HoldShutdown:
		return "shutdown"
	case HoldReconnect:
		return "reconnect"
	case HoldBuildRefresh:
		return "build_refresh"
	case HoldMerge:
		return "merge"
	default:
		return fmt.Sprintf("hold_kind(%d)", int(h))
	}
}

// Valid reports whether the delivery is one of the declared deliveries.
func (d Delivery) Valid() bool { return d >= DeliveryOrdinary && d <= DeliveryNow }

// String names a delivery, for logs.
func (d Delivery) String() string {
	switch d {
	case DeliveryOrdinary:
		return "ordinary"
	case DeliveryDeferred:
		return "deferred"
	case DeliveryNow:
		return "now"
	default:
		return fmt.Sprintf("delivery(%d)", int(d))
	}
}

// Valid reports whether the classification arm is one of the declared arms.
func (a ClassificationArm) Valid() bool { return a >= ArmClassifying && a <= ArmAfterToolCall }

// String names a classification arm, for logs and refusals.
func (a ClassificationArm) String() string {
	switch a {
	case ArmClassifying:
		return "classifying"
	case ArmInterject:
		return "interject"
	case ArmHoldForTurnEnd:
		return "hold_for_turn_end"
	case ArmUninterruptibleTurn:
		return "uninterruptible_turn"
	case ArmClassificationError:
		return "classification_error"
	case ArmAfterToolCall:
		return "after_tool_call"
	default:
		return fmt.Sprintf("classification_arm(%d)", int(a))
	}
}

// Valid reports whether the turn close is one of the declared arms.
func (c TurnClose) Valid() bool { return c >= CloseCompleted && c <= CloseWithdrawn }

// String names a turn close for a log record; an undeclared close is named by
// its number.
func (c TurnClose) String() string {
	switch c {
	case CloseCompleted:
		return "completed"
	case CloseFailed:
		return "failed"
	case CloseKilled:
		return "killed"
	case CloseOrphaned:
		return "orphaned"
	case CloseAgentDied:
		return "agent_died"
	case CloseFolded:
		return "folded"
	case CloseWithdrawn:
		return "withdrawn"
	default:
		return fmt.Sprintf("close(%d)", int(c))
	}
}
