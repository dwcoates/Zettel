package main

import "fmt"

// exitStep names one action the daemon owes on its way out.
type exitStep string

// The steps of the daemon's exit. The order they run in is exitOrder's.
const (
	exitDrainMerges             exitStep = "drain_merges"
	exitJoinLandings            exitStep = "join_landings"
	exitJoinStarts              exitStep = "join_starts"
	exitJoinQueue               exitStep = "join_queue"
	exitJoinLoops               exitStep = "join_loops"
	exitJoinLinkTellings        exitStep = "join_link_tellings"
	exitServerClose             exitStep = "server_close"
	exitStopMergeNotices        exitStep = "stop_merge_notices"
	exitCloseWatchers           exitStep = "close_watchers"
	exitCloseBanners            exitStep = "close_banners"
	exitCloseHeadless           exitStep = "close_headless"
	exitSettleRoster            exitStep = "settle_roster"
	exitCloseRosterWrites       exitStep = "close_roster_writes"
	exitClosePaceWrites         exitStep = "close_pace_writes"
	exitEndSpentSchedule        exitStep = "end_spent_schedule"
	exitStopServing             exitStep = "stop_serving"
	exitMetricsClose            exitStep = "metrics_close"
	exitStateClose              exitStep = "state_close"
	exitAddrWithdraw            exitStep = "addr_withdraw"
	exitAcceptClose             exitStep = "accept_close"
	exitLifeRelease             exitStep = "life_release"
	exitClaimClose              exitStep = "claim_close"
	exitStopProfiling           exitStep = "stop_profiling"
	exitCloseBootWindow         exitStep = "close_boot_window"
	exitMetricsCloseUnreadState exitStep = "metrics_close_without_state"
	exitPprofClose              exitStep = "pprof_close"
	exitDisarmGoroutineDump     exitStep = "disarm_goroutine_dump"
	exitReportTeardown          exitStep = "report_teardown"
	exitRecordEnd               exitStep = "record_end"
	exitCloseLog                exitStep = "close_log"
)

// exitEntry is one step's place in the exit.
type exitEntry struct {
	step exitStep
	// timed says the teardown's record reports how long the step took.
	timed bool
}

