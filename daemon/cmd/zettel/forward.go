package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"zettel/daemon/internal/children"
	"zettel/daemon/internal/deployapi"
	"zettel/daemon/internal/heldingress"
	"zettel/daemon/internal/heldretry"
	frontendv1 "zettel/proto/frontend/v1"
	repoconfigv1 "zettel/proto/repoconfig/v1"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/workspacestate"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/deploy"
	"zettel/daemon/internal/drain"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/landingreports"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/latebound"
	"zettel/daemon/internal/merge"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/rollout"
	"zettel/daemon/internal/server"
	"zettel/daemon/internal/turnpath"
	"zettel/daemon/internal/workspace"
	"zettel/daemon/internal/wsedges"
	"zettel/daemon/internal/wsm"
	"zettel/shared/dlog"
	"zettel/shared/ids"
	"zettel/shared/untoldnotice"
)

// LATE BINDING, AND WHY THERE IS ANY.
//
// Two edges of the component graph point backwards. The rollout controller
// pushes onto the server's per-workspace and daemon-level streams, and the
// workspace verbs push onto the same relay — but `server.New` takes the
// rollout controller and the verbs as dependencies, so the server cannot exist
// before them.
//
// The cycle is broken with FORWARDERS rather than by inventing behavior: each
// one implements the consumer's interface, holds the real target once it
// exists, and does exactly nothing else. A forwarder with no target yet is a
// programming error in the boot order, so it records the drop rather than
// pretending the push happened — but nothing reaches these before `server.New`
// returns, because nothing serves until then.

// serverForwarder carries the rollout's and the drain's pushes to the server,
// which is built after both of them.
type serverForwarder struct {
	latebound.Ref[serverPushTarget]
	// droppedMu guards dropped.
	droppedMu sync.Mutex
	// dropped counts pushes that arrived before the server existed. It is a
	// boot-order defect, and the count is what makes it visible.
	dropped int
}

// serverPushTarget is exactly the slice of the server the two controllers
// push through.
type serverPushTarget interface {
	rollout.WorkspacePusher
	ReleaseWorkspace(ws ids.WorkspaceID)
	rollout.ParticipantSource
	ShutdownAnnounced(push *zettelv1.DaemonShutdownAnnounced)
	DrainScheduled(push *zettelv1.DaemonDrainScheduled)
	DrainCancelled(push *zettelv1.DaemonDrainCancelled)
	SeedFeedTextScale(scale float64)
	SeedSidebarTextScale(scale float64)
}

// bound answers the target, false while the server does not exist yet.
func (f *serverForwarder) bound() (serverPushTarget, bool) {
	target, ok := f.Load()
	if !ok {
		f.droppedMu.Lock()
		f.dropped++
		f.droppedMu.Unlock()
		return nil, false
	}
	return target, true
}

// Dropped is how many pushes arrived before the server existed.
func (f *serverForwarder) Dropped() int {
	f.droppedMu.Lock()
	defer f.droppedMu.Unlock()
	return f.dropped
}

func (f *serverForwarder) PushTransferred(ws ids.WorkspaceID, successorAddress string) {
	if target, ok := f.bound(); ok {
		target.PushTransferred(ws, successorAddress)
	}
}

func (f *serverForwarder) RetractTransferred(ws ids.WorkspaceID) {
	if target, ok := f.bound(); ok {
		target.RetractTransferred(ws)
	}
}

func (f *serverForwarder) ReleaseWorkspace(ws ids.WorkspaceID) {
	if target, ok := f.bound(); ok {
		target.ReleaseWorkspace(ws)
	}
}

func (f *serverForwarder) EndPageStreams() {
	if target, ok := f.bound(); ok {
		target.EndPageStreams()
	}
}

func (f *serverForwarder) RelayEditors() {
	if target, ok := f.bound(); ok {
		target.RelayEditors()
	}
}

func (f *serverForwarder) MoveEditorsToSuccessor() {
	if target, ok := f.bound(); ok {
		target.MoveEditorsToSuccessor()
	}
}

func (f *serverForwarder) PushReloadWebapp(ws ids.WorkspaceID) {
	if target, ok := f.bound(); ok {
		target.PushReloadWebapp(ws)
	}
}

// Participants answers an EMPTY snapshot while the server does not exist: no
// stream can be held before anything is served, so "nobody holds one" is the
// truth rather than a stand-in for it.
func (f *serverForwarder) Participants(ws ids.WorkspaceID) deployapi.Participants {
	if target, ok := f.bound(); ok {
		return target.Participants(ws)
	}
	return deployapi.Participants{}
}

func (f *serverForwarder) ShutdownAnnounced(push *zettelv1.DaemonShutdownAnnounced) {
	if target, ok := f.bound(); ok {
		target.ShutdownAnnounced(push)
	}
}

func (f *serverForwarder) DrainScheduled(push *zettelv1.DaemonDrainScheduled) {
	if target, ok := f.bound(); ok {
		target.DrainScheduled(push)
	}
}

func (f *serverForwarder) DrainCancelled(push *zettelv1.DaemonDrainCancelled) {
	if target, ok := f.bound(); ok {
		target.DrainCancelled(push)
	}
}

func (f *serverForwarder) SeedFeedTextScale(scale float64) {
	if target, ok := f.bound(); ok {
		target.SeedFeedTextScale(scale)
	}
}

func (f *serverForwarder) SeedSidebarTextScale(scale float64) {
	if target, ok := f.bound(); ok {
		target.SeedSidebarTextScale(scale)
	}
}

