package workspaceapi

import (
	"context"
	"errors"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
)

// ForkUse makes use of a fork's point while its parent is held.
type ForkUse func(ctx context.Context, cut *conversationv1.ForkCut) error

// ErrForkRefused wraps every reason a pending fork could not be made: the
// parent has no conversation, its shim cannot name a point, or the child's
// shim refused the fork. The pending fork stands, and the next bring-up tries
// again.
var ErrForkRefused = errors.New("workspace: the fork could not be made")

// ErrForkNothingFinished is the parent's shim answering that its conversation
// holds no finished turn (shim.v1.GetForkPointNothingFinished):
// a fork carries only finished turns, so this one would carry nothing. The
// create asks first (ProbeForkPoint) and refuses on it, before anything is
// made; at a bring-up it wraps ErrForkRefused as every other reason does.
var ErrForkNothingFinished = errors.New("workspace: the fork's parent has no finished turn")

// ErrForkParentMoved is a daemon answering that it does not serve the fork's
// parent: nothing was held or read, and the daemon that does is asked.
var ErrForkParentMoved = errors.New("workspace: the fork's parent is served by another daemon")

// ErrForkPointPassed is a held fork point that no longer bounds the parent's
// finished turns: a fork made through it is not used.
var ErrForkPointPassed = errors.New("workspace: the fork's point no longer stands")

// DefaultForkHoldBound bounds how long a parent stays held for another daemon's
// fork. The hold covers that daemon's ForkSession and two local calls: over the
// 19 forks of the 14 days to 2026-12-24, a hold took 0.38s at the median and
// 1.31s at the worst, so the bound is about 3 times the worst.
const DefaultForkHoldBound = 4 * time.Second
