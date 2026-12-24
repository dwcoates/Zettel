package merge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/handovercheck"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/resolve/footer"
)

// This file is the gate's HANDOVER CHECK (internal/handovercheck): for a
// landing whose suites pass, the target tip's build, which serves when the
// landing deploys, and the branch's build, which joins it, are run through
// one handover against one state file. The suites cannot prove it: each runs
// one build's reader on both sides (2026-12-05: an additive wsm step the
// serving build could not read landed, and every workspace read failed until
// a forced bounce).
//
// IT RUNS BESIDE THE SUITES, AND ITS VERDICT IS READ ONLY ONCE THEY PASS
// (gateBesideHandover), so a branch that does not build or whose tests fail
// goes to its fixing attempts first, whatever the check found. It runs alone
// for a landing with no suites left to run: a reused pass
// (checkHandoverAlone), and a merge queue lead's direct remediation
// (remediationGate), which runs it after them.
//
// A CHECK BELONGS TO THE ONE TIP AND HEAD IT WAS STARTED ON. Whoever starts one
// stops it before returning (handoverCheck.stop), and stop returns only once
// the check's processes and files are gone. So no check is running when a
// fixing attempt edits the worktree the check builds from, none outlives the
// merge or the daemon's exit, and no verdict is read for another head.
//
// AN INCOMPATIBLE BRANCH FAILS ITS MERGE, with no fixing attempt: the repair
// is a design decision about a migration (split it into an additive step and
// a contract step), which belongs to the branch's author, never to a fixing
// turn's attempt to make a gate pass. A CHECK THAT COULD NOT RUN (an
// unreadable tip, a tip probe that does not build, a check past its bound)
// fails the merge too, said as the check's own failure: the gate never lands
// what it could not check.

const opHandoverCheck = "daemon.merge.handover_check"

// handoverCheckResult is a check's end: Failed names the branch's
// incompatibility, empty when it is compatible, skipped or exempt; Log is the
// check's whole output.
type handoverCheckResult struct {
	Failed string
	Log    string
}

// HandoverLogPath is where the handover check of KEY (a merge's lease, a
// remediation's workspace) at HEAD keeps its whole output, among the queue's
// logs.
func HandoverLogPath(stateDir, key, head string) string {
	return filepath.Join(LogsDir(stateDir), fmt.Sprintf("%s-handover-%s.log", key, short(head)))
}

// handoverCheck is one handover check going on, or ended.
type handoverCheck struct {
	log    dlog.Logger
	fields dlog.Context
	began  time.Time
	now    func() time.Time
	cancel context.CancelCauseFunc

	// ended closes once the check is over and its work directory removed. The
	// fields below are written before that, and read only after.
	ended   chan struct{}
	took    time.Duration
	path    string
	verdict handovercheck.Verdict
	// unselected says why the branch needs no check, and unasked why the
	// tested tree could not say whether it does.
	unselected string
	unasked    error
	err        error

	// settled reports that the check's end was recorded.
	settled bool
}

// errHandoverUnwanted stops a check whose verdict nobody will read.
var errHandoverUnwanted = errors.New("merge: nobody reads the handover check's verdict: its gate did not pass, or its merge ended first")

// leftoverError is a check that could not remove its work directory.
type leftoverError struct {
	dir string
	err error
}

func (e *leftoverError) Error() string {
	return fmt.Sprintf("remove its work directory %s: %v", e.dir, e.err)
}
func (e *leftoverError) Unwrap() error { return e.err }

// startHandoverCheck starts the handover check of the branch in DIR at HEAD,
// rebased onto TIP, recording its end through LOG. KEY names its log file; SCRIPT
// and WORKSPACE ask the tree whether the change tests the daemon, which is what
// the state probe builds from. The caller always stops it, having read its
// verdict or not.
func (o *orchestrator) startHandoverCheck(ctx context.Context, log dlog.Logger, key, dir, tip, head, script, workspace string) *handoverCheck {
	ctx, cancel := context.WithCancelCause(ctx)
	c := &handoverCheck{
		log: log, fields: dlog.Context{"key": key, "dir": dir, "tip": tip, "head": head},
		began: o.deps.Now(), now: o.deps.Now, cancel: cancel, ended: make(chan struct{}),
		path: HandoverLogPath(o.deps.StateDir, key, head),
	}
	inflight.Go(func() {
		defer close(c.ended)
		c.run(ctx, o, key, dir, tip, head, script, workspace)
		c.took = c.now().Sub(c.began)
	})
	return c
}

// run is the check, from whether the branch needs one to its verdict.
func (c *handoverCheck) run(ctx context.Context, o *orchestrator, key, dir, tip, head, script, workspace string) {
	paths, err := o.deps.Git.ChangedPaths(ctx, dir, tip+".."+head)
	switch {
	case ctx.Err() != nil:
		c.err = context.Cause(ctx)
		return
	case err != nil:
		c.log.Warn(opHandoverCheck, "the branch's changed paths could not be read; the handover check runs", withField(c.fields, "error", err.Error()))
	default:
		selection, err := o.answeredSelection(ctx, c.log, dir, script, workspace, changedPathsRequest(paths))
		switch {
		case ctx.Err() != nil:
			c.err = context.Cause(ctx)
			return
		case err != nil:
			c.unasked = err
			return
		case !selection.TestsDaemon:
			c.unselected = strings.Join(selection.Suites, ",")
			c.path = ""
			return
		}
	}
	c.verdict, c.err = o.runHandoverCheck(ctx, c.log, key, dir, tip, c.path)
}