// relayForwarder carries the workspace verbs' host pushes to the server's
// relay, which is built after the verbs.
type relayForwarder struct {
	latebound.Ref[workspace.HostRelay]
}

func (f *relayForwarder) relay() (workspace.HostRelay, bool) {
	return f.Load()
}

func (f *relayForwarder) OpenInEditor(ws ids.WorkspaceID, path string, line *uint32) {
	if target, ok := f.relay(); ok {
		target.OpenInEditor(ws, path, line)
	}
}

func (f *relayForwarder) OpenCommitLog(ws ids.WorkspaceID, log *zettelv1.OpenInEditorCommitLog) {
	if target, ok := f.relay(); ok {
		target.OpenCommitLog(ws, log)
	}
}

func (f *relayForwarder) RunInTerminal(ws ids.WorkspaceID, command *zettelv1.OpenInEditorTerminalCommand) {
	if target, ok := f.relay(); ok {
		target.RunInTerminal(ws, command)
	}
}

func (f *relayForwarder) ReloadWebapp(ws ids.WorkspaceID) {
	if target, ok := f.relay(); ok {
		target.ReloadWebapp(ws)
	}
}

func (f *relayForwarder) PublishHostWorkspace(ws ids.WorkspaceID) {
	if target, ok := f.relay(); ok {
		target.PublishHostWorkspace(ws)
	}
}

func (f *relayForwarder) ReturnFeedToTail(ws ids.WorkspaceID) {
	if target, ok := f.relay(); ok {
		target.ReturnFeedToTail(ws)
	}
}

// verbsForwarder carries a reference to the workspace verbs for the lifecycle
// hooks the fleet is wired with before the verbs exist.
type verbsForwarder struct {
	latebound.Ref[workspace.Verbs]
}

func (f *verbsForwarder) verbs() (workspace.Verbs, bool) {
	return f.Load()
}

// attention is the verbs as the turn path tells them what needs the user, false
// while they do not exist yet: the lifecycle sink records what it could not
// tell (turnpath.Deps.Attention).
func (f *verbsForwarder) attention() (turnpath.Attention, bool) { return f.Load() }

// bound answers the workspace verbs for a call made through the forwarder. One
// made before they are bound is a wiring defect, answered as an error naming
// WHAT happened that early.
func (f *verbsForwarder) bound(what string) (workspace.Verbs, error) {
	verbs, ok := f.verbs()
	if !ok {
		return nil, fmt.Errorf("zettel: %s before the workspace verbs existed", what)
	}
	return verbs, nil
}

// holdDirectory holds a workspace's directory gate for the merge queue, whose
// landings remove the worktrees they close and which is built before the verbs.
func (f *verbsForwarder) holdDirectory(ctx context.Context, op string, ws ids.WorkspaceID) (func(), error) {
	verbs, err := f.bound("a landing held a workspace's directory")
	if err != nil {
		return nil, err
	}
	return verbs.HoldDirectory(ctx, op, ws)
}

// bringUpMadeLead brings up the views of a space's lead for the owed worktrees'
// maker, which is built before the verbs.
func (f *verbsForwarder) bringUpMadeLead(ctx context.Context, lead ids.WorkspaceID) error {
	verbs, err := f.bound("a lead's owed worktree was made")
	if err != nil {
		return err
	}
	return verbs.BringUpMadeLead(ctx, lead)
}

// answerColdGate is the cold gate's answer for the fleet, built BEFORE the
// verbs, which own it: the fleet answers a standing gate by compaction through
// it when remote control is turned on at the gate.
// One asked for before the verbs are bound is a wiring defect, answered as an
// error.
func (f *verbsForwarder) answerColdGate(ctx context.Context, ws ids.WorkspaceID, answer *zettelv1.AnswerColdGateRequest) error {
	verbs, err := f.bound("a cold gate was answered for a prompt typed on claude.ai")
	if err != nil {
		return err
	}
	return verbs.AnswerColdGate(ctx, ws, answer)
}

// answerDeployCheckColdGate answers a gate raised on a standing deploy check
// by a compaction, for the fleet's gate hook. A failure is the
// verb's to record; one asked before the verbs are bound is answered as an
// error.
func (f *verbsForwarder) answerDeployCheckColdGate(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := f.bound("a cold gate was raised on a standing deploy check")
	if err != nil {
		return err
	}
	return verbs.AnswerDeployCheckColdGate(ctx, ws)
}

// gatePasser is the prompt queue's pass of a cold gate for the agents'
// prompts waiting at it (promptqueue.GatePasser), read out of the verbs,
// which are built after the queue. A pass asked for before they are bound is
// a wiring defect: the pass answers it as an error, and the notice records it.
type gatePasser struct {
	f   *verbsForwarder
	log dlog.Logger
}

// AwaitServedGate implements promptqueue.GatePasser.
func (g gatePasser) AwaitServedGate(ctx context.Context, ws ids.WorkspaceID) (promptqueue.ServedGate, bool, error) {
	verbs, err := g.f.bound("a cold gate was passed for an agent's prompt")
	if err != nil {
		return nil, false, err
	}
	return verbs.AwaitServedGate(ctx, ws)
}

