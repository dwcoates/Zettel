package classifier

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/envc"
	"zettel/daemon/internal/headless"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompts"
	"zettel/logging/clock"
)

// BriefRouting is the routing question's brief, read from the prompts
// directory AT USE TIME so an edit takes effect without a daemon bounce.
const BriefRouting = "queue-routing-classifier"

// The three answer tokens the brief instructs the model to end its reply with,
// EXACTLY one of them alone on the reply's last line (answerToken). They are spelled here because the brief's
// {{token_interrupt}} / {{token_after_tool_call}} / {{token_hold}}
// placeholders are spliced from these: the question and the answer parser can
// never drift apart.
const (
	// TokenInterrupt is the interrupt answer.
	TokenInterrupt = "ROUTE_INTERRUPT"
	// TokenAfterToolCall is the join-after-the-current-tool-call answer.
	TokenAfterToolCall = "ROUTE_AFTER_TOOL_CALL"
	// TokenHold is the wait-for-turn-end answer.
	TokenHold = "ROUTE_HOLD"
)

// The evidence a vendor verdict carries.
const (
	vendorInterruptReason     = "the routing classifier answered interrupt"
	vendorAfterToolCallReason = "the routing classifier answered after this tool call"
	vendorHoldReason          = "the routing classifier answered hold"
)

// VendorSite is the guard site name the classifier's run asks under. It is the
// literal AGENTS.md names for ZETTEL_FORBID_VENDOR_CALLS.
const VendorSite = "classifier"

// RunTimeout bounds one classification. The prompt queue holds an incoming
// message while this runs, so an unanswered call must fail rather than hold
// forever.
const RunTimeout = 15 * time.Second

// loaderFunc reads one brief at use time. It is a seam so the judge's tests
// never touch a prompts directory.
type loaderFunc func(dir, name string) (prompts.Prompt, error)

// splicerFunc substitutes the routing brief's placeholders. It is a seam for
// the same reason loaderFunc is.
type splicerFunc func(brief prompts.Prompt, values map[string]string) (string, error)

// runnerFunc invokes the vendor binary with the composed question on stdin and
// answers with its stdout. It is a seam so the judge's tests never exec.
type runnerFunc func(ctx context.Context, question string) (string, error)

// vendorRun is what every question to the vendor takes: the guard, the shared
// headless runner, and the brief it is spliced from. The exec itself is
// internal/headless's, so the guard, the binary resolution and the stdin
// discipline are stated once.
type vendorRun struct {
	guard      envc.VendorGuard
	headless   headless.Runner
	promptsDir string
	load       loaderFunc
	splice     splicerFunc
	run        runnerFunc
}

func newVendorRun(guard envc.VendorGuard, runner headless.Runner, promptsDir string) vendorRun {
	r := vendorRun{guard: guard, headless: runner, promptsDir: promptsDir, load: prompts.Load, splice: spliceBrief}
	r.run = func(ctx context.Context, question string) (string, error) { return runHeadless(ctx, runner, question) }
	return r
}

// vendorJudge is the routing judge: a vendor run, asked of a process started
// ahead of the prompt when one waits (newReady).
type vendorJudge struct {
	vendorRun
	ready *headless.Standby[ids.TurnID]
}

// newVendorJudge builds the production judge.
func newVendorJudge(guard envc.VendorGuard, runner headless.Preparer, promptsDir string, log dlog.Logger, sched clock.Scheduler) *vendorJudge {
	prepare := func() (headless.Prepared, error) {
		if err := guard.Check(VendorSite); err != nil {
			return nil, &headless.Error{Cause: headless.CauseGuardRefused, Detail: err.Error()}
		}
		return runner.Prepare(routingRequest(""))
	}
	return &vendorJudge{
		vendorRun: newVendorRun(guard, runner, promptsDir),
		ready:     newReady(prepare, log, sched),
	}
}

