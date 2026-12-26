package merge

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/stateroot"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"
	repoconfigv1 "zettel/proto/repoconfig/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/leadlanding"
	"zettel/daemon/internal/lifecycleconfig"
	"zettel/daemon/internal/recordlock"
	"zettel/daemon/internal/scriptrunner"
)

// THE REMEDIATION'S FINISH (zettel.v1.FinishWorkspaceSuccess
// .landing_directly; owner ruling, 2026-11-14). A merge queue lead's
// `workspace finished` never joins the queue: THE FINISH HOLDS THE QUEUE
// ITSELF (owner ruling, 2026-11-22; deployHold), from its record until its
// deploy owes the chain's next check, whether or not a check is owed when it
// begins and whatever the lead decides of that check meanwhile, and every
// merge running in the queue is suspended for it (holdForFinish). The
// daemon:
//
//  1. GATES: the full suite runs in the workspace's worktree, as the queue's
//     gate runs it, on a branch that holds the main branch's tip. A branch
//     behind the tip, or a failing suite, resumes the workspace to rebase or
//     fix and finish again, up to MaxFixAttempts failed gates; past it, the
//     chain is escalated to the user.
//  2. LANDS directly on the main branch: the merge, changelog line and
//     version tag bin/land-direct.sh makes.
//  3. DEPLOYS: the workspace is closed as a landed merge closes it, and the
//     rollout starts. Only the deploy that covers the finish's landing (at
//     its commit, wsm.CoverDeployingLandings) takes the hold on: the write
//     that owes its check moves the finish to deployed (wsm.OweDeployCheck),
//     so the hold passes from the finish to that check with no instant
//     between, and a deploy that did not carry the fix leaves the finish
//     holding the queue; only the lead's approval of the check releases
//     the queue.
//
// A FINISH NOTHING FINISHES ANY MORE IS ENDED (abandonFinish), never left
// holding the queue for nobody: a gate given up past MaxFixAttempts, and a
// lead whose failed gate sent it back to fix and that stopped without
// finishing again (settleStoppedFix). An owed check is escalated to the user
// first, and holds the queue for them; with none owed the queue advances. So
// does a finish deploying in a repository that checks no deploys, whose
// deploy owes no check there (endUncheckedDeploys). A CHAIN'S END NEVER
// ENDS A FINISH UNDER WAY (wsm.EndRemediationFinishesOf forgets only deployed
// ones): an approval of an earlier deploy leaves the fix's finish holding the
// queue.
//
// EACH STEP IS RECORDED BEFORE IT STARTS (deploystate.RemediationFinish): the deploy
// restarts the daemon, and the one that serves after it carries on where the
// finish stood (resumeRemediationFinishes). A STEP THAT FAILS WITHOUT A CUT
// GOES BACK TO THE MEDIATOR (remediationStepFailed), never parks: nothing
// but a deploy restarts the daemon, and the deploy is what the finish owes.
// A FINISH MOVES WITH ITS LEAD'S WORKSPACE, and runs in one daemon at a time
// (finishrun.go).

// opRemediationFinish is the operation every remediation finish record is
// filed under.
const opRemediationFinish = "daemon.merge.deploy_remediation"

// The briefs a remediation finish resumes its workspace with.
const (
	// BriefRemediationGateFailed: the gate failed; fix and finish again.
	BriefRemediationGateFailed = "deploy-remediation-gate-failed"
	// BriefRemediationBehind: the branch does not hold the main branch's
	// tip, or did not merge cleanly; rebase and finish again.
	BriefRemediationBehind = "deploy-remediation-behind"
	// BriefRemediationFailed: a step of the finish failed (the landing
	// outlived its bound, git failed); bring the branch to the main
	// branch's tip and finish again.
	BriefRemediationFailed = "deploy-remediation-failed"
)

// The gate-round outcomes a remediation finish records
// (Meter.ObserveRemediationGateRounds).
const (
	RemediationGateLanded  = "landed"
	RemediationGateGivenUp = "given_up"
)

// landDirectScript is the direct landing's script, relative to Zettel's
// module root.
const landDirectScript = "bin/land-direct.sh"

// landDirectUnrecorded is land-direct.sh's exit for a landing the daemon did
// not record (lib-land-record.sh's LAND_RECORD_UNRECORDED): the branch HAS
// landed, and the finish records it itself.
const landDirectUnrecorded = 5

// landDirectRefused is land-direct.sh's exit for a landing its gate refused
// (lib-land-gate.sh's LAND_GATE_REFUSED): the branch is not rebased onto the
// main branch's head (the main branch moved while the gate ran), is dirty or
// checked out nowhere, or is not the commit gated. Every such refusal is the
// lead's to fix, so none parks the finish.
const landDirectRefused = 4

// LandsDirectly implements Orchestrator: WS is a merge queue lead, whose
// finish lands directly whichever work it finishes.
func (o *orchestrator) LandsDirectly(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	repo, err := o.directLandingRepo(ctx, ws)
	return repo != "", err
}

// directLandingRepo answers the queue WS is the merge queue lead of, empty
// when its finish goes through the queue.
func (o *orchestrator) directLandingRepo(ctx context.Context, ws ids.WorkspaceID) (mergestate.RepoKey, error) {
	repo, isLead, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil || !isLead {
		return "", err
	}
	return repo, nil
}

// FinishRemediation implements Orchestrator: records WS's finish at its gate
// and runs it, refusing a finish already running and a version increment
// that does not match the repository.
func (o *orchestrator) FinishRemediation(ctx context.Context, ws ids.WorkspaceID, version *mergestate.VersionIncrement) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	repo, err := o.directLandingRepo(ctx, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read the role of the workspace finishing", withField(fields, "error", err.Error()))
		return err
	}
	if repo == "" {
		err := fmt.Errorf("merge: workspace %s is no repository's merge queue lead", ws)
		o.deps.Log.Global().Error(opRemediationFinish, "a direct finish reached a workspace that lands through the queue", withField(fields, "error", err.Error()))
		return err
	}
	fields["repo"] = string(repo)
	target, err := o.remediationTarget(ctx, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read where the remediation lands", withField(fields, "error", err.Error()))
		return err
	}
	versioned := target.localMerge().GetVersionTag() != nil
	switch {
	case version == nil && versioned:
		return refuse(ArmVersionIncrementRequired, ws, "a remediation lands on the main branch of a versioned repository, so its finish gives its changelog line")
	case version != nil && !versioned:
		return unexpectedVersion(ws, reasonUnversionedRepository, "the repository's deploy config %s versions nothing", target.repoRoot)
	}
	// THE FINISH SERVES WHAT THE CHECK HOLDS THE MEDIATOR FOR: a fix it
	// dispatched, kept until its chain ends, or anything else (an escalation
	// the user settles with it), kept until its own deploy
	// (RemediationFinish.ServesEscalation).
	m, err := o.deps.DB.DeployCheckOf(ctx, repo)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read the check the finish serves", withField(fields, "error", err.Error()))
		return err
	}
	servesEscalation := m == nil || !m.Dispatched
	// A FINISH SENT BACK TO FIX stood at fixing since its workspace was sent
	// back: its fixing ends as the workspace finishes again.
	prior, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read the finish recorded for the workspace finishing", withField(fields, "error", err.Error()))
		return err
	}
	f, err := o.beginFinish(ctx, deploystate.RemediationFinish{Workspace: ws, Repo: repo, StartedAt: o.deps.Now(), Version: version, ServesEscalation: servesEscalation}, fields)
	if err != nil {
		return err
	}
	if prior != nil && prior.Step == deploystate.RemediationFixing {
		o.observeActivity(LeadActivityFixing, ActivityRefinished, prior.StepAt)
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the remediation finished; its gate runs, and the finish holds the queue until its deploy is approved", withField(fields, "gate_rounds", f.GateRounds))
	o.holdForFinish(context.WithoutCancel(ctx), repo, fields)
	o.startRemediationFinish(f, true)
	return nil
}

// endLeakedGivenUpFinish ends WS's recorded finish when it is one a fix was
// given up on and nothing ended: it stands at gating with its rounds spent
// (MaxFixAttempts) and no run of it goes in this daemon. Giving a fix up ends
// its finish (giveUpRemediation), so such a row was left by a daemon that did
// not, and it would refuse every later finish of WS.
func (o *orchestrator) endLeakedGivenUpFinish(ctx context.Context, ws ids.WorkspaceID, fields dlog.Context) error {
	f, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read the finish recorded for the workspace finishing", withField(fields, "error", err.Error()))
		return err
	}
	if f == nil || f.Step != deploystate.RemediationGating || f.GateRounds < MaxFixAttempts {
		return nil
	}
	o.mu.Lock()
	running := o.remediationRuns[ws] != nil
	o.mu.Unlock()
	if running {
		return nil
	}
	return o.endGivenUpFinish(ctx, *f, withField(fields, "leaked", true))
}

// endGivenUpFinish ends F's finish, whose fix was given up: nothing finishes
// it now. It is recorded once, at INFO.
func (o *orchestrator) endGivenUpFinish(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) error {
	ended, err := o.endFinish(ctx, f, leadlanding.GivenUp)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "the finish of a given-up fix could not be ended", withField(fields, "error", err.Error()))
		return err
	}
	if ended {
		o.recordGivenUp(f, fields)
	}
	return nil
}