// TellColdGatePassFailed implements promptqueue.GatePasser.
func (g gatePasser) TellColdGatePassFailed(ctx context.Context, sender, ws ids.WorkspaceID, pass promptapi.GatePass) {
	verbs, err := g.f.bound("a sender was told its prompt's cold gate pass failed")
	if err != nil {
		g.log.Error("daemon.promptqueue.gate_pass", "the sender of a prompt whose cold gate pass failed could not be told", dlog.Context{
			"sender": string(sender), dlog.KeyWorkspaceID: string(ws), "pass": pass.End.String(), "pass_cause": pass.Err.Error(), "cause": err.Error(),
		})
		return
	}
	verbs.TellColdGatePassFailed(ctx, sender, ws, pass)
}

// compactRequeuedMergeColdGate answers the gate standing on a workspace whose
// merge was requeued by a compaction, for the merge queue, once the answer's
// re-open has settled. A failure is the queue's to record; one asked before the verbs are bound is answered as an
// error.
func (f *verbsForwarder) compactRequeuedMergeColdGate(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	verbs, err := f.bound("a requeued merge's cold gate was answered by a compaction")
	if err != nil {
		return false, err
	}
	return verbs.CompactRequeuedMergeColdGate(ctx, ws)
}

// OnSignedIn is a completed sign-in's retry of a start the vendor rejected for
// the credential, for the sign-in fan-out, built BEFORE the verbs that own
// it. A sign-in completes only through a login flow the server serves, so one
// arriving before the verbs are bound is a wiring defect, answered as an
// error the fan-out records.
func (f *verbsForwarder) OnSignedIn(ws ids.WorkspaceID) error {
	verbs, err := f.bound("a sign-in completed")
	if err != nil {
		return err
	}
	verbs.OnSignedIn(ws)
	return nil
}

// publishRegistry is the roster's durable-half republish for a component built
// BEFORE the verbs, which own it. The republish reads the verbs out of the
// forwarder when it runs; one asked for before they are bound is a wiring
// defect, answered as an error naming WHAT happened that early.
func (f *verbsForwarder) publishRegistry(what string) func(context.Context) error {
	return func(ctx context.Context) error {
		verbs, err := f.bound(what)
		if err != nil {
			return err
		}
		return verbs.PublishRegistry(ctx)
	}
}

// republishRoster is publishRegistry's light form (workspace.Verbs.
// RepublishRoster), for a component that changed one durable fact and whose
// republish must cost what that fact costs, not a walk of every workspace.
func (f *verbsForwarder) republishRoster(what string) func(context.Context) error {
	return func(ctx context.Context) error {
		verbs, err := f.bound(what)
		if err != nil {
			return err
		}
		return verbs.RepublishRoster(ctx, what)
	}
}

// MergeBranch is the merge orchestrator's name resolution (merge.Names). It
// is pure, so it needs no bound verbs.
func (f *verbsForwarder) MergeBranch(name string) string { return workspace.MergeBranch(name) }

// interruptTurn is the merge orchestrator's turn stop (merge.InterruptTurnFunc):
// the user's own turn interrupt, confirmed, so the agent's detached work stops
// with it. It reads the verbs out of the forwarder when it runs.
func (f *verbsForwarder) interruptTurn(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	verbs, err := f.bound("a merge tab's agent was interrupted")
	if err != nil {
		return false, err
	}
	out, err := verbs.Interrupt(ctx, ws, workspace.InterruptTarget{Turn: true}, true)
	if err != nil {
		return false, err
	}
	return out.Turn, nil
}

// interruptTurnOf stops one named turn of a workspace when it is the one
// running (merge.Deps.InterruptTurnOf), read out of the verbs.
func (f *verbsForwarder) interruptTurnOf(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	verbs, err := f.bound("a production pause ended its lead's span brief")
	if err != nil {
		return false, err
	}
	out, err := verbs.Interrupt(ctx, ws, workspace.InterruptTarget{Turn: true, Only: &turn}, true)
	if err != nil {
		return false, err
	}
	return out.Turn, nil
}

// status is a workspace subscription's status read (workspacesubs.Deps.Status),
// read out of the verbs, which are built after the notifier.
func (f *verbsForwarder) status(ctx context.Context, ws ids.WorkspaceID) (*zettelv1.WorkspaceStatus, error) {
	verbs, err := f.bound("a followed workspace's status was read")
	if err != nil {
		return nil, err
	}
	return verbs.Status(ctx, ws)
}

// retireIntakeAtTurnEnd is the turn-end edge's intake retirement (workspace.NewIntakeRetirements),
// read out of the verbs, which are built after the edges.
func (f *verbsForwarder) retireIntakeAtTurnEnd(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := f.bound("a turn's end retired an intake workspace")
	if err != nil {
		return err
	}
	return verbs.RetireIntakeAtTurnEnd(ctx, ws)
}

// reconsiderFinishRequest is the standing finishes' judgment of one
// workspace's request (workspace.StandingFinishes), read out of the verbs,
// which are built after the edges.
func (f *verbsForwarder) reconsiderFinishRequest(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := f.bound("a standing finish request was judged")
	if err != nil {
		return err
	}
	return verbs.ReconsiderFinishRequest(ctx, ws)
}

// FinishDue implements promptqueue.StandingFinishes, read out of the verbs,
// which are built after the queue.
func (f *verbsForwarder) FinishDue(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	verbs, err := f.bound("a standing finish was asked whether it is due")
	if err != nil {
		return false, err
	}
	return verbs.FinishDue(ctx, ws)
}

// reconsiderFinishRequests is the standing finishes' judgment of every
// request.
func (f *verbsForwarder) reconsiderFinishRequests(ctx context.Context) error {
	verbs, err := f.bound("every standing finish request was judged")
	if err != nil {
		return err
	}
	return verbs.ReconsiderFinishRequests(ctx)
}

