package deployapi

import (
	"errors"
	"fmt"
)

// ErrNothingScheduled is Cancel's refusal when no schedule is in force. It is
// UpdateShutdownScheduleError.nothing_scheduled.
var ErrNothingScheduled = errors.New("drain: nothing is scheduled to cancel")

// HandoverAcceptance is a handover that was ACCEPTED and is under way. It is
// not a completion: every transfer waits on its workspace's freeness unless
// the handover was forced.
type HandoverAcceptance struct {
	// Workspaces is how many workspaces the handover transfers.
	Workspaces int
	// Busy is how many of them were NOT free at acceptance.
	Busy int
	// Forced reports that the transfers do not wait.
	Forced bool
}

// Participants is one workspace's stream occupancy. The HOST side is Emacs,
// which is singular. The WEB side is one slot however many webviews are open:
// the ruling is that the reloaded page's first AdoptWebWorkspace, from any
// connection, satisfies it.
type Participants struct {
	// Host reports whether a WatchHostWorkspace stream is held.
	Host bool
	// Web reports whether a WatchWebWorkspace stream is held.
	Web bool
}

// Count is how many adoption calls the pair owes.
func (p Participants) Count() int {
	n := 0
	if p.Host {
		n++
	}
	if p.Web {
		n++
	}
	return n
}

var (
	// ErrNoTransferAnnounced is the ORDINARY answer on every non-handover boot:
	// no transfer was announced for this workspace.
	ErrNoTransferAnnounced = errors.New("rollout: no transfer was announced for this workspace")
	// ErrParticipantNotExpected is a caller whose stream was not open at
	// announcement.
	ErrParticipantNotExpected = errors.New("rollout: this participant's stream was not open at announcement")
	// ErrNotYetAdopted is answered while adoption is still in progress.
	ErrNotYetAdopted = errors.New("rollout: this workspace is not adopted yet")
	// ErrTransferredAway answers an adopt call made on the daemon that HANDED
	// the workspace to a successor: the rendezvous it joins is the
	// successor's, so the caller is lagging and is pointed onward at once.
	ErrTransferredAway = errors.New("rollout: this daemon handed the workspace to a successor; adopt it there")
	// ErrReclaimed settles a rendezvous whose workspace the incumbent took
	// back: its adoption window expired, or its transfer failed.
	ErrReclaimed = errors.New("rollout: the incumbent took this workspace back; it is not being handed over")
	// ErrNotNewest refuses a workspace an older daemon would move here while
	// this daemon is handing over itself: a newer daemon serves the state
	// root, and the caller moves the workspace there instead.
	ErrNotNewest = errors.New("rollout: this daemon is handing over itself, so it is no longer the newest")
)

// AttemptFailedError answers a participant whose wait ended with an adoption
// attempt that failed while the daemon goes on retrying it (retryAdoption). It
// IS an ErrNotYetAdopted: the workspace is not adopted yet and will be, so the
// caller asks again. CAUSE is the attempt's own failure, for the record.
//
// Answered as the bare failure, the attempt read as an rpc that broke: on
// 2026-12-23 13:54:02 two pages took it as final and closed their streams for
// good, half a second before the daemon's first retry adopted both workspaces.
type AttemptFailedError struct {
	Cause error
}

func (e *AttemptFailedError) Error() string {
	return fmt.Sprintf("%v: an adoption attempt failed and is retried: %v", ErrNotYetAdopted, e.Cause)
}

// Unwrap names both what the answer is and why.
func (e *AttemptFailedError) Unwrap() []error { return []error{ErrNotYetAdopted, e.Cause} }