// recordGivenUp records the end of F, whose fix was given up.
func (o *orchestrator) recordGivenUp(f deploystate.RemediationFinish, fields dlog.Context) {
	o.deps.Log.Global().Info(opRemediationFinish, "the finish of a given-up fix was ended", withField(withField(withField(fields, "workspace", string(f.Workspace)), "repo", string(f.Repo)), "gate_rounds", f.GateRounds))
}

// holdForFinish has REPO's queue take the hold its lead's finish, just
// recorded, puts on it, as a pause takes its own: every merge running in it
// is suspended at its step and taken straight back, waiting there until the
// lead approves a deploy (suspendDeployCheck), so no merge's tests run
// beside the fix's gate. The roster draws the hold at once. A merge that
// could not be suspended is recorded; it runs on to its next step, which
// reads the hold.
func (o *orchestrator) holdForFinish(ctx context.Context, repo mergestate.RepoKey, fields dlog.Context) {
	if err := o.suspendHeld(ctx, []mergestate.RepoKey{repo}, suspendDeployCheck); err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not suspend every merge running in the queue the finish holds; one that runs on stops at its next step", withField(fields, "error", err.Error()))
	}
	o.republishDeployCheck(ctx, repo)
}

// remediationTarget is the deploy config of the repository remediation WS
// lands in: its main worktree's.
func (o *orchestrator) remediationTarget(ctx context.Context, ws ids.WorkspaceID) (deployTarget, error) {
	record, err := o.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return deployTarget{}, err
	}
	main, err := o.deps.Git.MainWorktree(ctx, record.Dir)
	if err != nil {
		return deployTarget{}, err
	}
	return o.deployTargetFor(ctx, ws, main)
}

// resumeRemediationFinishes takes up every remediation finish recorded: the
// daemon that serves the queues after a restart carries each on from the
// step it stood at.
func (o *orchestrator) resumeRemediationFinishes(ctx context.Context) {
	o.takeUpFinishes(ctx, func(ids.WorkspaceID) bool { return true })
}

// takeUpFinishes takes up every remediation finish recorded whose workspace
// WANTED names and this daemon serves.
func (o *orchestrator) takeUpFinishes(ctx context.Context, wanted func(ids.WorkspaceID) bool) {
	finishes, err := o.deps.DB.RemediationFinishes(ctx)
	if err != nil {
		o.deployCheckFailed(ctx, nil, logsite.Msg("could not read the remediation finishes to take up"), err)
		return
	}
	for _, f := range finishes {
		if !wanted(f.Workspace) {
			continue
		}
		fields := dlog.Context{dlog.KeyWorkspaceID: string(f.Workspace), "repo": string(f.Repo)}
		// A FINISH IS TAKEN UP ONLY WHERE ITS MEDIATOR IS SERVED, as a round
		// is (Check): it shows and briefs the lead, and settling one it
		// stopped escalates through it. The lead's adoption here takes it
		// up (checkAdopted).
		standing, err := o.deps.Standing.ServingStanding(f.Workspace)
		if err != nil {
			o.deployCheckFailed(ctx, fields, logsite.Msg("could not read whether this daemon serves the remediation's workspace; its finish is not taken up, and the next pass takes it up"), err)
			continue
		}
		if standing != ServedHere {
			o.leadNotServed(withField(fields, "finish_step", string(f.Step)), standing)
			continue
		}
		// A FINISH SENT BACK TO FIX WHOSE MEDIATOR STOPPED while no daemon
		// served the queues has no turn's end left to settle it.
		if f.Step == deploystate.RemediationFixing {
			o.settleStoppedFix(f.Repo, f.Workspace, fields)
			continue
		}
		o.startRemediationFinish(f, false)
	}
}

// startRemediationFinish runs finish F from the step recorded, inside the
// deploy check's lifetime, unless a run of it is already going here or its
// workspace is handed on. ACCEPTED is a finish its lead just made.
//
// A RUN FOUND ENDING IS FOLLOWED BY ANOTHER: one cut by a suspension this
// daemon has since taken back, or one that sent back the finish the lead has
// just made again. A run a pass already started of the very finish ACCEPTED is
// the finish's own, and nothing follows it (finishRun.end).
func (o *orchestrator) startRemediationFinish(f deploystate.RemediationFinish, accepted bool) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(f.Workspace), "repo": string(f.Repo)}
	life, leave, entered := o.enterDeployCheck()
	if entered {
		o.mu.Lock()
		// THE EXIT TOOK EVERY RUN UNDER THIS LOCK (endFinishesLocked), so one
		// registered after it would be cut by nothing. Past this the lock is
		// held.
		if o.draining {
			o.mu.Unlock()
			leave()
			entered = false
		}
	}
	if !entered {
		o.deps.Log.Global().Info(opRemediationFinish, deployCheckNotRun, fields)
		return
	}
	if o.handedOnLocked(f.Workspace) {
		o.mu.Unlock()
		leave()
		o.deps.Log.Global().Info(opRemediationFinish, "the merge queue lead's workspace is handed on, so its finish does not start here; the daemon that serves the workspace next carries it on", fields)
		return
	}
	if o.landingLeftLocked(f.Workspace) {
		o.mu.Unlock()
		leave()
		o.deps.Log.Global().Info(opRemediationFinish, "the merge queue lead's last landing still runs, so its finish does not start; the landing's end starts it", fields)
		return
	}
	delete(o.finishMoves, f.Workspace)
	if running := o.remediationRuns[f.Workspace]; running != nil {
		running.again = running.again || running.letGo != nil
		if accepted {
			running.accepted = f.StepAt
		}
		o.mu.Unlock()
		leave()
		return
	}
	ctx, r := o.newFinishRunLocked(life, f.Workspace)
	endLanding := func() {}
	if landsFrom(f.Step) {
		endLanding = o.beginLandingLocked()
	}
	o.mu.Unlock()
	run := func() {
		defer endLanding()
		if o.runFinishOnce(ctx, r, f, leave) {
			o.deps.Log.Global().Info(opRemediationFinish, "the merge queue lead's finish was asked for again while its last run ended; it runs again", fields)
			o.startRemediationFinish(f, false)
		}
	}
	if !o.async {
		run()
		return
	}
	inflight.Go(run)
}

// runFinishOnce is run R of finish F from its start to its end, answering
// whether another was asked for meanwhile. THE FINISH IS READ AGAIN ONCE THE
// RUN IS REGISTERED: F was read before it, and an earlier run, here or in the
// daemon that handed the workspace on, may have moved it since.
func (o *orchestrator) runFinishOnce(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, leave func()) (again bool) {
	defer leave()
	defer func() { again = r.end() }()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(f.Workspace), "repo": string(f.Repo)}
	r.step = f.Step
	recorded, err := o.deps.DB.RemediationFinishOf(ctx, f.Workspace)
	if err != nil {
		o.finishStepEnded(ctx, r, f, withField(fields, "step", string(f.Step)), err)
		return
	}
	if recorded == nil {
		o.deps.Log.Global().Info(opRemediationFinish, "the merge queue lead's finish ended before its run began; nothing is left to carry on", fields)
		return
	}
	r.step = recorded.Step
	if recorded.Step == deploystate.RemediationGating {
		o.mu.Lock()
		r.took = recorded.StepAt
		o.mu.Unlock()
		err := o.awaitFinishingTurn(ctx, *recorded)
		if err == nil {
			err = r.carry(ctx, actStoreWrite, func() error {
				o.republishDeployCheck(ctx, recorded.Repo)
				return nil
			})
		}
		if err != nil {
			o.finishStepEnded(ctx, r, *recorded, withField(fields, "step", string(recorded.Step)), err)
			return
		}
	}
	o.finishFromStep(ctx, r, *recorded)
	return
}

// awaitFinishingTurn waits for the turn that finished F to end before its
// gate runs, its queue redrawn after it: the gate reads the worktree the
// turn worked in. THE TURN IS NEVER CUT (owner ruling, 2026-11-17): a finish
// command cut mid-run is saved in the transcript as "User rejected tool use",
// which the lead then read as the user's rejection of its own finish.
// ITS SESSION RUNS ON (owner ruling, 2026-11-20): the lead stands in
// remote control for good, and ending its session after a finish severed the
// user's connection to it. CTX IS THE MEDIATION'S LIFETIME, NEVER THE FINISH
// REQUEST'S. An await that fails is recorded and the finish goes on: the fix
// still lands. Only a wait CTX itself ended is answered as an error.
//
// THE TURNS AWAITED ARE THOSE OPEN SINCE BEFORE THE FINISH. A finish taken up
// by another daemon awaits the same turn, which goes on across the move, and
// never one the user has begun with the lead since.
func (o *orchestrator) awaitFinishingTurn(ctx context.Context, f deploystate.RemediationFinish) error {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(f.Workspace), "repo": string(f.Repo)}
	open, err := o.deps.DB.OpenTurns(ctx, f.Workspace)
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "the finished workspace's open turns could not be read; its gate runs without waiting for them", withField(fields, "error", err.Error()))
		return nil
	}
	for _, turn := range open {
		if turn.StartedAt.After(f.StepAt) {
			continue
		}
		_, err := o.deps.AwaitTurnEnd(ctx, f.Workspace, turn.ID)
		if ctx.Err() != nil {
			return context.Cause(ctx)
		}
		if err != nil {
			o.deps.Log.Global().Error(opRemediationFinish, "the finished workspace's turn could not be awaited; its gate runs without waiting for it", withField(withField(fields, "turn", string(turn.ID)), "error", err.Error()))
			return nil
		}
	}
	return nil
}