// purgeDue is the purger's pass over the finished workspaces
// (workspace.Purger), read out of the verbs, which are built after the edges.
func (f *verbsForwarder) purgeDue(ctx context.Context, now time.Time, skip func(ids.WorkspaceID) bool) (workspace.PurgePass, []workspace.PurgeFailure, error) {
	verbs, err := f.bound("the finished workspaces were purged")
	if err != nil {
		return workspace.PurgePass{}, nil, err
	}
	return verbs.PurgeDue(ctx, now, skip)
}

// watcherHostVerbs are the workspace verbs the Watcher's host service drives
// (watcherpass.HostVerbs), through the late-bound verbs.
type watcherHostVerbs struct{ verbs *verbsForwarder }

// PullRequestEnded is a followed pull request's end, which the Watcher
// reported.
func (h watcherHostVerbs) PullRequestEnded(ctx context.Context, ws ids.WorkspaceID, merged bool) error {
	verbs, err := h.verbs.bound("a followed pull request ended")
	if err != nil {
		return err
	}
	return verbs.PullRequestEnded(ctx, ws, merged)
}

// RepublishLinks redraws WS's links, whose badges the Watcher reported
// changed.
func (h watcherHostVerbs) RepublishLinks(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := h.verbs.bound("a workspace's links changed in the Watcher")
	if err != nil {
		return err
	}
	return verbs.RepublishLinks(ctx, ws)
}

// CreateIntake creates a fired reaction's intake, which the Watcher asked
// for.
func (h watcherHostVerbs) CreateIntake(ctx context.Context, spec workspace.IntakeSpec) (workspacestate.Workspace, error) {
	return h.verbs.createIntakeVia(ctx, spec)
}

// AddResponseLinks is the feed's reach into the verbs
// (feed.ResponseLinkSink), read out of them, which are built after the feed.
func (f *verbsForwarder) AddResponseLinks(ctx context.Context, ws ids.WorkspaceID, urls []string, response string) error {
	verbs, err := f.bound("a response named web links")
	if err != nil {
		return err
	}
	return verbs.AddResponseLinks(ctx, ws, urls, response)
}

// letQueueThroughAfterBypassTurn is the turn-end edge's queue resume
// (workspace.NewBypassTurnEnds), read out of the verbs, which are built after
// the edges.
func (f *verbsForwarder) letQueueThroughAfterBypassTurn(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := f.bound("a queue bypass holder's turn ended")
	if err != nil {
		return err
	}
	return verbs.LetQueueThroughAfterBypassTurn(ctx, ws)
}

// deployChecks is the merge queue's reach into the deploy checks'
// workspaces (merge.Deps.DeployChecks), read out of the verbs, which are
// built after the merge orchestrator.
type deployChecks struct{ f *verbsForwarder }

func (d deployChecks) CreateLead(ctx context.Context, repoDir string, agent *repoconfigv1.LeadAgent) (workspacestate.Workspace, error) {
	verbs, err := d.f.bound("the merge queue made a standing lead")
	if err != nil {
		return workspacestate.Workspace{}, err
	}
	return verbs.CreateLead(ctx, repoDir, agent)
}

func (d deployChecks) SetAutoCompaction(ctx context.Context, ws ids.WorkspaceID, off bool) error {
	verbs, err := d.f.bound("a production pause or resume set its lead's auto-compaction")
	if err != nil {
		return err
	}
	return verbs.SetAutoCompaction(ctx, ws, off)
}

func (d deployChecks) SetLeadAgent(ctx context.Context, ws ids.WorkspaceID, agent *repoconfigv1.LeadAgent) error {
	verbs, err := d.f.bound("the merge queue set a standing lead's model and effort")
	if err != nil {
		return err
	}
	return verbs.SetLeadAgent(ctx, ws, agent)
}

// productionChildren is the merge queue's reach into the production
// lead's children (merge.Deps.ProductionChildren), read out of the verbs.
type productionChildren struct{ f *verbsForwarder }

func (p productionChildren) CreateChild(ctx context.Context, repoDir string, lead ids.WorkspaceID, name, prompt string) (workspacestate.Workspace, error) {
	verbs, err := p.f.bound("the repository lead dispatched a child")
	if err != nil {
		return workspacestate.Workspace{}, err
	}
	return verbs.CreateProductionChild(ctx, repoDir, lead, name, prompt)
}

func (p productionChildren) Undo(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := p.f.bound("a refused production dispatch undid a child")
	if err != nil {
		return err
	}
	return verbs.UndoCreation(ctx, ws)
}

// Close finishes a folded child as abandoned: another child took over its
// work, which the find answers as folded (production_children.folded_into).
func (p productionChildren) Close(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := p.f.bound("the repository lead finished a folded child")
	if err != nil {
		return err
	}
	return verbs.Finish(ctx, ws, workspacestate.FinishByDaemon, workspacestate.OutcomeAbandoned, workspacestate.ChildrenHold)
}

// batchMediators is the merge queue's reach into its batches' mediators
// (merge.Deps.BatchMediators), read out of the verbs. What the verbs refuse is
// answered in the merge queue's own words for it.
type batchMediators struct{ f *verbsForwarder }

