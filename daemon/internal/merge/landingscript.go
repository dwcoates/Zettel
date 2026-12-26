package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/landingbound"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/state/deploystate"
	"zettel/logging/clock"
)

// This file runs A MERGE QUEUE LEAD'S LANDING SCRIPT (bin/land-direct.sh),
// which NOTHING HERE EVER SIGNALS. It runs git in the repository's main
// checkout, and a git cut inside its merge leaves that checkout half written,
// which no later run repairs. So a landing past the time it is waited for is
// LEFT RUNNING, and whoever runs the finish next waits for it to end:
//
//   - THE SCRIPT HOLDS THE MAIN CHECKOUT'S LOCK (checkoutlock.go). The daemon
//     takes it, hands it over as an open file and lets its own copy go, so the
//     lock is free only once the script and all it started have ended.
//   - PAST ITS OWN BOUND it is an ERROR and the finish stays at its landing. The
//     script's end is what runs the finish again (leaveLanding).
//   - PAST THE DAEMON'S EXIT (awaitCarried) the next daemon takes the finish up
//     at its landing and waits for the lock.
//
// Either way the script then runs again and completes what stands, merging
// nothing twice. A next run whose wait for the lock runs out as well is a failed
// step like any other, sent back to the lead, whose next finish lands.
//
// A logout, a shutdown and a power loss end the script with everything else and
// stay uncovered: a git cut inside its merge by one leaves the checkout to be
// repaired by hand.

// landDirectBound bounds the wait for one direct landing: a --no-ff
// merge, the changelog commit, the landing's report to the daemon
// (lib-land-record.sh) and the version tag, in the main worktree. A landing took
// 2.6s to 6.4s from its gate's pass to its record, measured in the daemon's log
// over the 30 hours before 2026-12-24; 16s is 2.5 times the worst.
const landDirectBound = landingbound.LandDirect

// landingEnv keeps git from starting, under the landing's script, a process that
// outlives it: such a child would hold the main checkout's lock for as long as
// it ran. They are the maintenance git detaches after a merge or a commit, and
// the file system monitor. Git 2.45.1 honors both settings from here (checked by
// its trace, 2026-12-24).
var landingEnv = []string{
	"GIT_CONFIG_COUNT=2",
	"GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
	"GIT_CONFIG_KEY_1=core.fsmonitor", "GIT_CONFIG_VALUE_1=false",
}

// errLandingLeft ends a finish's run whose landing outlived its bound: the
// script runs on, and its end runs the finish again. It was recorded where it
// was made.
var errLandingLeft = errors.New("merge: the direct landing outlived its bound and is left running")

// landingEnd is how a landing's script ended: its exit code and what it wrote.
type landingEnd struct {
	exit   int
	output string
}

// runLanding runs the landing ARGV for run R's finish F in REPOROOT, writing to
// the log at LOGPATH, and answers its end. LOCK is the main checkout's, which it
// hands to the script. A landing it stopped waiting for is errLandingLeft, or
// the cause that cut CTX, the run's.
func (o *orchestrator) runLanding(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, lock *recordlock.Inheritable, repoRoot string, argv []string, logPath string, fields dlog.Context) (landingEnd, error) {
	fields = withField(fields, "log", logPath)
	out, err := createLog(logPath)
	if err != nil {
		return landingEnd{}, err
	}
	ended, err := o.deps.HookRunner.StartUnattended(repoRoot, argv, scriptrunner.Unattended{Env: landingEnv, Output: out, ExtraFiles: []*os.File{lock.File()}})
	lock.LetGo()
	if closeErr := out.Close(); closeErr != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "the daemon's own copy of the direct landing's log could not be closed", withField(fields, "error", closeErr.Error()))
	}
	if err != nil {
		return landingEnd{}, err
	}
	bound := o.landingBound()
	expired := clock.System{}.NewTimer(bound)
	defer expired.Stop()
	select {
	case exit := <-ended:
		if exit.Err != nil {
			return landingEnd{}, exit.Err
		}
		return landingEnd{exit: exit.Code, output: o.landingOutput(logPath, fields)}, nil
	case <-ctx.Done():
		return landingEnd{}, context.Cause(ctx)
	case <-expired.C:
		o.deps.Log.Global().Error(opRemediationFinish, "the remediation's direct landing outlived its bound; it is left running, and the finish runs again once it ended",
			withField(withField(fields, "bound", bound.String()), "output", o.landingOutput(logPath, fields)))
		o.leaveLanding(r, f, ended, fields)
		return landingEnd{}, errLandingLeft
	}
}

// landingOutput is what the landing's script wrote to its log at LOGPATH. A log
// that cannot be read is an ERROR, and is answered as saying so.
func (o *orchestrator) landingOutput(logPath string, fields dlog.Context) string {
	written, err := os.ReadFile(logPath)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "the remediation's direct landing ran but its log could not be read", withField(fields, "error", err.Error()))
		return fmt.Sprintf("its output could not be read: %v", err)
	}
	return strings.TrimSpace(string(written))
}

// leaveLanding leaves the landing of run R's finish F running, delivered on
// ENDED once it is over: no run of the finish starts here until then
// (startRemediationFinish), and one starts right after. IT WAITS FOR R TOO,
// since a run still registered would swallow that start.
func (o *orchestrator) leaveLanding(r *finishRun, f deploystate.RemediationFinish, ended <-chan scriptrunner.Exit, fields dlog.Context) {
	over := make(chan struct{})
	o.mu.Lock()
	o.landingsLeft[f.Workspace] = over
	o.mu.Unlock()
	// UNCOUNTED: the daemon's exit leaves this landing running as well.
	inflight.Standing(func() {
		defer close(over)
		exit := <-ended
		<-r.ended
		// THE TARGET MAY HAVE MOVED, and the run below records it: one landing
		// from the script's end into that run.
		defer o.beginLanding()()
		o.mu.Lock()
		delete(o.landingsLeft, f.Workspace)
		o.mu.Unlock()
		fields := dlog.Merge(fields, dlog.Context{"exit_code": exit.Code, "wall_ms": exit.Wall.Milliseconds()})
		if exit.Err != nil {
			fields["error"] = exit.Err.Error()
		}
		o.deps.Log.Global().Info(opRemediationFinish, "the direct landing left running ended; the merge queue lead's finish runs again", fields)
		o.startRemediationFinish(f, false)
	})
}

// landingLeftLocked reports whether a landing of WS's finish this daemon stopped
// waiting for still runs. Callers hold o.mu.
func (o *orchestrator) landingLeftLocked(ws ids.WorkspaceID) bool {
	return o.landingsLeft[ws] != nil
}

// landingBound is landDirectBound, or a test's own.
func (o *orchestrator) landingBound() time.Duration {
	if o.landBound > 0 {
		return o.landBound
	}
	return landDirectBound
}