// finishFromStep carries finish F on, in run R, from its step to the
// deploy.
func (o *orchestrator) finishFromStep(ctx context.Context, r *finishRun, f deploystate.RemediationFinish) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(f.Workspace), "repo": string(f.Repo), "step": string(f.Step), "gate_rounds": f.GateRounds}
	var err error
	switch f.Step {
	case deploystate.RemediationGating:
		err = o.remediationGate(ctx, r, f, fields)
	case deploystate.RemediationLanding:
		err = o.remediationLand(ctx, r, f, fields)
	case deploystate.RemediationDeploying:
		err = o.remediationDeploy(ctx, f, fields)
	case deploystate.RemediationFixing, deploystate.RemediationDeployed:
		// THE WORKSPACE'S NEXT FINISH TAKES IT ON, or the chain's end.
		return
	}
	if err != nil {
		o.finishStepEnded(ctx, r, f, fields, err)
	}
}

// finishStepEnded judges ERR, which ended run R of finish F short: the run
// moved with its workspace, was cut by the daemon's exit, left its landing
// running (runLanding recorded it), or its step failed.
func (o *orchestrator) finishStepEnded(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, fields dlog.Context, err error) {
	if o.finishCutShort(ctx, r, fields, "the remediation's finish", err) || errors.Is(err, errLandingLeft) {
		return
	}
	o.remediationStepFailed(ctx, r, f, fields, err)
}

// finishCutShort answers whether ERR, the failure of what WHAT says, is run R
// letting go, for its workspace's move or the daemon's exit, and records it. A
// CUT IS LEFT FOR THE NEXT DAEMON, which takes the finish up from the step it
// stands at (resumeRemediationFinishes). A finish the run put before the user
// ended there, so nothing of it is left to say.
func (o *orchestrator) finishCutShort(ctx context.Context, r *finishRun, fields dlog.Context, what string, err error) bool {
	if r.over && ctx.Err() != nil {
		return true
	}
	return o.movedWithWorkspace(ctx, r, fields, err) || o.deployCheckCut(ctx, fields, what, err)
}

// remediationStepFailed sends the finish of F's workspace, whose step failed
// with ERR (no cut), back to its lead to finish again, never leaving it
// parked (2026-11-27: a landing cut by its bound after its merge parked the
// finish at landing, and nothing restarts the daemon that would take it up,
// so the queue stayed held for two days). The send-back counts a round, so
// past MaxFixAttempts the chain goes to the user (resumeRemediation). A
// send-back that fails ends the finish and puts it before the user
// (abandonFinish), so the queue is not held for nobody; only when that fails
// too does the finish stand, recorded at ERROR.
func (o *orchestrator) remediationStepFailed(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, fields dlog.Context, err error) {
	o.deps.Log.Global().Error(opRemediationFinish, "the remediation's finish step failed; it goes back to its lead to finish again", withField(fields, "error", err.Error()))
	resumeErr := o.sendFailedStepBack(ctx, r, &f, fields, err)
	if resumeErr == nil {
		return
	}
	if o.finishCutShort(ctx, r, fields, "the send-back of the remediation's failed finish step", resumeErr) {
		return
	}
	abandonErr := r.carry(ctx, actPutBeforeUser, func() error {
		return o.abandonUnsent(ctx, r, f, resumeErr, fields)
	})
	if abandonErr != nil && !o.finishCutShort(ctx, r, fields, "putting the remediation's failed finish before the user", abandonErr) {
		o.deps.Log.Global().Error(opRemediationFinish, "the remediation's failed finish could not be sent back to its lead nor put before the user; it holds the queue until a daemon takes it up", withField(withField(fields, "resume_error", resumeErr.Error()), "error", abandonErr.Error()))
	}
}

// abandonUnsent puts run R's finish F, whose send-back failed with SENDERR,
// before the user (abandonFinish): nobody was told to finish it again.
func (o *orchestrator) abandonUnsent(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, sendErr error, fields dlog.Context) error {
	summary := fmt.Sprintf("the merge queue lead's finish failed at its %s step and could not be sent back to it; the queue waits for you", f.Step)
	if err := o.abandonFinish(ctx, f, summary, o.endGivenUpFinish, withField(withField(fields, "resume_error", sendErr.Error()), "failed_step", string(f.Step))); err != nil {
		return err
	}
	r.over = true
	return nil
}

// sendFailedStepBack resumes F's lead with BriefRemediationFailed for
// the step that failed with ERR. F is read again first, into *F: the run
// moves the finish on in its own copy (a gate that passes lands in the same
// run), so the step that failed and the commit gated are the recorded ones.
// The brief says whether the gated commit is already on the main branch, so
// the lead knows a landing cut after its merge is completed, not merged
// again (bin/land-direct.sh).
func (o *orchestrator) sendFailedStepBack(ctx context.Context, r *finishRun, f *deploystate.RemediationFinish, fields dlog.Context, err error) error {
	recorded, readErr := o.deps.DB.RemediationFinishOf(ctx, f.Workspace)
	if readErr != nil {
		return readErr
	}
	if recorded == nil {
		return fmt.Errorf("merge: the remediation finish of %s ended before its failed %s step could be sent back", f.Workspace, f.Step)
	}
	// ONLY A STEP UNDER WAY GOES BACK: a finish already fixing was sent back
	// by the step itself, whose brief then failed, and is not counted twice.
	switch recorded.Step {
	case deploystate.RemediationGating, deploystate.RemediationLanding, deploystate.RemediationDeploying:
	default:
		return fmt.Errorf("merge: the remediation finish of %s stands at %s, which no failed step sends back", f.Workspace, recorded.Step)
	}
	*f = *recorded
	target, readErr := o.remediationTarget(ctx, f.Workspace)
	if readErr != nil {
		return readErr
	}
	mainBranch, readErr := o.deps.Git.CurrentBranch(ctx, target.repoRoot)
	if readErr != nil {
		return readErr
	}
	landed := "no: the finish failed before its gate passed, so no commit of yours was gated"
	if f.GatedHead != "" {
		onMain, readErr := o.deps.Git.IsAncestor(ctx, target.repoRoot, f.GatedHead, "HEAD")
		if readErr != nil {
			return readErr
		}
		landed = fmt.Sprintf("no: your gated commit %s is not on %s", shortSHA(f.GatedHead), mainBranch)
		if onMain {
			landed = fmt.Sprintf("yes: your gated commit %s is already on %s, so your next finish completes its landing (the changelog line, the version tag and the landing's record) without merging it again", shortSHA(f.GatedHead), mainBranch)
		}
	}
	values := map[string]string{"main_branch": mainBranch, "step": string(f.Step), "why": err.Error(), "landed": landed}
	return o.resumeRemediation(ctx, r, *f, BriefRemediationFailed, values, withField(fields, "failed_step", string(f.Step)))
}