func (m batchMediators) Create(ctx context.Context, repoDir string, lead ids.WorkspaceID, name string, agent *repoconfigv1.LeadAgent) (workspacestate.Workspace, error) {
	verbs, err := m.f.bound("the merge queue made a batch's mediator")
	if err != nil {
		return workspacestate.Workspace{}, err
	}
	made, err := verbs.CreateBatchMediator(ctx, repoDir, lead, name, agent)
	return made, mediatorNameError(err)
}

func (m batchMediators) Undo(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := m.f.bound("the merge queue took back a batch's mediator")
	if err != nil {
		return err
	}
	return verbs.UndoCreation(ctx, ws)
}

func (m batchMediators) Close(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := m.f.bound("the merge queue closed a batch's mediator")
	if err != nil {
		return err
	}
	return mediatorBusyError(verbs.CloseBatchMediator(ctx, ws))
}

// mediatorNameError is ERR, of a mediator's create, as the merge queue reads it.
func mediatorNameError(err error) error {
	if refused, ok := workspace.AsRefusal(err); ok && workspace.IsNameRefusal(err) {
		return &merge.MediatorNameError{Why: refused.Reason}
	}
	return err
}

// mediatorBusyError is ERR, of a mediator's close, as the merge queue reads it.
func mediatorBusyError(err error) error {
	if workspace.IsFinishRefusal(err) {
		return &merge.MediatorBusyError{Why: err.Error()}
	}
	return err
}

func (d deployChecks) Reopen(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := d.f.bound("the merge queue restored a deploy remediation")
	if err != nil {
		return err
	}
	return verbs.Open(ctx, ws, nil)
}

func (d deployChecks) Refresh(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := d.f.bound("the merge queue refreshed the standing fixer's worktree")
	if err != nil {
		return err
	}
	return verbs.RefreshDeployCheck(ctx, ws)
}

func (d deployChecks) Compact(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	verbs, err := d.f.bound("the merge queue compacted a standing deploy check")
	if err != nil {
		return false, err
	}
	return verbs.CompactDeployCheck(ctx, ws)
}

func (d deployChecks) OweCompaction(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	verbs, err := d.f.bound("the merge queue owed a standing deploy check's compaction")
	if err != nil {
		return false, err
	}
	return verbs.OweDeployCheckCompaction(ctx, ws)
}

func (d deployChecks) ContextTokens(ws ids.WorkspaceID) (int64, error) {
	verbs, err := d.f.bound("the merge queue read a deploy check's context")
	if err != nil {
		return 0, err
	}
	return verbs.DeployCheckContextTokens(ws), nil
}

func (d deployChecks) Resume(ctx context.Context, ws ids.WorkspaceID) error {
	verbs, err := d.f.bound("the merge queue brought a deploy check workspace back to work")
	if err != nil {
		return err
	}
	return verbs.ResumeDeployCheck(ctx, ws)
}

// healthForwarder carries the session watcher's diagnostics verdict to the
// health reporter, which is built after the fleet the watchers live in.
type healthForwarder struct {
	latebound.Ref[health.Reporter]
}

func (f *healthForwarder) reporter() (health.Reporter, bool) {
	return f.Load()
}

// forkPeersForwarder carries the fleet's forks to the peers that reach the
// daemon serving a fork's parent: they stand on the rollout controller, which
// is built after the fleet, and a fork is made only at a create or a bring-up,
// after both exist. One asked for earlier is a boot-order defect and fails.
type forkPeersForwarder struct {
	latebound.Ref[workspace.ForkPeers]
}

var errForkPeersUnbound = errors.New("zettel: a fork was made before the fork peers were built")

// ServedBy answers the other daemon that serves WS, empty for this one.
func (f *forkPeersForwarder) ServedBy(ctx context.Context, ws ids.WorkspaceID) (string, error) {
	peers, ok := f.Load()
	if !ok {
		return "", errForkPeersUnbound
	}
	return peers.ServedBy(ctx, ws)
}

// Probe asks the daemon at ADDRESS whether a fork of PARENT could be made.
func (f *forkPeersForwarder) Probe(ctx context.Context, address string, parent ids.WorkspaceID) error {
	peers, ok := f.Load()
	if !ok {
		return errForkPeersUnbound
	}
	return peers.Probe(ctx, address, parent)
}

// Hold runs USE while the daemon at ADDRESS holds PARENT.
func (f *forkPeersForwarder) Hold(ctx context.Context, address string, parent ids.WorkspaceID, use workspace.ForkUse) error {
	peers, ok := f.Load()
	if !ok {
		return errForkPeersUnbound
	}
	return peers.Hold(ctx, address, parent, use)
}

// Await returns once the daemon at ADDRESS has seen PARENT finish a turn.
func (f *forkPeersForwarder) Await(ctx context.Context, address string, parent ids.WorkspaceID) error {
	peers, ok := f.Load()
	if !ok {
		return errForkPeersUnbound
	}
	return peers.Await(ctx, address, parent)
}

// mergeTarget is what the merge forwarder hands on to: the orchestrator's
// handover moves and its drain.
type mergeTarget interface {
	rollout.MergeMover
	drain.MergeSuspension
	promptqueue.LeaseWatcher
	promptqueue.MergeRequests
	deploy.TestRuns
}

// mergeForwarder carries a handover's merge moves and the immediate
// shutdown's merge drain to the merge orchestrator, which is built after the
// rollout controller (it is told of a landing through it) and after the drain
// controller. Nothing transfers or adopts before the graph is whole; a move
// asked of an unbound forwarder is a wiring defect, answered as the error it
// is rather than as a move that happened. A drain asked of an unbound
// forwarder is the same defect, and the drain has no error to answer it with,
// so it panics.
type mergeForwarder struct {
	latebound.Ref[mergeTarget]
}