// exitOrder is every step of the daemon's exit in the order they run, each
// with why it stands where it does. run arms a step where it makes what the
// step ends, so a boot that fails half way runs the steps it armed, in this
// same order.
//
// THE MERGES DRAIN FIRST, then the joins, then what still writes the state client, then the
// state client, then what says this daemon is here (its address, its listener,
// its life lock, its claim), then what records the exit, and the log last.
var exitOrder = []exitEntry{
	// THE MERGES DRAIN WITH EVERYTHING THEY USE STILL RUNNING. The drain lets
	// the act a merge queue lead's finish carries whole reach its end, and one
	// put before the user submits its brief to the prompt queue, whose lifetime
	// join_queue ends. The immediate shutdown drains with everything still
	// running too (drain.ShutdownNow).
	//
	// It comes before the watchers and the state client as well: a merge that
	// has reached its terminal is still writing merged_at, closed and its lease
	// release, and closing the state client under those writes lost them to
	// failed transactions and left the lease held. The wait is BOUNDED
	// (merge.TerminalDrainBound).
	{exitDrainMerges, true},
	// THE GOROUTINES THAT READ AND WRITE THE STATE CLIENT ON THEIR OWN are
	// joined before anything they use is taken down, each on loopJoinBound.
	//
	// The deploys merge landings started: each records how it ended only once
	// its Deploy returns, which a handover makes happen while this daemon
	// stands down, so before the log closes.
	{exitJoinLandings, true},
	// The detached session starts: the register's revival brings a session up
	// off the answer's goroutine. The drain ENDS them before it waits, so an
	// exit landing inside a start costs the shim call's cancellation and not
	// the whole bound.
	{exitJoinStarts, true},
	// The prompt queue's own goroutines: a classification verdict and a
	// background revival.
	{exitJoinQueue, true},
	// The background loops: the drain sweep's park releases the lease and then
	// tells the prompt queue, and a SIGTERM landing inside that step left
	// `daemon.promptqueue.lease_changed: could not read the standing holds:
	// sql: database is closed` in the log of an ORDERLY exit (reproduced at
	// -count=10 -parallel 8). So no loop runs when the server, the
	// watchers or the state client are taken down, but for one that overran the
	// bound, which is reported.
	//
	// AN EXIT NOBODY ORDERED REACHES THIS STEP WITH THE SERVING LIFETIME STILL
	// STANDING (a serve that ended on its own error, a panic): stop_serving
	// comes later, so the loops that wait on it take the whole bound and are
	// reported as overrunning it.
	{exitJoinLoops, true},
	// THE LINKS STILL BEING TOLD OF are joined after the loops and before
	// anything they write through closes. The serve's exit waited for them
	// (serveExit.AwaitLinksTold) and then ended them. A LISTENER THAT FAILED ran
	// no such exit, so this step closes the surface first, which ends them and is
	// nothing when it already was closed.
	{exitJoinLinkTellings, true},
	// The Connect surface, once no loop is left to push into it.
	{exitServerClose, true},
	// THE MERGE QUEUE'S NOTICES STOP AFTER THE MERGE DRAIN: a merge landing
	// inside the drain reports its landing, and the notices deliver every
	// pending change before they stop.
	{exitStopMergeNotices, true},
	// THE WATCHERS CLOSE BEFORE THE STATE CLIENT: a session watcher's sinks
	// read it off the watcher's own goroutine, and a store closed under one
	// would leave a turn end being handled with a refused read on a path that
	// owes no error at all.
	{exitCloseWatchers, true},
	// THE BANNERS CLOSE AFTER THE WATCHERS: no turn end can raise another
	// banner then.
	{exitCloseBanners, true},
	// THE HEADLESS VENDOR PROCESSES END AFTER THE BANNERS, the last of what
	// asks them: the loops, the queue and the session starts were joined before
	// this. Ended first, a banner's summary in flight would be a failed call
	// rather than the stand-down it is.
	{exitCloseHeadless, true},
	// THE ROSTER SETTLES AFTER THE BANNERS, the last of what changes it, and
	// BEFORE ITS WRITERS CLOSE. A change the roster took POSTED (its footer
	// status edge, sidebar resolver.FooterStatusChanged) is reported off its
	// caller's goroutine, and closing the watch fleet severs every footer,
	// which posts exactly such an edge. Unsettled, that batch reached the
	// status-change writer after its Close, which then writes on the caller's
	// goroutine, and after the state client closed, against a closed database
	// (2026-11-25). Settled, every posted change has reached its writer before
	// the writer flushes, so the write is made while the state client is open.
	{exitSettleRoster, true},
	// THE ROSTER'S HELD WRITES ARE WRITTEN once nothing changes it, and before
	// the state client closes.
	{exitCloseRosterWrites, true},
	// THE REVEAL PACER'S HELD WRITES ARE WRITTEN after the watchers close,
	// whose frames settle the blocks it measures, and before the state client
	// closes.
	{exitClosePaceWrites, true},
	// The shutdown schedule this daemon is exiting for is cleared once nothing
	// is left to act on it, and while the state client is open: one left
	// standing drained the next daemon at its boot.
	{exitEndSpentSchedule, true},
	// The serving lifetime of a boot that failed before it served, or of a
	// serve that ended on its own error. An orderly exit ended it before the
	// first of these steps.
	{exitStopServing, false},
	// THE METRICS SURFACE CLOSES BEFORE THE STATE CLIENT. Its close pushes
	// every series one last time, the state collector's workspace counts among
	// them, and they are read from this client; closed after it, the last push
	// read a closed database and recorded the failure at every exit
	// (2026-10-20).
	{exitMetricsClose, true},
	// THE STATE CLIENT CLOSES after everything that reads or writes it, and
	// its close releases every lease this process still owns (wsm Close).
	{exitStateClose, true},
	// THE ADVERTISEMENT COMES DOWN BEFORE THIS DAEMON STOPS ACCEPTING
	// (accept_close), and while the boot claim is still held. daemon.addr
	// names the shared address, which the holder keeps. A daemon that served
	// withdrew it as its shutdown began, and this step then does nothing.
	{exitAddrWithdraw, true},
	// THE ACCEPT CLOSES before the claim is let go, so a replacement never
	// holds it while this daemon still accepts, and before the log closes: its
	// close waits for the pumps, and the pump of the holder's handed-back
	// connections records its end, which one that outlived the log was refused
	// (daemon.dlog.sink_failure).
	{exitAcceptClose, true},
	// THE LIFE LOCK IS LET GO once this daemon can no longer touch the state
	// database, so every newer daemon of the state root sees it running until
	// then (package lastdaemon), and BEFORE THE CLAIM: the next daemon starts
	// the moment the claim is free, and looks for the older ones. It finds no
	// lock of a daemon that has already finished.
	{exitLifeRelease, true},
	// THE BOOT CLAIM IS LET GO after everything that writes: a replacement
	// waits on it, and starts writing the moment it is free.
	{exitClaimClose, true},
	// The runtime profiler, armed over everything above so it can measure it.
	{exitStopProfiling, false},
	// The boot's own resource window, for a boot that ended before its
	// sessions were up. The surface hands it to the Resource Manager, closed
	// or not.
	{exitCloseBootWindow, false},
	// The metrics surface of a boot that ended before metrics_close was armed,
	// which is once the state client is open and the surface reads it. The
	// surface closes once, so after metrics_close this does nothing.
	{exitMetricsCloseUnreadState, false},
	// The profiling surface and the goroutine dump stay up under all of the
	// above, so an exit wedged in it can still be diagnosed.
	{exitPprofClose, false},
	{exitDisarmGoroutineDump, false},
	// THE RECORDS OF THE EXIT: how long each step took, then that the process
	// ended.
	{exitReportTeardown, false},
	{exitRecordEnd, false},
	// THE LOG CLOSES LAST: every step above may write to it.
	{exitCloseLog, false},
}