// await waits for the check's end, records it and answers it. An error is a
// check that could not run, or CTX's own ending, which cuts the check short.
func (c *handoverCheck) await(ctx context.Context) (handoverCheckResult, error) {
	asked := c.now()
	<-c.ended
	if ctx.Err() != nil {
		// THE CHECK WAS CUT WITH ITS CALLER, so it judged nothing: stop
		// records it, and the caller ends the way its context says.
		return handoverCheckResult{}, context.Cause(ctx)
	}
	c.settled = true
	// THE LANDING WAITED only from when it asked: the rest ran beside it.
	fields := dlog.Merge(c.fields, dlog.Context{
		"check_seconds": c.took.Seconds(), "waited_seconds": c.now().Sub(asked).Seconds()})
	if c.unasked != nil {
		c.log.Error(opHandoverCheck, "whether the handover check applies could not be read from the tested tree; the landing fails", withField(fields, "error", c.unasked.Error()))
		return handoverCheckResult{}, fmt.Errorf("the handover check could not run: %w", c.unasked)
	}
	if c.path == "" {
		c.log.Debug(opHandoverCheck, "the branch changes nothing the state probe builds from; no handover check runs", withField(fields, "suites", c.unselected))
		return handoverCheckResult{}, nil
	}
	fields = withField(fields, "log", c.path)
	switch {
	case c.err != nil:
		c.log.Error(opHandoverCheck, "the handover check could not run; the landing fails", withField(fields, "error", c.err.Error()))
		return handoverCheckResult{}, fmt.Errorf("the handover check could not run: %w; its log is %s", c.err, c.path)
	case c.verdict.Skipped != "":
		c.log.Info(opHandoverCheck, "the handover check was skipped", withField(fields, "why", c.verdict.Skipped))
	case c.verdict.Exempt != "":
		c.log.Info(opHandoverCheck, "the branch is exempt from the handover check", withField(fields, "why", c.verdict.Exempt))
	case c.verdict.Failed != "":
		c.log.Info(opHandoverCheck, "the branch's build and the tip's cannot hand over to each other; the landing fails", withField(fields, "failed", c.verdict.Failed))
		return handoverCheckResult{Failed: c.verdict.Failed, Log: c.path}, nil
	default:
		c.log.Info(opHandoverCheck, "the handover check passed", fields)
	}
	return handoverCheckResult{Log: c.path}, nil
}

// stop ends the check and returns once it is over. A check whose verdict was
// not read is recorded as stopped, and what it could not end, a process or its
// work directory, at ERROR.
func (c *handoverCheck) stop() {
	c.cancel(errHandoverUnwanted)
	<-c.ended
	if c.settled {
		return
	}
	c.settled = true
	if c.path == "" {
		return
	}
	fields := dlog.Merge(c.fields, dlog.Context{"check_seconds": c.took.Seconds(), "log": c.path})
	var left *leftoverError
	if errors.As(c.err, &left) {
		c.log.Error(opHandoverCheck, "a stopped handover check left its work directory behind", dlog.Merge(fields, dlog.Context{"work_dir": left.dir, "error": left.err.Error()}))
	}
	var unkilled *handovercheck.UnkilledError
	if errors.As(c.err, &unkilled) {
		c.log.Error(opHandoverCheck, "a stopped handover check left processes it could not kill", withField(fields, "error", unkilled.Err.Error()))
	}
	if ended := errors.Join(c.unasked, c.err); ended != nil {
		fields = withField(fields, "error", ended.Error())
	}
	c.log.Info(opHandoverCheck, "the handover check was stopped with its verdict unread", dlog.Merge(fields, dlog.Context{"unread": fmt.Sprintf("%+v", c.verdict)}))
}

// checkHandover runs the handover check of the branch in DIR at HEAD, rebased
// onto TIP, from its start to its end.
func (o *orchestrator) checkHandover(ctx context.Context, log dlog.Logger, key, dir, tip, head, script, workspace string) (handoverCheckResult, error) {
	check := o.startHandoverCheck(ctx, log, key, dir, tip, head, script, workspace)
	defer check.stop()
	return check.await(ctx)
}

// handoverWorkPattern names the work directories of KEY's handover checks,
// beside their logs, its last star what os.MkdirTemp fills in.
func handoverWorkPattern(stateDir, key string) string {
	return filepath.Join(LogsDir(stateDir), key+"-handover-*.d")
}