var (
	_ rollout.MergeMover    = (*mergeForwarder)(nil)
	_ drain.MergeSuspension = (*mergeForwarder)(nil)
)

func (f *mergeForwarder) mover() (mergeTarget, error) {
	target, ok := f.Load()
	if !ok {
		return nil, errMergeMoverUnbound
	}
	return target, nil
}

func (f *mergeForwarder) SuspendForTransfer(ctx context.Context, ws ids.WorkspaceID) error {
	m, err := f.mover()
	if err != nil {
		return err
	}
	return m.SuspendForTransfer(ctx, ws)
}

func (f *mergeForwarder) AdoptWorkspace(ctx context.Context, ws ids.WorkspaceID) error {
	m, err := f.mover()
	if err != nil {
		return err
	}
	return m.AdoptWorkspace(ctx, ws)
}

// RecoverDisplaced is a takeover's edge, as ServingWidened is.
func (f *mergeForwarder) RecoverDisplaced(ctx context.Context, last lastdaemon.Last) {
	m, err := f.mover()
	if err != nil {
		panic(err)
	}
	m.RecoverDisplaced(ctx, last)
}

func (f *mergeForwarder) ReviewQueues(ctx context.Context, handedLater func(ids.WorkspaceID) bool) error {
	m, err := f.mover()
	if err != nil {
		return err
	}
	return m.ReviewQueues(ctx, handedLater)
}

// ServingWidened is a takeover's edge, and nothing takes over before the
// graph is whole: an unbound forwarder is a wiring defect, which the edge has
// no error to answer with, so it panics.
func (f *mergeForwarder) ServingWidened(ctx context.Context) {
	m, err := f.mover()
	if err != nil {
		panic(err)
	}
	m.ServingWidened(ctx)
}

// DeployTakenOver is a takeover's edge, as ServingWidened is.
func (f *mergeForwarder) DeployTakenOver() {
	m, err := f.mover()
	if err != nil {
		panic(err)
	}
	m.DeployTakenOver()
}

func (f *mergeForwarder) ReturnPausedMerges(ctx context.Context, ws ids.WorkspaceID) error {
	m, err := f.mover()
	if err != nil {
		return err
	}
	return m.ReturnPausedMerges(ctx, ws)
}

func (f *mergeForwarder) Drain(ctx context.Context) {
	m, err := f.mover()
	if err != nil {
		panic(err)
	}
	m.Drain(ctx)
}

// LeaseChanged tells the orchestrator a workspace's lease changed, so a queue
// front waiting on it is offered again. Before the orchestrator is bound no
// merge exists to wait on a lease, so a change then concerns none.
func (f *mergeForwarder) LeaseChanged(ws ids.WorkspaceID) {
	if target, ok := f.Load(); ok {
		target.LeaseChanged(ws)
	}
}

// TakeRequestingTurn asks the orchestrator whether a turn asked for a merge.
// Before the orchestrator is bound no merge was asked for, so none was.
func (f *mergeForwarder) TakeRequestingTurn(ws ids.WorkspaceID, turn ids.TurnID) bool {
	target, ok := f.Load()
	return ok && target.TakeRequestingTurn(ws, turn)
}

// TakeTestRunsOff holds the merge gates' runs off the test service across
// its restart. Before the orchestrator is bound no merge exists, so no gate
// holds a run on the service, and none is held: the release has nothing to
// let go.
func (f *mergeForwarder) TakeTestRunsOff(ctx context.Context) (func(answered error), error) {
	if target, ok := f.Load(); ok {
		return target.TakeTestRunsOff(ctx)
	}
	return func(error) {}, nil
}

// errMergeMoverUnbound is a merge move or drain asked before the orchestrator
// exists.
var errMergeMoverUnbound = errors.New("zettel: the merge orchestrator is not bound; a workspace's merges cannot be moved")

// reportsForwarder carries the landing reports to the merge orchestrator, the
// deploy and the rollout, which are built before the prompt handler the
// reports submit through. A report reaching it before the service is bound is
// a defect in the boot order, answered as an error.
type reportsForwarder struct {
	latebound.Ref[*landingreports.Service]
}

func (f *reportsForwarder) service() (*landingreports.Service, error) {
	target, ok := f.Load()
	if !ok {
		return nil, fmt.Errorf("zettel: a landing report was asked for before the landing reports existed")
	}
	return target, nil
}

// CoverLandings reaches the landing reports, which record their own
// failures; a deploy before that service exists is answered with the error.
func (f *reportsForwarder) CoverLandings(ctx context.Context) error {
	target, err := f.service()
	if err != nil {
		return err
	}
	return target.CoverLandings(ctx)
}

// DeployEnded reaches the landing reports. A deploy or a takeover cannot end
// before the graph that built the service has, so one that finds none is a
// defect in the graph's order, and panics.
func (f *reportsForwarder) DeployEnded(ctx context.Context, coveredOnly bool, deployErr error) {
	target, err := f.service()
	if err != nil {
		panic(err)
	}
	target.DeployEnded(ctx, coveredOnly, deployErr)
}

// HandBack reaches the landing reports.
func (f *reportsForwarder) HandBack(ctx context.Context, ws ids.WorkspaceID, record workspacestate.Workspace, out merge.Ending) error {
	target, err := f.service()
	if err != nil {
		return err
	}
	return target.HandBack(ctx, ws, record, out)
}

