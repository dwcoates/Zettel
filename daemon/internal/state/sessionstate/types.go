package sessionstate

import (
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/visibilitystate"
)

// Session is a workspace's session binding plus the facts that outlive one
// shim process.
type Session struct {
	Workspace ids.WorkspaceID
	// HostSessionID is the DAEMON-minted session identity the host stream
	// echoes and Emacs correlates against. Sessions rotate under one
	// workspace; this is what distinguishes them, and it is not the vendor's
	// id (a fork mints a fresh vendor id for the same host session, and a
	// fresh conversation on one workspace is a new host session).
	HostSessionID string
	// VendorSessionID is the vendor's session identity, for resume.
	VendorSessionID string
	// ConfigDir is the account root the session was spawned under.
	ConfigDir string
	// SelectedConfigDir is the account root the USER CHOSE for this workspace
	// (SelectAccount), empty when nobody has chosen one and the path routing
	// decides. It is a DIFFERENT FACT from ConfigDir, which records where the
	// session actually came up: with one field the two answers collide, and a
	// bring-up cannot tell a root that merely happens to be recorded from a
	// root somebody asked for — so a re-route would either always beat a
	// choice or never take effect at all.
	SelectedConfigDir string
	// Model is the last-writer-wins model fact, in shim order.
	Model string
	// PermissionMode is the session's current permission mode.
	PermissionMode string
	// StartedAt is when the session was first started.
	StartedAt time.Time
	// KeepaliveRestoredAt is when a keep-alive's restore last brought the
	// session up (shimlife.StartKeepalive), nil when the bring-up that last
	// recorded the session had another cause. It is kept as evidence of why
	// the session last came up.
	KeepaliveRestoredAt *time.Time
	// WorkBroughtUpAt is when a bring-up for work last brought the session up
	// (shimlife.StartCause.ForWork), nil when the bring-up that last recorded
	// the session was not for work (a keep-alive's restore, a boot's or a
	// takeover's adoption, a settings pick). The session is INITIALIZING from
	// it until a turn closes after it (Initializing).
	WorkBroughtUpAt *time.Time
	// UserBroughtUpAt is when a bring-up the user asked for that runs no turn
	// of its own (shimlife.StartCause.UserStarted: a restart, a relaunch, a
	// rebind, a swap) last brought the session up, nil otherwise. A shim
	// replaced under a session that never stood down keeps it. The session is
	// held for ShimIdleHold from it unless a turn closes first (BringUpHold).
	UserBroughtUpAt *time.Time
	// ShimPID is the pid of the shim process serving this session, nil when no
	// shim is up. It exists because the ROLLOUT's stand-down INTENT MANIFEST
	// names a pid per session, and the incoming daemon reconciles that pid
	// against the kernel lock the shim holds; nothing else in the daemon reads
	// it, and it is cleared whenever a session stands down.
	ShimPID *int
	// Terminal is the session's death, nil while it lives.
	Terminal *SessionTerminal
}

// TerminalKind is how a session ended. THE SET IS CLOSED: the state database
// refuses to write a kind outside it and fails loudly on reading one
// (ErrUnknownTerminalKind).
type TerminalKind string

// TerminalKilled is a session the daemon killed. The next open or prompt
// brings its conversation back.
const TerminalKilled TerminalKind = "killed"

// Valid reports whether the kind is one of the declared ones.
func (k TerminalKind) Valid() bool { return k == TerminalKilled || k == TerminalParked }

// TerminalParked is THE ONE session terminal a stand-down on purpose records
// (owner ruling, 2026-11-09): a session stood down while idle, whatever stood
// it down -- the keep-alive cycle between beats, the idle sweep past its
// cutoff, a withheld workspace's stand-down, or the switch away from a
// settings pick. It is REHYDRATABLE
// because the next prompt, settings pick or keep-alive
// restore brings the session back from the transcript the stand-down left.
//
// WHAT STOOD IT DOWN IS EVIDENCE, NOT STATE. The terminal's Detail names the
// trigger for diagnosis, and no reader branches on it: every view draws a
// parked workspace as the idle session it stands in for. The two kinds this
// one replaced ("hibernated", the idle sweep's, and "keepalive_cycle", the
// cycle's) are rewritten to it by the parked_terminal migration
// (parkterminal.go), so no stored row still carries either.
//
// IT LIVES HERE BECAUSE IT IS READ FROM SEVERAL PLACES, not only written from
// one: the stand-downs write it, the boot's bring-up reads it to leave a
// parked workspace down, and the open and select verbs and the cache keeper
// read it to know a workspace they must bring back. One authority, on the
// type that carries it.
const TerminalParked TerminalKind = "parked"