// Prepare implements Judge.
func (j *vendorJudge) Prepare(ws ids.WorkspaceID, turn ids.TurnID) {
	j.ready.Start(turn, "", dlog.Context{dlog.KeyWorkspaceID: string(ws), "turn": string(turn)})
}

// Unprepare implements Judge.
func (j *vendorJudge) Unprepare(turn ids.TurnID) {
	j.ready.Drop(turn, "the running turn closed")
}

// Close implements Judge.
func (j *vendorJudge) Close() { j.ready.Close() }

func (j *vendorJudge) Judge(ctx context.Context, running, incoming string) (Verdict, error) {
	if ExplicitInterrupt(incoming) {
		return Verdict{Route: RouteInterrupt, Reason: ExplicitInterruptReason, FastPath: true}, nil
	}
	if err := j.guard.Check(VendorSite); err != nil {
		return Verdict{}, fmt.Errorf("classify the incoming prompt: %w", err)
	}
	if j.headless == nil || j.headless.Bin() == "" {
		return Verdict{}, fmt.Errorf("classify the incoming prompt: no vendor binary is configured")
	}

	brief, err := j.load(j.promptsDir, BriefRouting)
	if err != nil {
		return Verdict{}, fmt.Errorf("read the %s brief: %w", BriefRouting, err)
	}
	question, err := j.splice(brief, map[string]string{
		"token_interrupt":       TokenInterrupt,
		"token_after_tool_call": TokenAfterToolCall,
		"token_hold":            TokenHold,
		"running_turn":          running,
		"new_message":           incoming,
	})
	if err != nil {
		return Verdict{}, fmt.Errorf("splice the %s brief: %w", BriefRouting, err)
	}

	out, process, err := j.ask(ctx, question)
	if err != nil {
		return Verdict{Process: process}, fmt.Errorf("run the routing classifier: %w", err)
	}
	switch answerToken(out) {
	case TokenInterrupt:
		return Verdict{Route: RouteInterrupt, Reason: vendorInterruptReason, Process: process}, nil
	case TokenAfterToolCall:
		return Verdict{Route: RouteAfterToolCall, Reason: vendorAfterToolCallReason, Process: process}, nil
	case TokenHold:
		return Verdict{Route: RouteQueue, Reason: vendorHoldReason, Process: process}, nil
	default:
		return Verdict{Process: process}, fmt.Errorf("the routing classifier answered %q, which is none of %s, %s or %s",
			strings.TrimSpace(out), TokenInterrupt, TokenAfterToolCall, TokenHold)
	}
}

// ask puts the question to the process that waits, or to one started for it
// when none does, or when the one that waited ended before it took the
// question. It answers the reply and which of the two was asked. RunTimeout
// bounds the two together: one prompt waits for one classification.
func (j *vendorJudge) ask(ctx context.Context, question string) (string, Process, error) {
	ctx, done := clock.System{}.WithTimeout(ctx, RunTimeout)
	defer done()
	if ready := j.ready.Take(); ready != nil {
		resp, err := ready.Ask(ctx, question)
		if !errors.Is(err, headless.ErrEndedUnasked) {
			return resp.Text, ProcessReady, err
		}
	}
	out, err := j.run(ctx, question)
	return out, ProcessCold, err
}

// spliceBrief is the production splicer: the brief's own substitution.
func spliceBrief(brief prompts.Prompt, values map[string]string) (string, error) {
	return brief.Splice(values)
}

// routingRequest is the one shape every classification is asked in: plain text
// under the classifier's own guard site. A process started ahead of its prompt
// carries no question yet.
func routingRequest(question string) headless.Request {
	return headless.Request{
		Kind:    headless.KindInference,
		Site:    VendorSite,
		Prompt:  question,
		Timeout: RunTimeout,
	}
}

// runHeadless is the production runner: the shared headless client, asked
// with a process of its own.
func runHeadless(ctx context.Context, runner headless.Runner, question string) (string, error) {
	resp, err := runner.Run(ctx, routingRequest(question))
	if err != nil {
		return "", err
	}
	return resp.Text, nil
}
