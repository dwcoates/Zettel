package workspace

import (
	"fmt"
	"sync"
	"time"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/sessionapi"
	shimv1 "zettel/proto/shim/v1"
)

// sessionTiming times the steps of ONE workspace's session start for the
// restart metrics (restarttiming.SessionStart). Each step is measured by the
// code that runs it, on the fleet's clock.
type sessionTiming struct {
	recorder restarttiming.Recorder
	now      func() time.Time
	ws       ids.WorkspaceID
	kind     restarttiming.SessionKind
	// compacted is set once an attempt of the start asked for a compaction.
	// Every copy of one start's timing shares it.
	compacted *bool
}

// sessionWindowBound bounds a session start's resource window: about three
// times the p99 of a session start's total over the 7 days to 2026-11-20
// (32s).
const sessionWindowBound = 90 * time.Second

// openStartWindow opens the resource window over WS's shim for one session
// start, and answers its close, which only the first call makes.
func (f *Fleet) openStartWindow(ws ids.WorkspaceID) func() {
	return sync.OnceFunc(f.deps.Windows.OpenWindow(restarttiming.SessionStart, string(restarttiming.SessionTotal), sessionWindowBound,
		restarttiming.Watched{Process: restarttiming.ProcessShim, Workspace: ws}))
}

// timing answers the timing of ws's start of KIND.
func (f *Fleet) timing(ws ids.WorkspaceID, kind restarttiming.SessionKind) sessionTiming {
	return sessionTiming{recorder: f.deps.Restarts, now: f.now, ws: ws, kind: kind, compacted: new(bool)}
}

// as answers the same timing, for a start now known to be of KIND.
func (t sessionTiming) as(kind restarttiming.SessionKind) sessionTiming {
	t.kind = kind
	return t
}

// since records phase P as having run from FROM until now and ended in ERR.
func (t sessionTiming) since(p restarttiming.SessionPhase, from time.Time, err error) {
	t.took(p, t.now().Sub(from), err)
}

// took records phase P as having taken TOOK and ended in ERR.
//
// A STEP CUT SHORT BY A STAND-DOWN THIS DAEMON ORDERED IS NOT TIMED: it says
// nothing about how long the step takes, exactly as the bring-up leaves such
// a start untimed.
func (t sessionTiming) took(p restarttiming.SessionPhase, took time.Duration, err error) {
	if sessionapi.IsStandDown(err) {
		return
	}
	t.recorder.ObserveRestart(restarttiming.OfSessionStart(t.ws, p, t.kind, restarttiming.OutcomeOf(err), took))
}

// total records the whole start as having run from FROM until now and ended in
// ERR: under the start's kind, or under SessionCompacted when it compacted.
func (t sessionTiming) total(from time.Time, err error) {
	if *t.compacted {
		t = t.as(restarttiming.SessionCompacted)
	}
	t.since(restarttiming.SessionTotal, from, err)
}

// attemptTiming times what ONE attempt of a session start asks of its shim: the
// summaries it needs first, and its StartSession. The daemon's own work around
// them is in neither, so a slow database never reads as a slow vendor.
//
// AN ATTEMPT MAY ASK FOR EACH MORE THAN ONCE: a cold refusal the daemon pays is
// asked again within the attempt, summaries and all (askToStartSession). It is
// one observation of each phase whatever it asked, their time together and the
// last one's outcome.
type attemptTiming struct {
	timing     sessionTiming
	compaction askTiming
	vendor     askTiming
}

// askTiming is one kind of ask an attempt made: whether it made any, how long
// they took together, and what the last ended in.
type askTiming struct {
	asked bool
	took  time.Duration
	err   error
}

func (a *askTiming) add(took time.Duration, err error) {
	a.asked, a.took, a.err = true, a.took+took, err
}

// attempt begins the timing of one attempt of the start.
func (t sessionTiming) attempt() *attemptTiming { return &attemptTiming{timing: t} }

// summarized adds a round of summaries, run from FROM until now and ended in
// ERR.
func (a *attemptTiming) summarized(from time.Time, err error) {
	*a.timing.compacted = true
	a.compaction.add(a.timing.now().Sub(from), err)
}

// answered adds a StartSession sent at FROM and answered now with RESPONSE and
// ERR.
func (a *attemptTiming) answered(from time.Time, response *shimv1.StartSessionResponse, err error) {
	a.vendor.add(a.timing.now().Sub(from), startSessionFailure(response, err))
}

// record records the attempt's phases, once it is over. An attempt that asked
// for no summary has no compaction, and one that sent no StartSession no vendor
// phase.
func (a *attemptTiming) record() {
	if a.compaction.asked {
		a.timing.took(restarttiming.SessionCompaction, a.compaction.took, a.compaction.err)
	}
	if a.vendor.asked {
		a.timing.took(restarttiming.SessionVendor, a.vendor.took, a.vendor.err)
	}
}

// startSessionFailure is what a StartSession answered with RESPONSE and ERR
// failed of, nil when it did not. A COLD REFUSAL IS AN ANSWER, NOT A FAILURE:
// the shim did its part, and the start is the gate's.
func startSessionFailure(response *shimv1.StartSessionResponse, err error) error {
	if err != nil {
		return err
	}
	if failure := response.GetFailure(); failure != nil && failure.GetCold() == nil {
		return fmt.Errorf("the shim refused the start: %s", failure.GetDetail())
	}
	return nil
}

// startKind is the kind of a fleet start: a fresh conversation, a hibernated
// one woken, or one resumed.
func startKind(fresh, hibernated bool) restarttiming.SessionKind {
	switch {
	case fresh:
		return restarttiming.SessionFresh
	case hibernated:
		return restarttiming.SessionWake
	default:
		return restarttiming.SessionResume
	}
}
