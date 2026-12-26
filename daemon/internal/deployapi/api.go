package deployapi

import (
	"context"
	"errors"
	"fmt"
	"time"

	"zettel/daemon/internal/bounce"
	conversationv1 "zettel/proto/conversation/v1"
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

// ErrNoLiveSession is the stand's answer when the workspace has no shim this
// daemon can address. It is a STATE, not a fault: nothing is up to stand down,
// so the sweep defers the workspace at debug rather than reporting a failure
// against a session that does not exist.
//
// The sweep skips such a workspace before it ever sends the directive
// (Stand.Serving above), so this arm is the RACE — a session that went away
// between the selection and the call. It is typed rather than matched on its
// text because the sweep's other directive failures, a wedged shim and a dead
// transport among them, must keep reaching the ERROR arm.
var ErrNoLiveSession = errors.New("the workspace has no live session")

// ErrSessionLive is the stand's answer when an UNFORCED KillSession was
// refused because work is live in the session. The shim is the sole authority
// on stand-down, so the refusal is honored: the shim keeps serving, nothing is
// stopped, and the sweep defers the park to a later pass. Hibernate refuses
// over the same judgement, so this is the race of work going live between the
// two calls.
var ErrSessionLive = errors.New("the shim refused the unforced stand-down: work is live in the session")

// RelaunchReason names why the bounce engine was invoked. The engine is one
// path; the reason is what the log and the hold record say.
type RelaunchReason string

// WaitsBehindAMerge reports whether an unforced bounce for this reason waits
// for a merge holding the workspace to release it, rather than ending the
// merge's run: true for the replacements nothing is waiting on (a stale build,
// a stale skill set), which owe the session only a fresher process.
func (r RelaunchReason) WaitsBehindAMerge() bool {
	return r == ReasonBuildStale || r == ReasonSkillsChanged || r == ReasonRename
}

// CarriesWork reports whether a bounce for this reason may hand the session's
// running work to its fresh shim instead of waiting for it to end: true for the
// replacements that want only a fresher shim process. Every other reason wants
// what the vendor process holds gone too (its skills, its account, its
// directory, its dead query), and only its end gives that.
func (r RelaunchReason) CarriesWork() bool {
	return r == ReasonBuildStale || r == ReasonShimLogCeiling
}

// MovesFirst reports whether the bounce moves the workspace before its
// replacement shim is spawned: a rename's move, which changes the directory
// the shim is spawned in, so it stands the old shim down first and
// prelaunches only once the workspace stands where it moved.
func (r RelaunchReason) MovesFirst() bool {
	return r == ReasonRename
}

// The bounce reasons.
const (
	// ReasonBuildStale is the build-staleness bounce: the shim reports a build
	// that is not the installed bundle's.
	ReasonBuildStale RelaunchReason = "build_stale"
	// ReasonSkillsChanged is a session whose vendor's skill set went stale on
	// disk (conversation.v1.SessionSkillsChanged): the vendor loads its skills
	// once, at its start, so only a new process loads the current set.
	// Unforced, like a stale build, it waits for the session's next idle point.
	ReasonSkillsChanged RelaunchReason = "skills_changed"
	// ReasonRestartVerb is an operator's RestartWorkspace.
	ReasonRestartVerb RelaunchReason = "restart_verb"
	// ReasonShimLogCeiling is dlog forcing a process roll after shim.log
	// reached its hard ceiling.
	ReasonShimLogCeiling RelaunchReason = "shim_log_hard_ceiling"
	// ReasonQueryDied is a session whose vendor query died: nothing in the
	// shim restarts a query it lost, so the daemon replaces the shim, and the
	// replacement's resume brings the session back.
	ReasonQueryDied RelaunchReason = "query_died"
	// ReasonHandoverTransfer is a workspace handed to a successor daemon. It is
	// a bounce of what SERVES the workspace (the daemon), not of its shim, and
	// it keeps the workspace drained on this daemon afterwards.
	ReasonHandoverTransfer RelaunchReason = "handover_transfer"
	// ReasonRename is a rename's move (zettel.v1.SetWorkspaceName): the
	// workspace's branch and worktree directory move with its name, which
	// needs its shim down. Unforced, it waits for the session's freeness,
	// and behind a merge holding the workspace.
	ReasonRename RelaunchReason = "rename"
)

// HeldMove is the move a rename owes a workspace, whose directory is held for it.
type HeldMove struct {
	// Apply runs the move; none owed is nothing to do.
	Apply func(ctx context.Context) error
	// Release lets the directory go.
	Release func()
}

// Ask is what a deploy asks of a handover or a layout restart.
type Ask struct {
	// Force moves every workspace at once, ending running turns.
	Force bool
	// DeployStartedAt is when the asking deploy began. REQUIRED: the
	// manifest carries it to the successor, which times the whole deploy
	// from it once it has taken over (restarttiming.DeployTotal).
	DeployStartedAt time.Time
	// Queued is how long the landing that asked for the deploy waited for it
	// to begin, zero when none did. The manifest carries it to the successor,
	// which states the landing-to-updated total (restarttiming.DeployLandedTotal).
	Queued time.Duration
	// HotReload is the deploy's hot reload card (hotreload.Tracker.Handoff),
	// which the manifest carries to the successor so it goes on drawing it.
	// Empty when the deploy draws no card.
	HotReload []byte
}

// StaleCheck is what one staleness judgement found.
type StaleCheck struct {
	// Stale reports that the shim's reported build is not the installed
	// bundle's (or that it reported none).
	Stale bool
	// Reported and Installed are the two builds compared.
	Reported, Installed string
	// Bounce is the registry's decision when Stale; zero otherwise.
	Bounce bounce.Decision
	// Skipped names why a stale shim was not bounced again: its bounce for this
	// very build already ran and the relaunched shim still reports it
	// (SkippedAlreadyBounced), or that bounce is still registered or running
	// (SkippedBounceInFlight).
	Skipped string
}

// Resumed is what a resume answered.
type Resumed struct {
	// Cold is set when the resume answered `cold` and nothing was resumed.
	Cold *conversationv1.SessionCold
}

// ErrResumeRestarted is the cause a Shims.Resume answers when a RESTART ended
// the vendor-start retry run it was in (the workspace fleet's
// CancelVendorStart). It is not a failed relaunch: the restart wants this
// workspace's shim relaunched at once, so the bounce engine stands the shim it
// just installed down and relaunches over it.
var ErrResumeRestarted = errors.New("rollout: a restart ended the resume's vendor-start run")