// heldPromptsForwarder is the server's SubmitHeld for the held-prompt ingress,
// which is built before the server: bound once the server exists. A prompt that
// arrives before it is answered with an error, and its entry stays.
type heldPromptsForwarder struct {
	latebound.Ref[heldingress.Submitter]
}

// SubmitHeld implements heldingress.Submitter through the bound server.
func (f *heldPromptsForwarder) SubmitHeld(ctx context.Context, p heldretry.Prompt) (promptapi.HeldAnswer, error) {
	target, ok := f.Load()
	if !ok {
		return promptapi.HeldAnswer{}, fmt.Errorf("zettel: a held prompt was submitted before the server existed")
	}
	return target.SubmitHeld(ctx, p)
}

// holdsForwarder is the prompt queue's Supersede for a notifier built before
// the queue (workspacesubs): bound once the queue exists (through
// promptroute.Holds), and refusing,
// loudly, a supersession that arrives before it.
type holdsForwarder struct {
	latebound.Ref[untoldnotice.Holds]
}

// Supersede implements untoldnotice.Holds through the bound queue.
func (f *holdsForwarder) Supersede(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID) (bool, error) {
	target, ok := f.Load()
	if !ok {
		return false, fmt.Errorf("zettel: a notice was superseded before the prompt queue existed")
	}
	return target.Supersede(ctx, ws, turn)
}

// judgingForwarder is the merge orchestrator's LandingAwaitsJudgment for a
// notifier built before the orchestrator (workspacesubs): bound once the
// orchestrator exists, and refusing, loudly, a question that arrives before it.
type judgingForwarder struct {
	latebound.Ref[merge.Orchestrator]
}

// LandingAwaitsJudgment implements workspacesubs.Judging through the bound
// orchestrator.
func (f *judgingForwarder) LandingAwaitsJudgment(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	target, ok := f.Load()
	if !ok {
		return false, fmt.Errorf("zettel: a landing's verdict was asked about before the merge orchestrator existed")
	}
	return target.LandingAwaitsJudgment(ctx, ws)
}

// LandingStillToTell implements workspacesubs.Judging through the bound
// orchestrator.
func (f *judgingForwarder) LandingStillToTell(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	target, ok := f.Load()
	if !ok {
		return false, fmt.Errorf("zettel: whether a landing is still to be told was asked before the merge orchestrator existed")
	}
	return target.LandingStillToTell(ctx, ws)
}

// standingForwarder is the lifecycle edges' reporter for the notifier it tells
// (workspacesubs), which is built before it: bound once it exists, and refusing,
// loudly, a question that arrives before it.
type standingForwarder struct {
	latebound.Ref[*wsedges.Reporter]
}

// ToldStanding implements workspacesubs.Standing through the bound reporter.
func (f *standingForwarder) ToldStanding(ctx context.Context, ws ids.WorkspaceID) (workspacestate.Workspace, error) {
	target, ok := f.Load()
	if !ok {
		return workspacestate.Workspace{}, fmt.Errorf("zettel: how %s stands was asked before the lifecycle edges had their reporter", ws)
	}
	return target.ToldStanding(ctx, ws)
}

// createProgressForwarder answers a create op's reporter from the server,
// which is built after the workspace verbs that ask for one. A held create is
// taken up only once the server is bound (Prime, the takeover), so a reporter
// asked for before then is a wiring defect.
type createProgressForwarder struct {
	latebound.Ref[server.Server]
}

// For answers OPID's reporter.
func (f *createProgressForwarder) For(opID string) workspace.CreateProgress {
	target, ok := f.Load()
	if !ok {
		panic("zettel: a held create's op was answered before the server was bound")
	}
	return target.CreateProgress(opID)
}

// hotReloadForwarder draws a deploy's hot reload through the merge
// orchestrator, which is built after the tracker that hands it over. A deploy
// begins and a handed-over card resumes only once the daemon serves, so a card
// drawn before then is a wiring defect.
type hotReloadForwarder struct {
	latebound.Ref[merge.Orchestrator]
}

func (f *hotReloadForwarder) target() merge.Orchestrator {
	target, ok := f.Load()
	if !ok {
		panic("zettel: a hot reload was drawn before the merge orchestrator was bound")
	}
	return target
}

// TakeLanded answers the landing of WS the deploy beginning now carries.
func (f *hotReloadForwarder) TakeLanded(ws ids.WorkspaceID) int64 { return f.target().TakeLanded(ws) }

// Reloading draws the hot reload CARD.
func (f *hotReloadForwarder) Reloading(ws ids.WorkspaceID, landingMS, deployMS int64, card *frontendv1.FeedHotReload) {
	f.target().Reloading(ws, landingMS, deployMS, card)
}

// queuedCreatesForwarder takes up the held creates through the workspace
// verbs, which are built after the rollout controller that asks at its
// takeover.
type queuedCreatesForwarder struct {
	latebound.Ref[workspace.Verbs]
}

// RecoverQueuedCreates takes up the held creates.
func (f *queuedCreatesForwarder) RecoverQueuedCreates(ctx context.Context) error {
	target, ok := f.Load()
	if !ok {
		return fmt.Errorf("zettel: the held creates were taken up before the workspace verbs existed")
	}
	return target.RecoverQueuedCreates(ctx)
}

// foldSweepForwarder carries the deploy's pre-build sweep of the sidebar to
// the fold sweeper, which is built after the workspace verbs it folds with,
// and the deploy is built before them.
type foldSweepForwarder struct {
	latebound.Ref[deploy.FoldSweeper]
	log dlog.Logger
}

