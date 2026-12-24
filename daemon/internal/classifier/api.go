// Package classifier judges where an incoming prompt goes while a turn runs:
// it waits for the turn, joins it after its current tool call, or interrupts
// it.
//
// It is the daemon's OWN headless vendor run (R13), guarded by
// envc.VendorGuard.Check("classifier"); `-fake` uses a scripted keyword
// heuristic instead. The explicit-interrupt fast path bypasses the model
// entirely. See ARCHITECTURE.md "promptqueue".
package classifier

import (
	"context"
	"fmt"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/envc"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
	"zettel/logging/clock"
)

// ExplicitInterrupts is the fast path: a prompt whose FIRST WORD is one of
// these interrupts without asking the model at all (project-lead ruling — the
// rule is first-word, not whole-prompt).
var ExplicitInterrupts = []string{"stop", "abort", "cancel", "halt", "wait"}

// Route is where the judge sends an incoming prompt relative to the running
// turn (owner ruling, 2026-09-30).
type Route int

const (
	// RouteQueue: the prompt is independent of the running turn and waits for
	// it to end.
	RouteQueue Route = iota
	// RouteAfterToolCall: the prompt adds to the running turn's work without
	// invalidating it, so it joins that turn after its current tool call and
	// nothing is interrupted. The common case, and the answer when unsure.
	RouteAfterToolCall
	// RouteInterrupt: the prompt makes the running work wrong or wasted, so
	// the turn is interrupted to deliver it.
	RouteInterrupt
)

// String names the route as the logs and the tray's evidence spell it.
func (r Route) String() string {
	switch r {
	case RouteQueue:
		return "queue"
	case RouteAfterToolCall:
		return "after_tool_call"
	case RouteInterrupt:
		return "interrupt"
	default:
		panic(fmt.Sprintf("classifier: route %d is not one of the three", int(r)))
	}
}

// Verdict is the judge's answer.
type Verdict struct {
	// Route is where the incoming prompt goes.
	Route Route
	// Reason is the judge's stated reason, kept as evidence on the held
	// prompt's record.
	Reason string
	// FastPath reports that the explicit-interrupt path decided and no model
	// ran.
	FastPath bool
	// Process is which vendor process was asked. It is stated beside an error
	// too, since a process asked in vain was still asked.
	Process Process
}

// Process is which vendor process a judgement asked.
type Process int

const (
	// ProcessNone: none was, because the judgement needed no model, or failed
	// before it reached one.
	ProcessNone Process = iota
	// ProcessReady: one started ahead of the prompt (Judge.Prepare).
	ProcessReady
	// ProcessCold: one started for the prompt.
	ProcessCold
)

// Processes is every way a vendor process is asked, for the vocabulary of the
// metric that counts them.
var Processes = []Process{ProcessReady, ProcessCold}

// String names the process as the logs and the metric spell it.
func (p Process) String() string {
	switch p {
	case ProcessNone:
		return "none"
	case ProcessReady:
		return "ready"
	case ProcessCold:
		return "cold"
	default:
		panic(fmt.Sprintf("classifier: process %d is not one of the three", int(p)))
	}
}

// Judge decides where incoming goes relative to running. An error here is not a
// verdict: the caller holds the prompt with a classification_error rather than
// guessing either way.
type Judge interface {
	// Judge returns the verdict for one pair of prompts.
	Judge(ctx context.Context, running, incoming string) (Verdict, error)
	// Prepare says ws's person is typing while turn runs, so a prompt to judge
	// is likely: a process is started ahead of it, or the one already waiting
	// is kept longer (headless.Standby). It returns at once.
	Prepare(ws ids.WorkspaceID, turn ids.TurnID)
	// Unprepare stops the process waiting behind turn, which has closed or
	// left this daemon.
	Unprepare(turn ids.TurnID)
	// Close stops the process that waits, and starts no other.
	Close()
}

// New builds the real judge: a headless vendor run, refused by guard when
// vendor calls are forbidden. runner is the shared internal/headless client,
// which resolves the binary. promptsDir is where the routing brief is read AT
// USE TIME. log and sched are the ready process's (headless.Standby).
func New(guard envc.VendorGuard, runner headless.Preparer, promptsDir string, log dlog.Logger, sched clock.Scheduler) (Judge, error) {
	switch {
	case runner == nil:
		return nil, fmt.Errorf("the classifier needs a headless runner")
	case log == nil:
		return nil, fmt.Errorf("the classifier needs a log surface")
	case sched == nil:
		return nil, fmt.Errorf("the classifier needs a clock")
	}
	return newVendorJudge(guard, runner, promptsDir, log, sched), nil
}

// NewFake builds the `-fake` judge: the scripted keyword heuristic, which
// never invokes anything.
func NewFake() Judge {
	return fakeJudge{}
}