// sweepHandoverWork removes, recording through LOG, every work directory a
// check of KEY left when its daemon died in it. KEY has no check going on. One
// that will not go is recorded and left: no later check uses it.
func (o *orchestrator) sweepHandoverWork(log dlog.Logger, key string) {
	pattern := handoverWorkPattern(o.deps.StateDir, key)
	left, err := filepath.Glob(pattern)
	if err != nil {
		log.Error(opHandoverCheck, "could not list the work directories of dead handover checks", dlog.Context{"key": key, "pattern": pattern, "error": err.Error()})
		return
	}
	for _, work := range left {
		if err := os.RemoveAll(work); err != nil {
			log.Error(opHandoverCheck, "could not remove the work directory of a dead handover check", dlog.Context{"key": key, "work_dir": work, "error": err.Error()})
			continue
		}
		log.Info(opHandoverCheck, "removed the work directory of a dead handover check", dlog.Context{"key": key, "work_dir": work})
	}
}

// runHandoverCheck runs a check of KEY with its output at PATH. ITS WORK
// DIRECTORY IS ITS OWN, made new and removed once the check ends: a build of a
// daemon that was killed in a check may still be writing into that check's.
func (o *orchestrator) runHandoverCheck(ctx context.Context, log dlog.Logger, key, dir, tip, path string) (v handovercheck.Verdict, err error) {
	o.sweepHandoverWork(log, key)
	if err := os.MkdirAll(LogsDir(o.deps.StateDir), 0o755); err != nil {
		return v, fmt.Errorf("make the directory of its work directory: %w", err)
	}
	parent, name := filepath.Split(handoverWorkPattern(o.deps.StateDir, key))
	work, err := os.MkdirTemp(parent, name)
	if err != nil {
		return v, fmt.Errorf("make its work directory: %w", err)
	}
	defer func() {
		if left := os.RemoveAll(work); left != nil {
			err = errors.Join(err, &leftoverError{dir: work, err: left})
		}
	}()
	out, err := createLog(path)
	if err != nil {
		return v, fmt.Errorf("make its log: %w", err)
	}
	defer func() { err = errors.Join(err, out.Close()) }()
	return o.deps.HandoverCheck(ctx, handovercheck.Request{
		Repo: dir, Tip: tip, WorkDir: work, Log: out,
	})
}

// gateBesideHandover runs the test gate on the rebased branch at HEAD, rebased
// onto TIP, with the handover check of that very tip and head beside it, and
// answers the gate's verdict. Once the gate passed, the pass is kept and the
// check's verdict read: a branch the check refuses answers the failed outcome
// too. On any other end of the gate the check is stopped, its verdict unread.
func (r *run) gateBesideHandover(ctx context.Context, round tabRound, tip, head string, checkpoint func(phase int) error) (gateVerdict, *outcome, error) {
	check, err := r.startHandoverCheck(ctx, tip, head)
	if err != nil {
		return gateVerdict{}, nil, err
	}
	defer check.stop()
	verdict, err := r.gatePhases(ctx, round, tip, head, checkpoint)
	if err == nil {
		err = stillWanted(ctx)
	}
	if err != nil || verdict.broken != "" || !verdict.result.Passed {
		return verdict, nil, err
	}
	if err := r.keepPass(ctx, tip, head); err != nil {
		return gateVerdict{}, nil, err
	}
	incompatible, err := r.handoverOutcome(ctx, check)
	return verdict, incompatible, err
}

// checkHandoverAlone runs the handover check of the rebased branch with no
// gate beside it, for a pass that stands from an earlier gate.
func (r *run) checkHandoverAlone(ctx context.Context, tip, head string) (*outcome, error) {
	check, err := r.startHandoverCheck(ctx, tip, head)
	if err != nil {
		return nil, err
	}
	defer check.stop()
	return r.handoverOutcome(ctx, check)
}

// startHandoverCheck starts the handover check of the queued merge's rebased
// branch at HEAD, rebased onto TIP.
func (r *run) startHandoverCheck(ctx context.Context, tip, head string) (*handoverCheck, error) {
	name, err := r.o.workspaceName(ctx, opHandoverCheck, r.ws)
	if err != nil {
		return nil, err
	}
	return r.o.startHandoverCheck(ctx, r.o.log(ctx, r.ws), string(r.lease.ID), r.subject.dir, tip, head, r.target.testScript(), name), nil
}

// handoverOutcome reads CHECK's verdict and answers the failed outcome when
// the branch's builds cannot hand over or the check could not run, and an
// error when the run was taken away while it waited.
func (r *run) handoverOutcome(ctx context.Context, check *handoverCheck) (*outcome, error) {
	result, err := check.await(ctx)
	if wanted := stillWanted(ctx); wanted != nil {
		return nil, wanted
	}
	switch {
	case err != nil:
		summary := err.Error()
		r.settleTesting(summary)
		out := failedIn(footer.FailedOther, summary)
		return &out, nil
	case result.Failed != "":
		summary := fmt.Sprintf("the handover check failed: %s; its log is %s", result.Failed, result.Log)
		r.settleTesting(summary)
		out := failedIn(footer.FailedTests, summary)
		return &out, nil
	}
	return nil, nil
}