// remediationGate runs the full gate on F's branch and moves the finish on:
// to the landing on a pass, back to its workspace to fix or rebase on a
// failure, to the user past MaxFixAttempts failed gates.
func (o *orchestrator) remediationGate(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, fields dlog.Context) error {
	record, err := o.deps.DB.Workspace(ctx, f.Workspace)
	if err != nil {
		return err
	}
	target, err := o.remediationTarget(ctx, f.Workspace)
	if err != nil {
		return err
	}
	mainBranch, err := o.deps.Git.CurrentBranch(ctx, target.repoRoot)
	if err != nil {
		return err
	}
	tip, err := o.deps.Git.ResolveRef(ctx, target.repoRoot, "HEAD")
	if err != nil {
		return err
	}
	holds, err := o.deps.Git.IsAncestor(ctx, record.Dir, tip, "HEAD")
	if err != nil {
		return err
	}
	if !holds {
		why := fmt.Sprintf("your branch does not hold %s's tip %s", mainBranch, shortSHA(tip))
		return o.resumeRemediation(ctx, r, f, BriefRemediationBehind, map[string]string{"main_branch": mainBranch, "why": why}, withField(fields, "main_tip", tip))
	}
	// THE COMMIT THE GATE TESTS is read before it runs and again after it
	// passes: what landed must be what passed, so the landing does not run
	// the suite a second time (bin/land-direct.sh --gated-at).
	gated, err := o.deps.Git.ResolveRef(ctx, target.repoRoot, record.Branch)
	if err != nil {
		return err
	}
	argv := o.deps.TestCommand(record.Dir, target.testScript(), record.Name)
	if len(argv) == 0 {
		return fmt.Errorf("merge: no test command is configured for the remediation's gate")
	}
	// THE ATTEMPT IS DRAWN IN THE MEDIATOR'S FEED AS IT RUNS (fixgate.go).
	// THE TESTED TREE SAYS WHAT A FULL RUN OF IT RUNS (suiteselect.go).
	selection, unanswered, err := o.selectSuites(ctx, o.deps.Log.Global(), record.Dir, target.testScript(), record.Name,
		everySuiteRequest("the remediation's gate runs the full suite"))
	// A QUERY CUT FOR ITS WORKSPACE'S MOVE FAILED NOTHING, as a gate cut for it.
	if movedUnder(ctx) {
		return context.Cause(ctx)
	}
	if err != nil {
		o.newFixGateRun(f, nil, fields).failed("the gate could not run: " + err.Error())
		return err
	}
	card := o.newFixGateRun(f, selection.Suites, fields)
	archive := card.log.path
	argv = gateArgv(append([]string(nil), argv...), o.deps.TestMetricsRoot, card.log.events, nil)
	// THE RESULTS FILE'S DIRECTORY EXISTS BEFORE THE RUNNER OPENS IT: the
	// remediation's archive is written only after its run.
	if err := stateroot.MkdirBelow(o.deps.StateDir, filepath.Dir(card.log.events), 0o755); err != nil {
		card.failed("the gate could not run: " + err.Error())
		return fmt.Errorf("merge: make the remediation gate's log directory: %w", err)
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the remediation's full gate started", withField(fields, "archive", archive))
	testing := o.deps.Now()
	var result GateResult
	if unanswered != nil {
		// A SCRIPT THAT COULD NOT ANSWER ENDS THE GATE AS ITS RUN WOULD: its
		// output is the attempt's log, judged by its exit status.
		result, err = archivedGate(archive, *unanswered)
	} else {
		result, err = o.runRemediationGate(ctx, record.Dir, argv, archive, card.line)
	}
	// A GATE CUT FOR ITS WORKSPACE'S MOVE JUDGED NOTHING: its card stays live,
	// and the attempt that runs it again draws the same card.
	if movedUnder(ctx) {
		return context.Cause(ctx)
	}
	if err != nil {
		o.observeActivity(LeadActivityTesting, ActivityDidNotRun, testing)
		card.failed("the gate could not run: " + err.Error())
		return err
	}
	if why, broken := gateDidNotRun(result.ExitCode); broken {
		o.observeActivity(LeadActivityTesting, ActivityDidNotRun, testing)
		card.failed("the gate did not run: " + why)
		return fmt.Errorf("merge: the remediation's gate did not run: %s; the whole run is archived at %s", why, archive)
	}
	var found failingTests
	err = r.carry(ctx, actStoreWrite, func() error {
		// THE REMEDIATION'S GATE IS READ FOR RACES as a merge's is.
		o.observeGateRaces(ctx, f.Repo, record.Name, card.log.events, archive, testing)
		if result.Passed {
			return nil
		}
		reading := dlog.Merge(fields, dlog.Context{"archive": archive})
		ran, err := gateResults(o.deps.Log.Global(), opRemediationFinish, reading, card.log.events)
		if err != nil {
			return fmt.Errorf("read the failing cases: %w", err)
		}
		found, err = readFailingTests(result.Tail, ran, record.Dir, func() (treeRoster, error) { return selection.Roster, nil })
		if err != nil {
			return fmt.Errorf("read the failing cases: %w", err)
		}
		logWidened(o.deps.Log.Global(), opRemediationFinish, reading, found)
		return o.recordFailingCases(ctx, f.Workspace, found, dlog.Merge(fields, dlog.Context{"archive": archive}))
	})
	// THE RUN LET GO UNDER THE VERDICT (its workspace's move, or the daemon's
	// exit), which was not acted on: the next daemon gates again.
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if !result.Passed {
		o.observeActivity(LeadActivityTesting, ActivityFailed, testing)
		if err != nil {
			card.failed("the suite failed, and its failing cases could not be recorded: " + err.Error())
			return err
		}
		failing := found.render(gateFailingIntro, archive)
		card.failed(fmt.Sprintf("the suite failed (exit %d); the fix goes back to work", result.ExitCode))
		o.deps.Log.Global().Info(opRemediationFinish, "the remediation's full gate failed", withField(withField(fields, "archive", archive), "exit_code", result.ExitCode))
		return o.resumeRemediation(ctx, r, f, BriefRemediationGateFailed, map[string]string{"archive_path": archive, "failing_tests": failing}, fields)
	}
	o.observeActivity(LeadActivityTesting, ActivityPassed, testing)
	card.passed()
	after, err := o.deps.Git.ResolveRef(ctx, target.repoRoot, record.Branch)
	if err != nil {
		return err
	}
	if after != gated {
		why := fmt.Sprintf("your branch moved from %s to %s while its gate ran, so what passed is not what would land", shortSHA(gated), shortSHA(after))
		return o.resumeRemediation(ctx, r, f, BriefRemediationBehind, map[string]string{"main_branch": mainBranch, "why": why}, withField(fields, "gated", gated))
	}
	// THE SUITES PASSED, SO THE HANDOVER IS CHECKED (handovergate.go): a
	// remediation lands and deploys as a queued merge does.
	handover, err := o.checkHandover(ctx, o.deps.Log.Global(), string(f.Workspace), record.Dir, tip, gated, target.testScript(), record.Name)
	if err != nil {
		return err
	}
	if handover.Failed != "" {
		failing := fmt.Sprintf("The handover check failed: %s\nIts whole output is %s.", handover.Failed, handover.Log)
		return o.resumeRemediation(ctx, r, f, BriefRemediationGateFailed, map[string]string{"archive_path": handover.Log, "failing_tests": failing}, withField(fields, "handover_log", handover.Log))
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the remediation's full gate passed; it lands", withField(withField(fields, "archive", archive), "gated", gated))
	err = r.carry(ctx, actStoreWrite, func() error {
		moved, err := o.deps.DB.PassRemediationGate(ctx, f.Workspace, gated, o.deps.Now())
		if err != nil || !moved {
			return finishMoved(err, moved, f, deploystate.RemediationLanding)
		}
		r.step = deploystate.RemediationLanding
		o.republishDeployCheck(ctx, f.Repo)
		return nil
	})
	if err != nil {
		return err
	}
	f.Step, f.GatedHead = deploystate.RemediationLanding, gated
	return o.remediationLand(ctx, r, f, withField(fields, "step", string(f.Step)))
}

// runRemediationGate runs ARGV in DIR, handing each line to ONLINE as it is
// written and writing every line to ARCHIVE, and answers the run.
func (o *orchestrator) runRemediationGate(ctx context.Context, dir string, argv []string, archive string, onLine func(string)) (GateResult, error) {
	measured, err := o.deps.TestRunner.RunLinesMeasured(ctx, dir, argv, onLine)
	if err != nil {
		return GateResult{}, fmt.Errorf("merge: run the remediation's gate: %w", err)
	}
	return archivedGate(archive, measured)
}

// archivedGate writes a remediation gate's run to ARCHIVE and answers it.
func archivedGate(archive string, measured scriptrunner.Run) (GateResult, error) {
	// THE ARCHIVE IS THE ONLY ACCOUNT OF A FAILURE THAT SURVIVES THE RUN, so
	// a gate whose log failed is an unrunnable gate rather than a lost log.
	if err := writeLog(archive, measured.Output); err != nil {
		return GateResult{}, fmt.Errorf("merge: write the remediation's gate log %s: %w", archive, err)
	}
	return GateResult{Passed: measured.ExitCode == 0, Tail: measured.Output, ArchivePath: archive, ExitCode: measured.ExitCode}, nil
}

// finishMoved is the error of a finish step that did not move as it should:
// ERR, or the finish having moved meanwhile (a second daemon's run, which
// is a defect: one daemon serves the queues).
func finishMoved(err error, moved bool, f deploystate.RemediationFinish, to deploystate.RemediationStep) error {
	if err != nil {
		return err
	}
	return fmt.Errorf("merge: the remediation finish of %s moved from %s before this run moved it to %s", f.Workspace, f.Step, to)
}

// resumeRemediation sends F's workspace back to work with BRIEF: its finish
// steps back to fixing, counting a failed gate, and its next finish gates
// again. Past MaxFixAttempts failed gates the chain is escalated to the user
// instead: the fix's approach is the problem, and the queue is let through.
// A finish whose lead could not be briefed is put before the user, and only when
// that fails too is the failure answered. One CUT before its lead was briefed is
// left: its brief is on record, and the next daemon submits it.
func (o *orchestrator) resumeRemediation(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, brief string, values map[string]string, fields dlog.Context) error {
	if f.GateRounds+1 > MaxFixAttempts {
		return r.carry(ctx, actPutBeforeUser, func() error {
			if err := o.giveUpRemediation(ctx, f, fields); err != nil {
				return err
			}
			r.over = true
			return nil
		})
	}
	err := o.sendBack(ctx, r, f, brief, values, fields)
	if err == nil || r.step != deploystate.RemediationFixing || ctx.Err() != nil {
		return err
	}
	return r.carry(ctx, actPutBeforeUser, func() error {
		o.deps.Log.Global().Error(opRemediationFinish, "the merge queue lead could not be told to fix its finish; the finish is put before the user", withField(withField(fields, "brief", brief), "error", err.Error()))
		if abandonErr := o.abandonUnsent(ctx, r, f, err, fields); abandonErr != nil {
			return errors.Join(err, abandonErr)
		}
		return nil
	})
}

// sendBack moves F back to fixing and briefs its lead. THE BRIEF IS RENDERED
// FIRST AND RECORDED IN THE WRITE THAT MOVES THE FINISH, the one part of it
// carried whole: so no finish stands at fixing without its brief on record, and
// what follows that write may be cut (briefFixer).
func (o *orchestrator) sendBack(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, brief string, values map[string]string, fields dlog.Context) error {
	values["attempt"] = fmt.Sprint(f.GateRounds + 1)
	values["max_attempts"] = fmt.Sprint(MaxFixAttempts)
	text, err := o.deps.Briefs(brief, values)
	if err != nil {
		return err
	}
	turn := deploystate.FixerTurn{ID: ids.NewTurnID(), Brief: text, Origin: int32(conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_TEST_REPAIR)}
	// HELD FROM BEFORE THE WRITE TO THE SUBMISSION'S END: whoever finds the brief
	// on record meanwhile waits, and finds it submitted (bringTurnOn).
	letGo, err := o.holdBriefs(ctx, f.Workspace)
	if err != nil {
		return err
	}
	defer letGo()
	watched := false
	err = r.carry(ctx, actStoreWrite, func() error {
		moved, onCheck, err := o.deps.DB.SendRemediationBack(ctx, f.Workspace, f.Step, turn, o.deps.Now())
		if err != nil || !moved {
			return finishMoved(err, moved, f, deploystate.RemediationFixing)
		}
		r.step, watched = deploystate.RemediationFixing, onCheck
		o.republishDeployCheck(ctx, f.Repo)
		return nil
	})
	if err != nil {
		return err
	}
	// IT RETURNS ONLY WITH WORK: shown again for the brief, whose prompt
	// brings its session up.
	if err := o.deps.DeployChecks.Resume(ctx, f.Workspace); err != nil {
		return err
	}
	if err := o.briefFixer(ctx, f.Workspace, turn, watched, letGo, fields); err != nil {
		return err
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the remediation's gate sent it back to work; its next finish gates again", withField(withField(fields, "brief", brief), "attempt", f.GateRounds+1))
	return nil
}

// giveUpRemediation escalates F's chain to the user: its gate failed
// MaxFixAttempts times. The daemon escalates for the lead, so the queue
// is never left held by a fix that cannot land (abandonFinish).
func (o *orchestrator) giveUpRemediation(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) error {
	o.deps.Meter.ObserveRemediationGateRounds(o.repositoryName(ctx, f.Repo), RemediationGateGivenUp, f.GateRounds)
	// A MEDIATOR WHOSE FIX IS GIVEN UP IS SHOWN AGAIN, for the escalation
	// it is handed: nothing finishes the fix now.
	if err := o.deps.DeployChecks.Resume(ctx, f.Workspace); err != nil {
		return err
	}
	summary := fmt.Sprintf("the merge queue lead's fix could not pass its gate after %d fixing attempts; the queue waits for you", MaxFixAttempts)
	return o.abandonFinish(ctx, f, summary, o.endGivenUpFinish, withField(fields, "gave_up", true))
}

// fixStoppedSummary is what the user is told when the lead, sent back to
// fix by its failed gate, stopped without finishing again.
const fixStoppedSummary = "the merge queue lead stopped without finishing the fix its failed gate sent it back to; the queue waits for you"

// abandonFinish ends finish F, which nothing finishes any more, and hands its
// queue to whoever decides it next, so no finish holds the queue for nobody.
// A check owed is escalated to the user for the lead first
// (escalateForLead), so it holds the queue across the finish's end, for
// the user. The finish is then ended whatever it served: a chain's end keeps
// a finish under way (wsm.EndRemediationFinishesOf), so one left standing
// would hold the queue past the user's release of the escalation. With no
// check owed nothing holds the queue any more, and it advances. The end is
// recorded once, by END.
func (o *orchestrator) abandonFinish(ctx context.Context, f deploystate.RemediationFinish, summary string, end func(context.Context, deploystate.RemediationFinish, dlog.Context) error, fields dlog.Context) error {
	m, err := o.deps.DB.DeployCheckOf(ctx, f.Repo)
	if err != nil {
		return err
	}
	if m != nil {
		if err := o.escalateForLead(ctx, f.Repo, summary, fields); err != nil {
			return err
		}
	}
	if err := end(ctx, f, fields); err != nil {
		return err
	}
	o.republishDeployCheck(ctx, f.Repo)
	o.kick(f.Repo)
	return nil
}

// settleStoppedFix settles the finish of merge queue lead WS of queue REPO
// that its failed gate sent back to fix (settleFix), beside its caller, whose
// other queues do not wait for a session it may have to start, and inside the
// deploy check's lifetime, which the daemon's exit cuts. ONE LOOK AT A TIME: two
// at once could each submit the brief, so one asked for meanwhile follows the
// look under way.
func (o *orchestrator) settleStoppedFix(repo mergestate.RepoKey, ws ids.WorkspaceID, fields dlog.Context) {
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		o.deps.Log.Global().Info(opRemediationFinish, deployCheckNotRun, fields)
		return
	}
	o.mu.Lock()
	if _, underWay := o.settling[ws]; underWay {
		o.settling[ws] = true
		o.mu.Unlock()
		leave()
		return
	}
	o.settling[ws] = false
	o.mu.Unlock()
	settle := func() {
		defer leave()
		for again := true; again; {
			o.settleFix(life, repo, ws, fields)
			o.mu.Lock()
			// THE EXIT ENDS THE LOOKS: one more would only be cut.
			again = o.settling[ws] && life.Err() == nil
			if again {
				o.settling[ws] = false
			} else {
				delete(o.settling, ws)
			}
			o.mu.Unlock()
		}
	}
	if !o.async {
		settle()
		return
	}
	inflight.Go(settle)
}

// fixUnbriefedSummary is what the user is told when the brief that sends the
// lead back to fix cannot reach it.
const fixUnbriefedSummary = "the merge queue lead could not be told to fix what its failed gate found; the queue waits for you"

// settleFix settles the finish of merge queue lead WS of queue REPO that its
// failed gate sent back to fix, once WS has nothing more to do: no turn open and
// no prompt waiting. WS stopped without finishing again, so nothing would finish
// the fix, and it is abandoned (abandonFinish). A lead still at work, or one
// whose finish is not fixing, is left.
//
// THE BRIEF THAT SENT IT BACK IS BROUGHT ON FIRST (deploystate.RemediationFinish
// .SentBack), whose submission may have been cut: the finish is abandoned only
// once that turn ended or its brief left the queue unsent (dropped, or folded
// into another prompt), or when the brief cannot be brought on and is withdrawn
// (settleUnbriefed), which leaves nothing to run the finish again. A finish with
// none on record, which an older build sent back, is judged by the lead alone.
func (o *orchestrator) settleFix(ctx context.Context, repo mergestate.RepoKey, ws ids.WorkspaceID, fields dlog.Context) {
	f, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	if err != nil {
		o.deployCheckFailedUnder(ctx, opRemediationFinish, fields, logsite.Msg("could not read the finish of the lead whose turn ended; a finish it stopped fixing holds the queue until the next pass or turn's end"), err)
		return
	}
	// A RUN OF THE FINISH HERE IS STILL MOVING IT: the run that sent it back
	// to fix briefs the lead after the step is recorded. A FINISH HANDED ON
	// is settled by the daemon its workspace went to.
	o.mu.Lock()
	running, handedOn := o.remediationRuns[ws] != nil, o.handedOnLocked(ws)
	o.mu.Unlock()
	if f == nil || f.Step != deploystate.RemediationFixing || running || handedOn {
		return
	}
	if turn := f.SentBack; turn != nil {
		fields = withField(fields, "turn", string(turn.ID))
		place, _, err := o.bringTurnOn(ctx, ws, fields, turn.ID, turn.Brief, conversationv1.PromptOrigin(turn.Origin))
		if err != nil {
			if o.deployCheckCut(ctx, fields, "bringing on the brief that sent the lead back to fix", err) {
				return
			}
			if o.handedOn(ws) {
				o.deps.Log.Global().Info(opRemediationFinish, "the lead's workspace moved while its brief was brought on; the daemon that serves the workspace next brings it on", withField(fields, "cause", err.Error()))
				return
			}
			o.deps.Log.Global().Error(opRemediationFinish, "the brief that sent the lead back to fix could not be brought on; its finish is settled without it", withField(fields, "error", err.Error()))
			o.settleUnbriefed(ctx, *f, withField(fields, "unbriefed", true))
			return
		}
		if place == turnUnderWay {
			o.deps.Log.Global().Info(opRemediationFinish, "the brief that sent the lead back to fix is under way; its finish holds the queue for it", fields)
			return
		}
	}
	if !o.leadStopped(ctx, ws, "", fields) {
		return
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the merge queue lead stopped without finishing the fix its failed gate sent it back to; the finish is abandoned", withField(fields, "gate_rounds", f.GateRounds))
	o.abandonStopped(ctx, *f, fixStoppedSummary, withField(fields, "stopped", true))
}

// settleUnbriefed settles finish F, sent back to fix with a brief that could not
// be brought on. A lead with other work keeps the finish: that work's end tries
// the brief again. For an idle one THE BRIEF IS WITHDRAWN BEFORE THE FINISH IS
// ABANDONED, so the lead is never told to fix a finish that is gone. One that
// went to the session after all is left to its turn's end.
func (o *orchestrator) settleUnbriefed(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) {
	ws, turn := f.Workspace, f.SentBack.ID
	if !o.leadStopped(ctx, ws, turn, fields) {
		return
	}
	withdrawn, err := o.deps.Queue.Supersede(ctx, ws, turn)
	if err != nil {
		o.deployCheckFailedUnder(ctx, opRemediationFinish, fields, logsite.Msg("the brief that could not be brought on could not be withdrawn; its finish holds the queue until the brief runs or the next pass"), err)
		return
	}
	if !withdrawn {
		stands, err := o.briefStands(ctx, ws, turn)
		if err != nil {
			o.deployCheckFailedUnder(ctx, opRemediationFinish, fields, logsite.Msg("could not read whether the brief that could not be brought on reached the lead; its finish holds the queue until the next pass"), err)
			return
		}
		if stands {
			o.deps.Log.Global().Info(opRemediationFinish, "the brief that sent the lead back to fix reached the session after all; its turn's end settles the finish", fields)
			return
		}
	}
	o.abandonStopped(ctx, f, fixUnbriefedSummary, fields)
}

// briefStands reports whether TURN of WS went to the session, or is on its way
// there out of the prompt queue.
func (o *orchestrator) briefStands(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	recorded, err := o.deps.DB.RecordedTurns(ctx, ws, []ids.TurnID{turn})
	if err != nil || recorded[turn] {
		return recorded[turn], err
	}
	held, found, err := o.deps.DB.HeldPromptByTurn(ctx, turn)
	return found && held.Tombstone == nil, err
}

// leadStopped answers whether lead WS, sent back to fix, has nothing to do
// besides TURN, recording why when its finish is left standing.
func (o *orchestrator) leadStopped(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, fields dlog.Context) bool {
	idle, err := o.leadIdle(ctx, ws, turn)
	if err != nil {
		o.deployCheckFailedUnder(ctx, opRemediationFinish, fields, logsite.Msg("could not read whether the lead sent back to fix has more to do; its finish holds the queue until the next pass or turn's end"), err)
		return false
	}
	if !idle {
		o.deps.Log.Global().Info(opRemediationFinish, "the lead sent back to fix has more to do; its finish holds the queue for it", fields)
	}
	return idle
}

// abandonStopped abandons finish F, judged at fixing with nothing left to finish
// it, telling the user SUMMARY (abandonFinish). BRINGING ITS BRIEF ON TAKES A
// SESSION'S START AND A COMPACTION, in which the lead may have finished again, so
// F is read again first, and only F as it was judged is ended.
func (o *orchestrator) abandonStopped(ctx context.Context, f deploystate.RemediationFinish, summary string, fields dlog.Context) {
	now, err := o.deps.DB.RemediationFinishOf(ctx, f.Workspace)
	if err == nil && (now == nil || now.Step != deploystate.RemediationFixing || sentBackTurn(*now) != sentBackTurn(f)) {
		o.deps.Log.Global().Info(opRemediationFinish, "the finish moved on while the lead was judged; it is not abandoned", fields)
		return
	}
	if err == nil {
		err = o.abandonFinish(ctx, f, summary, o.endStoppedFinish, fields)
	}
	if err != nil {
		o.deployCheckFailedUnder(ctx, opRemediationFinish, fields, logsite.Msg("the finish the lead stopped fixing could not be abandoned; it holds the queue until the next pass or turn's end"), err)
	}
}

// sentBackTurn is the turn F was sent back to fix with, empty when none is on
// record.
func sentBackTurn(f deploystate.RemediationFinish) ids.TurnID {
	if f.SentBack == nil {
		return ""
	}
	return f.SentBack.ID
}

// endStoppedFinish ends F as it was judged, sent back to fix with its brief. A
// finish the lead made again since stands, and its landing's bubble with it: it
// is the same landing.
func (o *orchestrator) endStoppedFinish(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) error {
	ended, err := o.deps.DB.EndStoppedRemediationFinish(ctx, f.Workspace, sentBackTurn(f))
	if err != nil {
		return err
	}
	if !ended {
		o.deps.Log.Global().Info(opRemediationFinish, "the lead finished again as its stopped finish was being abandoned; the new finish stands", fields)
		return nil
	}
	o.deps.Landings.End(f.Workspace, f.LandingStartedAt, leadlanding.GivenUp)
	o.recordGivenUp(f, fields)
	return nil
}

// leadIdle reports whether WS has nothing more to do besides TURN, empty for no
// exception: no turn open and no prompt waiting in its queue.
func (o *orchestrator) leadIdle(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	open, err := o.deps.DB.OpenTurns(ctx, ws)
	if err != nil || len(open) > 0 {
		return false, err
	}
	held, err := o.deps.DB.HeldPrompts(ctx, ws)
	if err != nil {
		return false, err
	}
	for _, h := range held {
		if h.Tombstone == nil && h.Turn != turn {
			return false, nil
		}
	}
	return true, nil
}

// escalateForLead escalates the check REPO owes as the daemon's
// escalation for its merge queue lead, putting SUMMARY before the user.
func (o *orchestrator) escalateForLead(ctx context.Context, repo mergestate.RepoKey, summary string, fields dlog.Context) error {
	m, err := o.deps.DB.DeployCheckOf(ctx, repo)
	if err != nil {
		return err
	}
	if m == nil {
		o.deps.Log.Global().Info(opRemediationFinish, "the chain the lead's fix worked for ended already; nothing is escalated", fields)
		return nil
	}
	window, err := o.toldWindow(ctx, repo, fields)
	if err != nil {
		return err
	}
	o.deps.Log.Global().Error(opRemediationFinish, "the merge queue lead cannot land its fix; the chain is escalated to the user and the queue is held for them", withField(fields, "summary", summary))
	q, ok, err := o.checkedQueueOf(ctx, repo)
	if err != nil {
		return err
	}
	if !ok {
		o.deps.Log.Global().Error(opRemediationFinish, "the repository checks its deploys no more, so the given-up fix is put before nobody", fields)
		return nil
	}
	o.holdEscalated(ctx, q, *m, summary, nil, window, false, fields)
	return nil
}

// ReleaseEscalation releases the hold the escalation of SCOPE's queue puts on
// it: the user's own gesture on the lead's row, or the command
// line (owner ruling, 2026-11-17). The lead stays open. A
// queue no escalation holds is refused no_escalation_held.
func (o *orchestrator) ReleaseEscalation(ctx context.Context, scope RepositoryScope) error {
	life, leave, entered := o.enterDeployCheck()
	if !entered {
		return errDeployCheckStopped
	}
	defer leave()
	ctx = life
	repo, err := o.queueKeyOf(ctx, opDeployCheck, "a release of an escalation's hold", scope)
	if err != nil {
		return err
	}
	fields := dlog.Context{"repo": string(repo)}
	m, err := o.deps.DB.DeployCheckOf(ctx, repo)
	if err != nil {
		o.deps.Log.Global().Error(opDeployCheck, "could not read whether an escalation holds the queue; its hold stands", withField(fields, "error", err.Error()))
		return err
	}
	if m == nil || !m.Escalated() {
		o.deps.Log.Global().Info(opDeployCheck, "refused a release of an escalation's hold: no escalation holds the queue", fields)
		return refuse(ArmNoEscalationHeld, "", "no escalation holds the queue of %s", repo)
	}
	return o.releaseEscalated(ctx, repo, *m, userEscalationRelease, fields)
}

// userEscalationRelease words the user's release of an escalation's hold.
var userEscalationRelease = escalationRelease{
	released: checkRelease{
		unread:   logsite.Msg("the user released the escalation's hold; its check is released; what holds the queue after it could not be read, and the queue is kicked to read it again"),
		held:     logsite.Msg("the user released the escalation's hold; its check is released; the queue stays held for {holder}"),
		advances: logsite.Msg("the user released the escalation's hold; its check is released and the queue advances"),
	},
	unreleased: logsite.Msg("the user released the escalation's hold, but its check could not be released; the queue stays held"),
}

// escalationRelease words the records of one release of an escalated check,
// each its caller's whole sentence: the check RELEASED (releasedCheck's
// records), and the check that could not be (UNRELEASED).
type escalationRelease struct {
	released   checkRelease
	unreleased logsite.Message
}

// releaseEscalated releases escalated check M of queue REPO, as WHY words
// it, and moves the queue on.
func (o *orchestrator) releaseEscalated(ctx context.Context, repo mergestate.RepoKey, m deploystate.DeployCheck, why escalationRelease, fields dlog.Context) error {
	fields = withField(fields, "repo", string(repo))
	released, err := o.releaseCheck(ctx, repo, m, DeployCheckEscalated)
	if err != nil {
		o.deps.Log.Global().Log(dlog.LevelError, opDeployCheck, why.unreleased, withField(fields, "error", err.Error()))
		return err
	}
	if released {
		o.releasedCheck(ctx, repo, why.released, fields)
	}
	return nil
}

// remediationLand lands F's branch directly on the main branch
// (bin/land-direct.sh) and moves the finish to the deploy, recording what
// the landing made. A branch that did not merge cleanly goes back to its
// workspace to rebase. THE LANDING IS CARRIED WHOLE, from its script to its
// record (landBranch), so a finish is at its landing or past it, never between.
func (o *orchestrator) remediationLand(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, fields dlog.Context) error {
	record, err := o.deps.DB.Workspace(ctx, f.Workspace)
	if err != nil {
		return err
	}
	target, err := o.remediationTarget(ctx, f.Workspace)
	if err != nil {
		return err
	}
	mainBranch, err := o.deps.Git.CurrentBranch(ctx, target.repoRoot)
	if err != nil {
		return err
	}
	// THE LAST LANDING OF THIS FINISH MAY STILL RUN, left by the daemon before
	// this one: the main checkout is read, and landed on, only once it ended. It
	// moves the target meanwhile, so the wait for it is a landing too.
	defer o.beginLanding()()
	lock, err := o.holdMainCheckout(ctx, f.Repo, mainCheckoutWait)
	if err != nil {
		return err
	}
	defer lock.LetGo()
	before, err := o.deps.Git.ResolveRef(ctx, target.repoRoot, "HEAD")
	if err != nil {
		return err
	}
	// A LANDING CUT AFTER ITS MERGE (a restart, its bound) RUNS THE SCRIPT
	// AGAIN: land-direct.sh completes an already merged branch's changelog
	// line, version tag and record without merging it a second time.
	head, err := o.deps.Git.ResolveRef(ctx, target.repoRoot, record.Branch)
	if err != nil {
		return err
	}
	line, major := record.Branch, []string(nil)
	if f.Version != nil {
		line = f.Version.ChangelogLine
		if f.Version.Major {
			major = []string{"--major"}
		}
	}
	logPath := LifecycleLogPath(o.deps.StateDir, lifecycleconfig.StageFinish, o.deps.Now(), 0)
	// A LANDING IS OF THE COMMIT ITS GATE PASSED ON (GatedHead), which a
	// finish that reached this step always recorded.
	if f.GatedHead == "" {
		return fmt.Errorf("merge: the remediation %s reached its landing with no gated commit recorded", f.Workspace)
	}
	// A FINISH TAKEN UP AT ITS LANDING BY THE NEXT DAEMON lands only the
	// commit its gate passed on: a branch that moved since goes back to
	// its workspace, never to the landing.
	if head != f.GatedHead {
		why := fmt.Sprintf("your branch moved from %s, the commit its gate passed on, to %s before it landed, so what passed is not what would land", shortSHA(f.GatedHead), shortSHA(head))
		return o.resumeRemediation(ctx, r, f, BriefRemediationBehind, map[string]string{"main_branch": mainBranch, "why": why}, withField(fields, "gated", f.GatedHead))
	}
	refusal := ""
	err = r.carry(ctx, actLanding, func() error {
		var err error
		script := &repoconfigv1.HookScript{Path: filepath.Join(filepath.Dir(o.deps.PromptsDir), landDirectScript)}
		argv := append(lifecycleconfig.ScriptArgv(target.repoRoot, script), "--gated-at", f.GatedHead)
		argv = append(append(argv, major...), target.repoRoot, line, record.Branch)
		refusal, err = o.landBranch(ctx, r, f, record, target.repoRoot, before, lock, argv, logPath, fields)
		return err
	})
	if err != nil {
		return err
	}
	if refusal != "" {
		return o.resumeRemediation(ctx, r, f, BriefRemediationBehind, map[string]string{"main_branch": mainBranch, "why": refusal}, fields)
	}
	f.Step, f.StepAt = deploystate.RemediationDeploying, o.deps.Now()
	return o.remediationDeploy(ctx, f, withField(fields, "step", string(f.Step)))
}

// landBranch runs the landing ARGV (runLanding) for finish F, whose workspace's
// record is RECORD, in the main worktree REPOROOT standing at BEFORE, under its
// LOCK, and records what it landed, moving the finish to its deploy. A landing
// the script refused is answered as its REFUSAL, never empty, with nothing
// landed.
func (o *orchestrator) landBranch(ctx context.Context, r *finishRun, f deploystate.RemediationFinish, record workspacestate.Workspace, repoRoot, before string, lock *recordlock.Inheritable, argv []string, logPath string, fields dlog.Context) (refusal string, err error) {
	landing := o.deps.Now()
	run, err := o.runLanding(ctx, r, f, lock, repoRoot, argv, logPath, fields)
	if err != nil {
		o.observeActivity(LeadActivityLanding, ActivityFailed, landing)
		return "", fmt.Errorf("merge: run the remediation's direct landing: %w", err)
	}
	recorded := false
	switch {
	case run.exit == landDirectUnrecorded:
		// THE BRANCH LANDED; only the script's report of it was not
		// recorded, and the finish's own record below covers it.
		defer func() { o.reportUnrecorded(recorded, withField(fields, "output", run.output)) }()
	// A REFUSED LANDING GOES BACK LIKE A BRANCH THAT DID NOT MERGE
	// (owner ruling, 2026-11-22): the main branch moving while the gate
	// ran refused the landing at exit 4 and parked the finish for every
	// daemon after, which retried the same unrebased landing. It counts a
	// failed gate round exactly as the other sent-back finishes do, so
	// the MaxFixAttempts bound still ends a chain that never lands.
	case run.exit == 1 || run.exit == landDirectRefused:
		o.observeActivity(LeadActivityLanding, ActivityRefused, landing)
		return cmp.Or(run.output, fmt.Sprintf("the landing was refused (exit %d) and said nothing", run.exit)), nil
	case run.exit != 0:
		o.observeActivity(LeadActivityLanding, ActivityFailed, landing)
		return "", fmt.Errorf("merge: the remediation's direct landing failed (exit %d): %s", run.exit, run.output)
	}
	o.observeActivity(LeadActivityLanding, ActivityLanded, landing)
	after, err := o.deps.Git.ResolveRef(ctx, repoRoot, "HEAD")
	if err != nil {
		return "", err
	}
	// THE PATHS ARE INFORMATIONAL (the finish's record of what its landings
	// changed): a retake whose branch had already landed records only what
	// the retake itself made (its changelog commit), since its merge came
	// before BEFORE.
	paths, err := o.deps.Git.ChangedPaths(ctx, repoRoot, before+".."+after)
	if err != nil {
		return "", err
	}
	moved, err := o.deps.DB.RecordRemediationLanded(ctx, f.Workspace, after, paths, o.deps.Now())
	if err != nil || !moved {
		return "", finishMoved(err, moved, f, deploystate.RemediationDeploying)
	}
	// THE LANDING'S RECORD (landings.go); a failed write was recorded there,
	// and the landing deploys all the same.
	recorded = o.recordLanding(ctx, mergestate.MergeLanding{
		Repo: f.Repo, Head: after, Path: mergestate.LandingMergeQueueLead, Branch: record.Branch,
		Workspace: f.Workspace, WorkspaceName: record.Name, LandedAt: o.deps.Now()}) == nil
	o.deps.Meter.ObserveRemediationGateRounds(o.repositoryName(ctx, f.Repo), RemediationGateLanded, f.GateRounds)
	o.endLeadRun(f.Repo, finishPhase(f), finishRunEnd(f))
	r.step = deploystate.RemediationDeploying
	o.deps.Log.Global().Info(opRemediationFinish, "the remediation landed directly on the main branch; it deploys", withField(withField(fields, "head", after), "paths", len(paths)))
	o.republishDeployCheck(ctx, f.Repo)
	return "", nil
}

// reportUnrecorded records that a landing's report did not reach the daemon,
// RECORDED being whether the finish then recorded the landing itself. It is INFO
// only while this daemon exits, having stopped answering the script before it
// waits for the landing, and only with that record written. Every other is an
// ERROR.
func (o *orchestrator) reportUnrecorded(recorded bool, fields dlog.Context) {
	o.mu.Lock()
	exiting := o.exiting
	o.mu.Unlock()
	log := o.deps.Log.Global()
	switch {
	case !recorded:
		log.Error(opRemediationFinish, "the remediation's direct landing landed, but neither its report nor the finish recorded it", fields)
	case exiting:
		log.Info(opRemediationFinish, "the remediation's direct landing could not report to a daemon that is exiting; the finish recorded it", fields)
	default:
		log.Error(opRemediationFinish, "the remediation's direct landing landed but its report was not recorded; the finish records it", fields)
	}
}

// remediationDeploy closes F's workspace as a landed merge closes it and
// starts the rollout, whose deploy owes the chain's next check: the deploy
// that covers the finish's landing moves it on in the write that owes that
// check (wsm.OweDeployCheck), so a finish still deploying here was carried by
// no deploy that owes a check yet, and its rollout is started (again, when a
// restart cut the first short).
func (o *orchestrator) remediationDeploy(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) error {
	// A FINISH TAKEN UP HERE BY THE NEXT DAEMON has landed and not deployed yet,
	// so its landing is under way.
	defer o.beginLanding()()
	if err := o.closeRemediation(ctx, f, fields); err != nil {
		return err
	}
	o.deps.Log.Global().Info(opRemediationFinish, "the remediation's deploy starts; it owes the chain's next check", fields)
	// THE GATE PASSED AND THE LANDING IS DONE, SO THE MEDIATOR'S WORK IS
	// CONCLUDED (owner ruling, 2026-11-20): its compaction is owed to its
	// session's next start and the session ended, BEFORE the rollout is told
	// of the landing, so nothing is in flight for the rollout's handover to
	// cut (2026-11-22: a compacting start beside the rollout was cut 30s in,
	// every time).
	o.compactLeadAfterRemediation(ctx, f.Repo, fields)
	// A RUN CUT BY NOW STARTS NO DEPLOY: the finish stands deploying, and the
	// daemon that takes it up starts it.
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	// THE DEPLOY'S HOT RELOAD JOINS THE LANDING'S BUBBLE.
	o.deps.Landings.Landed(f.Workspace, f.LandingStartedAt)
	o.deps.Rollout.Landed(ctx, nil)
	return nil
}

// remediationDeployed settles every finish of REPO's queue the deploy that
// began at AT carried: the write that owed its check moved each finish that
// deploy covered to deployed at AT (wsm.OweDeployCheck), and here its problems
// are marked fixed, an escalation's finish ends, and the queue is redrawn. A
// finish that deploy did not cover still deploys, holding the queue.
func (o *orchestrator) remediationDeployed(ctx context.Context, repo mergestate.RepoKey, at time.Time) error {
	finishes, err := o.deps.DB.RemediationFinishes(ctx)
	if err != nil {
		return err
	}
	var errs []error
	moved := false
	// EVERY STEP A FINISH MOVES IS REDRAWN: its deploy leaves the label to
	// the check it owes.
	defer func() {
		if moved {
			o.republishDeployCheck(ctx, repo)
		}
	}()
	for _, f := range finishes {
		if !sameQueue(f.Repo, repo) || f.Step != deploystate.RemediationDeployed || !f.StepAt.Equal(at) {
			continue
		}
		moved = true
		o.deps.Log.Global().Info(opRemediationFinish, "the deploy that carries the remediation began; it owes the chain's next check", dlog.Context{dlog.KeyWorkspaceID: string(f.Workspace), "repo": string(repo)})
		// A FINISH THAT STAYS FOR ITS CHAIN HAS LANDED ALL THE SAME.
		o.deps.Landings.End(f.Workspace, f.LandingStartedAt, leadlanding.Deployed)
		// ITS PROBLEMS ARE FIXED, NOT CLOSED: a later window that logs one
		// again finds it RECURRED, with the lead's findings beside it.
		if _, err := o.deps.DB.FixDeployProblems(ctx, repo, at); err != nil {
			errs = append(errs, err)
		}
		// ITS RACE FINDINGS ARE FIXED THE SAME WAY: a failure of a
		// gate begun since, promoted on the same inputs, opens one again (wsm
		// PromoteRaces).
		if _, err := o.deps.DB.FixRaceFindings(ctx, repo, at); err != nil {
			errs = append(errs, err)
		}
		// AN ESCALATION'S FINISH IS DONE AT ITS DEPLOY: no chain's end
		// forgets it (wsm.EndRemediationFinishesOf), so its deploy does.
		if f.ServesEscalation {
			if _, err := o.endFinish(ctx, f, leadlanding.Deployed); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// closeRemediation closes F's workspace as a landed merge closes its own: it
// is stamped merged and closed, its session stopped, its worktree removed and
// its landed branch retired. The repository's merge queue lead is the one
// workspace it leaves open, for the next brief.
func (o *orchestrator) closeRemediation(ctx context.Context, f deploystate.RemediationFinish, fields dlog.Context) error {
	record, err := o.deps.DB.Workspace(ctx, f.Workspace)
	if err != nil {
		return err
	}
	if record.Finished {
		return nil
	}
	// THE DEPLOY MEDIATOR STAYS OPEN (owner ruling, 2026-11-17): warm, in
	// its repository's section, with its conversation and its worktree, for
	// the next brief, which brings its worktree to the main branch's tip.
	if record.Leads == workspacestate.SpaceMergeQueue {
		o.deps.Log.Global().Info(opRemediationFinish, "the landed fix deployed; the merge queue lead stays open for the next brief", fields)
		return nil
	}
	// THE CLOSE IS CLAIMED AND ITS DIRECTORY HELD as a queue landing's are
	// (claimClosing, holdClosing): no transfer takes the workspace, and nobody
	// opens it again, while its session ends and its worktree goes.
	unclaim, claimed, err := o.claimRemediationClose(f.Workspace, fields)
	if err != nil || !claimed {
		return err
	}
	defer unclaim()
	letGo, err := o.holdClosing(ctx, opRemediationFinish, f.Workspace)
	if err != nil {
		return fmt.Errorf("merge: hold the landed remediation's directory: %w", err)
	}
	defer letGo()
	if err := o.deps.DB.SetMergedAt(ctx, f.Workspace, o.deps.Now(), nil); err != nil {
		return err
	}
	if err := o.deps.DB.MarkFinished(ctx, f.Workspace, workspacestate.Finish{At: o.deps.Now(), By: workspacestate.FinishByMerge, Outcome: workspacestate.OutcomeLanded}); err != nil {
		return err
	}
	main, err := o.deps.Git.MainWorktree(ctx, record.Dir)
	if err != nil {
		return err
	}
	// A RETRY AFTER THE WORKTREE WENT finds nothing left to tear down.
	if _, err := os.Stat(record.Dir); err == nil {
		if err := o.retireLandedWorktree(ctx, o.deps.Log.Global(), opRemediationFinish, o.deps.Git, f.Workspace, main, record.Dir, main, record.Branch); err != nil {
			return fmt.Errorf("merge: tear down the landed remediation: %w", err)
		}
	}
	o.republishRoster(ctx, o.deps.Log.Global(), opRemediationFinish, logsite.Msg("could not republish the roster after the remediation closed"), fields)
	o.deps.Log.Global().Info(opRemediationFinish, "closed the landed remediation and removed its worktree", withField(fields, "worktree", record.Dir))
	return nil
}

// remediationFinished settles the check merge queue lead WS's queue holds it
// for when the lead is finished: a fix dispatched and not yet deploying is
// escalated for it, since nobody else fixes the deploy; an escalation is
// released, the finish being the ruling that the queue moves on
// (owner ruling, 2026-11-16); and a finish not yet deploying ends, since
// nobody finishes it now and it would hold the queue for nobody. A finish
// deploying is left to its deploy, which owes the next check. Any other
// workspace's finish is no check's.
func (o *orchestrator) remediationFinished(ctx context.Context, ws ids.WorkspaceID) {
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws)}
	repo, isLead, err := o.queueOfLead(ctx, workspacestate.SpaceMergeQueue, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read whether a finished workspace was a merge queue lead", withField(fields, "error", err.Error()))
		return
	}
	if !isLead {
		return
	}
	fields["repo"] = string(repo)
	m, err := o.deps.DB.DeployCheckOf(ctx, repo)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read the check a finished merge queue lead held its queue for", withField(fields, "error", err.Error()))
		return
	}
	f, err := o.deps.DB.RemediationFinishOf(ctx, ws)
	if err != nil {
		o.deps.Log.Global().Error(opRemediationFinish, "could not read a finished merge queue lead's finish", withField(fields, "error", err.Error()))
		return
	}
	deploying := f != nil && (f.Step == deploystate.RemediationDeploying || f.Step == deploystate.RemediationDeployed)
	// A FIX DISPATCHED AND NOT DEPLOYING IS ESCALATED FIRST, so its check
	// holds the queue for the user across its finish's end.
	dispatched := m != nil && m.Dispatched && !deploying
	if dispatched {
		summary := "the merge queue lead was finished before its fix landed; the queue waits for you"
		if err := o.escalateForLead(ctx, repo, summary, fields); err != nil {
			o.deps.Log.Global().Error(opRemediationFinish, "the merge queue lead finished before its fix landed, and its chain could not be escalated; the queue stays held", withField(fields, "error", err.Error()))
			return
		}
	}
	if f != nil && !deploying {
		ended, err := o.endFinish(ctx, *f, leadlanding.GivenUp)
		if err != nil {
			o.deps.Log.Global().Error(opRemediationFinish, "a finished merge queue lead's finish could not be ended; it holds the queue", withField(fields, "error", err.Error()))
			return
		}
		if ended {
			// THE FINISH HELD THE QUEUE: with it gone the queue advances
			// unless a check holds it still.
			o.deps.Log.Global().Info(opRemediationFinish, "a finished merge queue lead's finish was ended", fields)
			o.republishDeployCheck(ctx, repo)
			o.kick(repo)
		}
	}
	// AN ESCALATION IS RELEASED ONCE NO FINISH OF THE FINISHED MEDIATOR HOLDS
	// THE QUEUE, so its release's record names what holds the queue after it.
	if !dispatched && m != nil && m.Escalated() {
		_ = o.releaseEscalated(ctx, repo, *m, escalationRelease{
			released: checkRelease{
				unread:   logsite.Msg("the merge queue lead holding the escalation was finished; its check is released; what holds the queue after it could not be read, and the queue is kicked to read it again"),
				held:     logsite.Msg("the merge queue lead holding the escalation was finished; its check is released; the queue stays held for {holder}"),
				advances: logsite.Msg("the merge queue lead holding the escalation was finished; its check is released and the queue advances"),
			},
			unreleased: logsite.Msg("the merge queue lead holding the escalation was finished, but its check could not be released; the queue stays held"),
		}, fields)
	}
}