// ShimIdleHold is how long an idle shim stays up after the later of its
// workspace's last turn end and the user's last interaction with it, and
// after a bring-up the user asked for that runs no turn of its own (owner
// ruling, 2026-11-24).
const ShimIdleHold = 15 * time.Minute

// Initializing reports whether the session was brought up for work that has
// not finished yet (owner ruling, 2026-11-24): a bring-up for work recorded it
// (WorkBroughtUpAt), it is not parked or dead, and no turn of the workspace
// has closed since (LASTTURNENDED, the workspace's latest turn close, nil for
// none). From the bring-up until that turn's close the session is never
// parked: the turn's start makes it working, and its close starts the idle
// hold, so no instant lies between initializing and working.
func (s Session) Initializing(lastTurnEnded *time.Time) bool {
	if s.Terminal != nil || s.WorkBroughtUpAt == nil {
		return false
	}
	return lastTurnEnded == nil || !lastTurnEnded.After(*s.WorkBroughtUpAt)
}

// BringUpHold answers until when the session's own bring-up holds it up AT
// NOW: for as long as it is initializing (Initializing), and for ShimIdleHold
// after a bring-up the user asked for that runs no turn of its own
// (UserBroughtUpAt) unless a turn has closed since. A parked or dead session,
// or one brought up for neither, is held by nothing here.
func (s Session) BringUpHold(lastTurnEnded *time.Time, now time.Time) visibilitystate.ShimHold {
	if s.Initializing(lastTurnEnded) {
		return visibilitystate.ShimHold{Indefinite: true}
	}
	if s.Terminal != nil || s.UserBroughtUpAt == nil {
		return visibilitystate.ShimHold{}
	}
	if lastTurnEnded != nil && lastTurnEnded.After(*s.UserBroughtUpAt) {
		return visibilitystate.ShimHold{}
	}
	return IdleHoldFrom(*s.UserBroughtUpAt, now)
}

// IdleHoldFrom answers the hold of an idle shim AT NOW that ShimIdleHold
// after AT keeps up: until then, and none once it has passed. Every
// fifteen-minute shim clock (a user-asked bring-up, a turn's end, an
// interaction) is read through it.
func IdleHoldFrom(at, now time.Time) visibilitystate.ShimHold {
	if until := at.Add(ShimIdleHold); now.Before(until) {
		return visibilitystate.ShimHold{Until: until}
	}
	return visibilitystate.ShimHold{}
}

// Parked reports whether this session was stood down ON PURPOSE while idle
// and comes back on the next prompt, settings pick or keep-alive restore. It
// is THE ONE question every reader that tells a park from a death asks. The
// terminal is cleared by the next PutSession, so a revived session stops
// answering yes the moment its bring-up records its facts.
func (s Session) Parked() bool {
	return s.Terminal != nil && s.Terminal.Kind == TerminalParked
}

// Park is how a session-scoped view holds a workspace whose shim the daemon
// stood down on purpose while idle. There is ONE park: a view draws it as the
// live idle session it stands in for, whatever stood the session down. What
// a park carries beyond standing is its NEXT KEEP-ALIVE -- the instant the
// cache keeper has scheduled the session's next beat, a minute before which
// it restores the session -- or none: the keep-alives are exhausted, none was
// ever scheduled, or the workspace is outside the keeper.
//
// ITS TWO HALVES HAVE TWO OWNERS, and a view composes them: whether a park
// stands is the stand-down's (drain), and the scheduled keep-alive is the
// cache keeper's (cachelapse.Keeper), which states it for every workspace
// whether or not a park stands, so neither can be stale against the other
// (NextKeepalives).
//
// The zero value is ParkNone.
type Park struct {
	// standing reports whether a park stands at all.
	standing bool
	// next is the scheduled keep-alive, the zero time for none.
	next time.Time
}

// ParkNone is no park: a dead link is a fault.
var ParkNone = Park{}

// Parked is a standing park whose next keep-alive is NEXT, or none when NEXT
// is the zero time.
func Parked(next time.Time) Park {
	return Park{standing: true, next: next}
}

// Standing reports whether a park stands.
func (p Park) Standing() bool { return p.standing }

