package classifier

import (
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
	"zettel/logging/clock"
)

// opReady files the records of the classifier process kept ready.
const opReady = "daemon.classifier.ready"

// readyIdleBound is how long a ready process waits after the composer's last
// edit before it is stopped.
//
// MEASURED on the user's own typing (2026-12-23): the composer edit reports
// and the prompts sent behind a running turn in the daemon's logs. 98.4% of
// 103,145 edits came within 10s of the one before, and with this bound 31 of
// the 33 prompts that were typed would have found a process started at least
// 2s before they were sent, which is what one takes to start. A bound of 20,
// 30, 60 or 90s finds the same 31, 120s and 300s one more, and each holds
// about 110MB for that long after the person walked away.
const readyIdleBound = 10 * time.Second

// newReady is the slot of the classifier process started ahead of its prompt
// (headless.Standby), so a prompt typed while a turn runs is judged without
// waiting for a process to start. Its owner is the running turn it was started
// behind, whose close stops it. One for the whole daemon is one per account
// root: every classification bills the environment's own, so whichever
// workspace's prompt comes first takes it, whoever's typing started it.
func newReady(prepare func() (headless.Prepared, error), log dlog.Logger, sched clock.Scheduler) *headless.Standby[ids.TurnID] {
	return headless.NewStandby[ids.TurnID](headless.StandbyConfig{
		Op:         opReady,
		Prepare:    func(string) (headless.Prepared, error) { return prepare() },
		Idle:       readyIdleBound,
		IdleReason: "nobody typed for " + readyIdleBound.String(),
		Clock:      sched,
		Log:        log,
	})
}
