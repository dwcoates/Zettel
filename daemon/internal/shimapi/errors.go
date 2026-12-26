package shimapi

import (
	"errors"
	"fmt"
)

// ErrStandingDown refuses a spawn on a supervisor that has already begun
// standing its processes down. It is the LATCH the immediate shutdown's sweep
// sets, and it exists because a sweep alone is not enough: a bring-up that had
// not yet reached cmd.Start when the sweep took its snapshot would start a
// shim the sweep had already walked past, and this daemon is the only thing
// that would ever know that process existed. The prompt behind such a spawn is
// not lost -- it is durably HELD before the bring-up begins, and the next
// daemon restores it -- so the refusal costs a restart, never work.
var ErrStandingDown = errors.New("shimclient: the supervisor is standing down; no new shim may be spawned")

// ErrDetached is returned by a supervision verb on a client that has already
// handed its process over. A detached client supervises nothing.
var ErrDetached = errors.New("shimclient: client is detached")

// StreamOpenError is a REFUSED stream open. A Connect error on a Watch open is
// this error from the Watch call — never a stream that fails on first Recv.
type StreamOpenError struct {
	// Procedure is the rpc whose stream could not be opened.
	Procedure string
	// Err is the transport's or the shim's refusal.
	Err error
}

func (e *StreamOpenError) Error() string {
	return fmt.Sprintf("shimclient: %s stream refused: %v", e.Procedure, e.Err)
}

// Unwrap yields the refusal, so a caller can classify it.
func (e *StreamOpenError) Unwrap() error { return e.Err }

// BringUpDeathError ends a bring-up because the process DIED. It carries the
// exit decoding and the stderr ring, which is why bring-up never needs a
// timeout to explain itself.
type BringUpDeathError struct {
	// Exit is the decoded exit plus the stderr evidence.
	Exit ExitInfo
}

func (e *BringUpDeathError) Error() string {
	return fmt.Sprintf("shimclient: shim died during bring-up: pid=%d code=%d signal=%q stderr=%q",
		e.Exit.PID, e.Exit.Code, e.Exit.Signal, e.Exit.Stderr)
}

// Unwrap names a death the supervisor's own stand-down sweep caused as
// ErrStandingDown: a spawn the sweep killed mid bring-up is the same refusal a
// spawn asked for after the sweep gets, and its caller tells the daemon's
// departure from a shim that genuinely would not come up by that.
func (e *BringUpDeathError) Unwrap() error {
	if e.Exit.Attribution != nil && e.Exit.Attribution.Actor == ActorStandDown {
		return ErrStandingDown
	}
	return nil
}