// exitSteps holds the steps armed so far and runs them, each once, in
// exitOrder's order, however run ends.
type exitSteps struct {
	clock *teardownClock
	armed map[exitStep]func()
	// exiting, when set, is told which steps are about to run (hooks.Exiting).
	exiting func(steps []exitStep)
	running bool
}

func newExitSteps(clock *teardownClock, exiting func(steps []exitStep)) *exitSteps {
	return &exitSteps{clock: clock, armed: map[exitStep]func(){}, exiting: exiting}
}

// arm owes FN to the exit as STEP. A step exitOrder does not name, one armed
// already, one with nothing to run and one armed once the exit is running are
// each a programming error: any of them would otherwise be a step that never
// runs, in silence.
func (e *exitSteps) arm(step exitStep, fn func()) {
	switch {
	case !inExitOrder(step):
		panic(fmt.Sprintf("zettel: the exit step %q has no place in exitOrder", step))
	case e.armed[step] != nil:
		panic(fmt.Sprintf("zettel: the exit step %q is armed twice", step))
	case fn == nil:
		panic(fmt.Sprintf("zettel: the exit step %q is armed with nothing to run", step))
	case e.running:
		panic(fmt.Sprintf("zettel: the exit step %q is armed after the exit began", step))
	}
	e.armed[step] = fn
}

// armBuilt arms STEP with the part of the graph that ends there, and leaves it
// unarmed when the graph was built without that part.
func (e *exitSteps) armBuilt(step exitStep, fn func()) {
	if fn != nil {
		e.arm(step, fn)
	}
}

// run runs every armed step in exitOrder's order. Each is a deferred call of
// its own, so a step that panics stops none of those after it, and the panic
// goes on once they have run.
func (e *exitSteps) run() {
	e.running = true
	var steps []exitStep
	for i := len(exitOrder) - 1; i >= 0; i-- {
		entry := exitOrder[i]
		fn := e.armed[entry.step]
		if fn == nil {
			continue
		}
		steps = append([]exitStep{entry.step}, steps...)
		if entry.timed {
			defer e.clock.step(string(entry.step), fn)
		} else {
			defer fn()
		}
	}
	if e.exiting != nil {
		e.exiting(steps)
	}
}

// inExitOrder says whether exitOrder names STEP.
func inExitOrder(step exitStep) bool {
	for _, entry := range exitOrder {
		if entry.step == step {
			return true
		}
	}
	return false
}