// NextKeepalive answers the park's scheduled keep-alive, false when none is
// scheduled or no park stands.
func (p Park) NextKeepalive() (time.Time, bool) {
	if !p.standing || p.next.IsZero() {
		return time.Time{}, false
	}
	return p.next, true
}

// NextKeepalives is a session-scoped view's table of the cache keeper's next
// scheduled keep-alive per workspace (Park). It is the KEEPER'S fact, stated
// for every workspace the keeper knows, bound to the view or not, so a view
// holds it beside its workspaces' states rather than in them; nothing draws
// it, so taking it publishes nothing. A view composes a park from its own
// standing flag and this table, and the footer and the topbar compose alike.
type NextKeepalives map[ids.WorkspaceID]time.Time

// Set takes WS's next scheduled keep-alive, the zero time for none.
func (k NextKeepalives) Set(ws ids.WorkspaceID, next time.Time) {
	if next.IsZero() {
		delete(k, ws)
		return
	}
	k[ws] = next
}

// Park is WS's park: ParkNone unless PARKED, else a park carrying the next
// keep-alive held for WS, or none.
func (k NextKeepalives) Park(ws ids.WorkspaceID, parked bool) Park {
	if !parked {
		return ParkNone
	}
	return Parked(k[ws])
}

// String names the park for the records.
func (p Park) String() string {
	if !p.standing {
		return "none"
	}
	if next, ok := p.NextKeepalive(); ok {
		return "parked until " + next.UTC().Format(time.RFC3339)
	}
	return "parked"
}

// SessionTerminal is a session's death with its cause.
type SessionTerminal struct {
	// Kind names the terminal.
	Kind TerminalKind
	// Detail is the cause, kept as evidence.
	Detail string
	// At is when the session died.
	At time.Time
}

// Lease is the workspace's occupancy lease row: the POLICY metadata behind the
// kernel lock that does the arbitration. The lock decides, the row describes.
type Lease struct {
	ID        ids.LeaseID
	Workspace ids.WorkspaceID
	// Holder is the peer that holds it.
	Holder LeaseHolder
	// Policy is what the holder projects onto new submissions.
	Policy LeasePolicy
	// AcquiredAt is when it was taken.
	AcquiredAt time.Time
}

// LeaseHolder is the peer holding a workspace's occupancy lease.
type LeaseHolder int

// The lease holders.
const (
	// HolderMerge is the merge orchestrator.
	HolderMerge LeaseHolder = iota
	// HolderRestart is a shim relaunch (restart-pending).
	HolderRestart
	// HolderDrain is the shutdown drain.
	HolderDrain
	// HolderHibernate is the idle sweep's hibernation.
	HolderHibernate
	// HolderFinish is a finish of the workspace, held from its judgment of
	// what blocks it until its record is written: the one take that decides
	// between a finish and a shim relaunch or a stand-down of the same
	// workspace, which otherwise both act on one turn end.
	HolderFinish
)

// LeasePolicy is what a lease projects onto new prompt submissions.
type LeasePolicy int

// The lease policies.
const (
	// PolicyRefuse errors new submissions. Nothing writes it since
	// 2026-10-01, when the merge lease began to hold; a merge lease a build
	// before then wrote may still carry it, and it still refuses.
	PolicyRefuse LeasePolicy = iota
	// PolicyHold parks new submissions until release (restart, drain,
	// merge).
	PolicyHold
	// PolicyParked is RETIRED: nothing parks (owner ruling, 2026-09-29) and
	// nothing writes it. A lease row a build before 2026-09-30 wrote may
	// still carry it, so it stays decodable; it reads as a merge lease that
	// refuses, and the boot's merge recovery releases every merge lease.
	PolicyParked
)

// TabInterval is one merge round's tab on the merge bubble's sub-feed:
// append-only, round-numbered.
type TabInterval struct {
	// Round is the tab's round number, from one.
	Round int
	// Kind names the tab ("pre_prompt", "merge", "conflicts", "tests", "fixes",
	// "rollout", "post_prompt").
	Kind string
	// StartedAt is when the round opened.
	StartedAt time.Time
	// EndedAt is when it closed, nil while it runs.
	EndedAt *time.Time
	// Outcome is the round's result, empty while it runs.
	Outcome string
	// HeldSince is when the merge was suspended at this live round, nil while
	// it runs or once it settled (Store.HoldMergeRound).
	HeldSince *time.Time
}