var _ deploy.FoldSweeper = (*foldSweepForwarder)(nil)

// Sweep runs the sweeper. A sweep asked for before the verbs are bound is a
// wiring defect, recorded and answered as an error.
func (f *foldSweepForwarder) Sweep(ctx context.Context) error {
	target, ok := f.Load()
	if !ok {
		err := errors.New("zettel: the sidebar was swept for a deploy before the workspace verbs existed")
		f.log.Error("daemon.foldsweep.sweep", "the deploy's sweep ran before the fold sweeper was bound; nothing was folded", dlog.WithCause(nil, err))
		return err
	}
	return target.Sweep(ctx)
}

// moveForwarder carries the rollout's rename moves to the workspace verbs,
// which are built after the rollout controller.
type moveForwarder struct {
	latebound.Ref[rollout.MoveApplier]
}

var _ rollout.MoveApplier = (*moveForwarder)(nil)

// errMoveApplierUnbound refuses a move asked before the verbs are bound.
var errMoveApplierUnbound = errors.New("zettel: the workspace verbs are not bound; a rename's move cannot run")

func (f *moveForwarder) HoldMove(ctx context.Context, ws ids.WorkspaceID) (deployapi.HeldMove, error) {
	m, ok := f.Load()
	if !ok {
		return deployapi.HeldMove{}, errMoveApplierUnbound
	}
	return m.HoldMove(ctx, ws)
}

func (f *moveForwarder) TryHoldMove(ws ids.WorkspaceID) (deployapi.HeldMove, bool, error) {
	m, ok := f.Load()
	if !ok {
		return deployapi.HeldMove{}, false, errMoveApplierUnbound
	}
	return m.TryHoldMove(ws)
}

func (f *moveForwarder) MoveOwed(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	m, ok := f.Load()
	if !ok {
		return false, errMoveApplierUnbound
	}
	return m.MoveOwed(ctx, ws)
}

// SettleLeftDirectories is a takeover's edge, and nothing takes over before the
// graph is whole: an unbound forwarder is a wiring defect, which the edge has no
// error to answer with, so it panics.
func (f *moveForwarder) SettleLeftDirectories(ctx context.Context) {
	m, ok := f.Load()
	if !ok {
		panic(errMoveApplierUnbound)
	}
	m.SettleLeftDirectories(ctx)
}

// followingPanels is where every workspace subscription taken or ended is drawn:
// the children tracker, bound once it exists. One serves every followingsDB, so
// their writes and what the panels list of them move together, one change at a
// time, and a subscription taken as another path ends it can never leave a panel
// that disagrees with the store.
type followingPanels struct {
	latebound.Ref[*children.Tracker]
	mu sync.Mutex
}

// change makes one write of the stored subscriptions and, when it succeeded,
// draws it. Nothing takes or ends one before the tracker exists.
func (p *followingPanels) change(write func() error, draw func(*children.Tracker)) error {
	tracker, ok := p.Load()
	if !ok {
		return fmt.Errorf("zettel: a workspace subscription changed before the children tracker existed")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := write(); err != nil {
		return err
	}
	draw(tracker)
	return nil
}

// followingsDB is the state client of whoever takes or ends a workspace
// subscription (the server, and the notifier that ends those to finished
// workspaces), which tells the children tracker, so the subscriber's
// subscriptions panel lists the followed workspace, and stops listing it, at
// once.
type followingsDB struct {
	wsm.DB
	panels *followingPanels
}

// SubscribeWorkspace records the subscription, then lists it in the panel.
func (d followingsDB) SubscribeWorkspace(ctx context.Context, sub noticestate.WorkspaceSubscription) (bool, error) {
	var replaced bool
	err := d.panels.change(func() (err error) {
		replaced, err = d.DB.SubscribeWorkspace(ctx, sub)
		return err
	}, func(tracker *children.Tracker) { tracker.Follow(sub.Subscriber, sub.Followed, sub.SubscribedAt) })
	return replaced, err
}

// UnsubscribeWorkspace ends the subscription, then drops it from the panel.
func (d followingsDB) UnsubscribeWorkspace(ctx context.Context, subscriber, followed ids.WorkspaceID) (bool, error) {
	var ended bool
	err := d.panels.change(func() (err error) {
		ended, err = d.DB.UnsubscribeWorkspace(ctx, subscriber, followed)
		return err
	}, func(tracker *children.Tracker) { tracker.Unfollow(subscriber, followed) })
	return ended, err
}

// EndFollowings ends every subscription to a finished workspace, then drops it
// from each subscriber's panel.
func (d followingsDB) EndFollowings(ctx context.Context, followed ids.WorkspaceID) ([]ids.WorkspaceID, error) {
	var ended []ids.WorkspaceID
	err := d.panels.change(func() (err error) {
		ended, err = d.DB.EndFollowings(ctx, followed)
		return err
	}, func(tracker *children.Tracker) {
		for _, subscriber := range ended {
			tracker.Unfollow(subscriber, followed)
		}
	})
	return ended, err
}

// createIntakeVia is the bound verbs' CreateIntake, refused before they
// exist.
func (f *verbsForwarder) createIntakeVia(ctx context.Context, spec workspace.IntakeSpec) (workspacestate.Workspace, error) {
	verbs, err := f.bound("a Slack reaction's intake create")
	if err != nil {
		return workspacestate.Workspace{}, err
	}
	return verbs.CreateIntake(ctx, spec)
}
