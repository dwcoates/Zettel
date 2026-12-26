package deployapi

import (
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sessionlock"
)

// Intent is what the outgoing daemon MEANT to happen to one session. It is half
// of the bounce accounting: the other half is the kernel lock the incoming
// daemon probes, and the two together name the disposition.
type Intent string

// The intents.
const (
	// IntentPreserve is a session handed over alive: its shim keeps running and
	// keeps its kernel lock across the whole handover.
	IntentPreserve Intent = "preserve"
	// IntentStandDown is a session the outgoing daemon deliberately ended.
	IntentStandDown Intent = "stand_down"
	// IntentNoSession is a workspace handed over with NO SHIM AT ALL: it was
	// registered and never opened, or its session was already gone when the
	// manifest was written. It carries an entry because the entry is what arms
	// the successor's rendezvous, and it is a DISTINCT intent because there is
	// no process whose survival could be judged — reading a free lock for one
	// of these as a session that silently died would raise a fault on the most
	// ordinary handover there is.
	IntentNoSession Intent = "no_session"
	// IntentUnattested is a session whose outgoing daemon stated NO intent at
	// all, because it wrote no manifest: it crashed or was force-killed. There
	// is nothing to compare a lock against, which is why every such session is
	// UNKNOWN rather than judged.
	IntentUnattested Intent = "unattested"
)

// DispositionKind is what actually became of one session. THE FOUR ARE NEVER
// COLLAPSED and never counted: after a crash or a force-kill, WHICH sessions
// silently died is the whole point of the record.
type DispositionKind string

// The dispositions.
const (
	// DispositionPreserved is a session meant to survive that did: its lock is
	// still held.
	DispositionPreserved DispositionKind = "PRESERVED"
	// DispositionRolled is a session meant to end that did: its lock is free.
	DispositionRolled DispositionKind = "ROLLED"
	// DispositionDied is a session meant to survive whose lock is free — it
	// died silently, and only this record and its INFO log record say so. It is
	// recorded RESOLVED: the free lock proves the process owns nothing, and
	// the workspace takes the ordinary dead-shim path. A resolved record is
	// kept for health.MomentaryRetention.
	DispositionDied DispositionKind = "DIED"
	// DispositionUnknown is a probe that could not tell, or a session meant to
	// end whose lock is still held. Never read as either of the other two.
	DispositionUnknown DispositionKind = "UNKNOWN"
)

// Disposition is one session's reconciled outcome.
type Disposition struct {
	// Workspace is the session's workspace.
	Workspace ids.WorkspaceID
	// Intent is what the outgoing daemon meant.
	Intent Intent
	// Lock is what the kernel lock said.
	Lock sessionlock.State
	// Kind is the disposition the two together name.
	Kind DispositionKind
}

// AdoptedSession is one SESSION a boot adopted from a surviving shim: a
// workspace whose kernel lock read HELD, which by the shim's lock contract
// means a session was started on that process and is still running.
//
// IT CARRIES THE PID BECAUSE THE ACCOUNTING NAMES IT. Reconciling a bounce
// with no manifest used to record `shim_pid: 0` for every survivor — the zero
// value of an empty manifest entry, not a reading of anything — which read as
// "no process" for the one case where a process demonstrably answered a dial.
type AdoptedSession struct {
	// Workspace is the adopted session's workspace.
	Workspace ids.WorkspaceID
	// ShimPID is the surviving shim's process id, as the adoption dialed it.
	ShimPID int
}

// UnadoptedSession is a workspace whose kernel lock says a session MAY still be
// running -- it read HELD, or the probe could not tell -- that the boot did NOT
// adopt: the survivor never answered within the adoption bound, or the lock
// could not be read. It is the one kind of session a boot genuinely cannot
// account for.
type UnadoptedSession struct {
	// Workspace is the session's workspace.
	Workspace ids.WorkspaceID
	// Lock is what the kernel lock said: HELD or UNKNOWN, never FREE (a free
	// lock is no session).
	Lock sessionlock.State
}

// Survivors is what a boot found of the sessions the last daemon left: the
// ones it adopted and the ones it could not.
type Survivors struct {
	// Adopted are the SESSIONS whose surviving shim this boot adopted -- never
	// an inert survivor.
	Adopted []AdoptedSession
	// Unadopted are the sessions the lock says may survive that this boot did
	// not adopt.
	Unadopted []UnadoptedSession
}

// AdoptedSet indexes the adopted sessions by workspace.
func (s Survivors) AdoptedSet() map[ids.WorkspaceID]AdoptedSession {
	out := make(map[ids.WorkspaceID]AdoptedSession, len(s.Adopted))
	for _, a := range s.Adopted {
		out[a.Workspace] = a
	}
	return out
}
