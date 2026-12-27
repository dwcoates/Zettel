package merge

import (
	"zettel/daemon/internal/state/deploystate"
)

// This file says whether a merge LANDS now: from the step that moves its target,
// once its gate has passed, until the landing is recorded and its deploy is asked
// for. The state database's compaction holds every write of the daemon for
// seconds, and starts at no moment inside one (internal/statespace).
//
// EVERY OTHER STEP IS LEFT OUT: a gate runs in the test service, a turn in its
// session, and what either writes meanwhile waits and is not lost. So the turn of
// a landing's own prompt hook sets the landing aside while it runs
// (setLandingAside): it may wait for the user for hours.
//
// A BATCH LANDS ONCE, as its last merge commits: the merges before it are on the
// target from that moment and only conclude, so they are not marked.
//
// ONLY THE DAEMON'S OWN LANDINGS ARE SEEN: the queue's and the merge queue lead's.
// One made outside it (land-direct.sh by hand) is told to it afterwards, and a
// deploy with no local merge moves no target here.
//
// NO PATH LEAVES A LANDING STANDING. Each is ended by a defer of the function that
// takes the merge to its end: execute for a queue's run, however it ends, and
// remediationLand and remediationDeploy for a merge queue lead's finish, and for
// one started at either step the run itself (startRemediationFinish). A lead's
// landing its finish stopped waiting for still runs, and is a landing until its
// script ends (leaveLanding).

// AnyLanding implements Orchestrator.
func (o *orchestrator) AnyLanding() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.landingsUnderWay > 0 || len(o.landingsLeft) > 0
}

// beginLanding counts one landing as under way until the func it answers is
// called, once.
func (o *orchestrator) beginLanding() (end func()) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.beginLandingLocked()
}

// beginLandingLocked is beginLanding for a caller that holds o.mu. What it
// answers takes o.mu itself.
func (o *orchestrator) beginLandingLocked() (end func()) {
	o.landingsUnderWay++
	return func() {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.landingsUnderWay--
	}
}

// landsFrom reports whether a merge queue lead's finish started at STEP is
// landing from its start: its gate has passed, and its target may have moved
// already.
func landsFrom(step deploystate.RemediationStep) bool {
	return step == deploystate.RemediationLanding || step == deploystate.RemediationDeploying
}

// lands marks the run as landing until its execute returns. A run already marked
// stays so.
func (r *run) lands() {
	if r.endLanding == nil {
		r.endLanding = r.o.beginLanding()
	}
}

// setLandingAside takes the run's mark back until the func it answers is called.
// A run that is not landing has none to take, and is not marked after.
func (r *run) setLandingAside() (resume func()) {
	if r.endLanding == nil {
		return func() {}
	}
	r.landsNoMore()
	return r.lands
}

// landsNoMore takes the run's mark back, when it has one.
func (r *run) landsNoMore() {
	if r.endLanding != nil {
		r.endLanding()
		r.endLanding = nil
	}
}
