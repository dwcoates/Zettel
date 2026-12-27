package mergeapi

import (
	"errors"
)

// THE DAEMON'S OWN RESTART OF THE TEST SERVICE TAKES EVERY RUN THE
// ORCHESTRATOR PUT ON IT OFF IT FIRST (TakeTestRunsOff): a gate's run, and an
// agent's finish's rule check (rulecheck.go). 2026-11-21 14:51:20: the deploy
// of the desktop-notifications-missing landing restarted the test service
// under the running gate of stale-shim-pid-reuse's round 2; the gate's watch
// ended with the service's exit, the gate read the ended watch as a fault of
// the host, and the queue was paused in the host's name with nothing to fix.
// 2026-11-30 16:57:27: a deploy's restart, which held only the gates then,
// cut sdk-response-wait-metrics' finish under its rule check, its stop and
// watch failing on the service gone, and the finish failed. The restart is
// the daemon's own act, so every run on the service is told of it before it
// happens, never left to infer it from the error it leaves. The gates are
// named below; a rule check is held, cut and released alike:
//
//   - THE HOLD STANDS FROM BEFORE THE RESTART UNTIL THE SERVICE ANSWERS
//     AGAIN. No gate starts or watches a run on the service while it stands:
//     a gate about to waits for its release (enterTestService).
//   - EVERY GATE ON THE SERVICE IS CUT, its run stopped and dropped from its
//     merge's record, and the hold is answered only once each let go: no gate
//     run is in flight across the restart. A rule check cut lets go without
//     a stop: the service's successor settles the run as lost and ends it.
//   - THE RELEASE IS THE SERVICE'S ANSWER, never a duration: the restart
//     ends once the service answers a call (deploy.Restarter), and each gate
//     held then runs again from its start, in the same round. Nothing of the
//     branch was judged, so no fixing attempt is spent and nothing pauses the
//     queue.
//   - A SERVICE THAT DOES NOT ANSWER WITHIN ITS BOUND ends the hold too, its
//     failure recorded at ERROR by the restart: a gate then finds the service
//     down as any gate would, and that is the host's fault (hostFault).

// ErrTestServiceRestart is the cause a restart of the test service cuts a
// run on it with.
var ErrTestServiceRestart = errors.New("merge: the test service is restarting; the run is taken off it, and runs again from its start once the service answers")
