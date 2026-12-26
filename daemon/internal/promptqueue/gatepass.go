package promptqueue

import (
	"context"
	"fmt"
	"slices"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/promptorigin"
)

// AN AGENT'S PROMPT PASSES THE COLD GATE IT WAITS AT (owner ruling,
// 2026-11-25: "an attempt to reopen a workspace and send it a prompt should
// do two things automatically: immediately compact the workspace with Haiku,
// and queue the prompt sent as a held prompt for after compaction").
//
// A prompt another workspace's agent sent (PROMPT_ORIGIN_AGENT_SENT) that
// meets a standing cold gate waits there under promptstate.WaitColdGate, and the SAME
// step that records that wait starts the gate's pass: the daemon does on the
// sender's behalf exactly what `workspace pass-gate` does, through the one
// compaction path (Deps.GatePass, workspace/gatepass.go):
// Haiku, the whole context, the prompts the user left held at the gate kept
// for the user. The gate's answer then drives the wait (arrivalGateAnswered),
// and the session the compaction brings up delivers it.
//
// THE FIRST PROMPT OF A WORKSPACE AN AGENT CREATED PASSES THE GATE TOO. It is
// that agent's prompt, though it travels under PROMPT_ORIGIN_WORKSPACE_CREATED,
// which a user's create shares, so who created the workspace is read off its
// record (workspacestate.Workspace.RequestedBy: the creating agent's workspace, nil for
// the user's own create, which waits for the user as before). It is HELD at
// the gate, as every create prompt is, and the daemon passes the gate for it
// wherever it comes to stand there: the tray's publish, a gate raised over a
// hold already stamped, a lease change, and the boot.
//
// THE PASS IS STRUCTURAL, NOT TIMED. The wait is recorded and the pass is
// raised under the workspace's delivery lock, in one step, so there is no
// instant at which an agent's prompt waits at the gate with no pass running;
// a second prompt arriving while one runs finds it raised and joins it, so
// two prompts start one compaction.
//
// A PASS WAITS FOR THE ADOPTION. At a handover the carried gate stands, and
// the prompts are driven to it, before the workspace is this daemon's, so the
// pass first waits for the adoption (GatePasser.AwaitServedGate), and is asked
// of the gate that answers. The prompts that arrive meanwhile join the one
// waiting pass.
//
// EACH PROMPT PASSES THE GATE AT MOST ONCE. A pass that fails stands the gate
// again (the answer's own re-raise), tells every sender whose prompt waits at
// the gate, and leaves the prompts waiting for the user's answer: a failing
// re-open is never retried in a loop (the merge queue's 2026-11-21 lesson).
//
// THE PASS IS SPENT BY A COMPACTION THAT BEGAN AND FAILED, not by being asked
// for. That is recorded on the prompt's own row (wsm.SpendGatePasses), so no
// later daemon makes it again. A pass that never began, or that a handover or
// an exit cut, spends nothing: the daemon that serves the workspace next makes
// it when it raises the gate (arrivalGateRaised drives an agent's prompt
// already waiting there) or boots (DriveArrivalWaits). A daemon that takes the
// workspace back over a gate that never fell raises none, and makes it as the
// move's lease ends (OnLeaseChanged). Within one daemon, a
// pass that failed before its compaction is not asked for again either, or the
// gate it stood again would ask for it in a loop (wsState.gatePassTurns).
//
// A PASS ABANDONED WITH THE GATE STANDING AGAIN IS MADE AGAIN. Its re-open's
// shim went to a handover, the transfer failed, and the gate stood again while
// the pass was still ending, so the prompts driven back to the gate joined a
// pass that will never answer it (runGatePass). It is no failure, and it ends:
// each further pass needs a prompt that joined the one before it.
//
// WHAT EACH ORIGIN DOES AT A STANDING GATE:
//
//   - an agent's prompt waits at the gate and passes it (passesColdGate);
//   - an agent's create prompt is held at the gate and passes it
//     (passGateForCreatePrompts);
//   - a daemon notice that waits out the gate (waitsOutColdGate) waits there
//     and passes nothing: the daemon composed it, so no one asked to spend;
//   - a prompt the user typed is refused, since the user answers the gate on
//     its card, and paying the cold read or clearing the context stay the
//     user's answers alone.

// opGatePass is every record of a cold gate's pass for an agent's prompt.
const opGatePass = "daemon.promptqueue.gate_pass"

// passesColdGate reports whether a prompt of ORIGIN, arriving at a standing
// cold gate, passes it: only a prompt another workspace's agent sent.
func passesColdGate(origin conversationv1.PromptOrigin) bool {
	return origin == conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT
}

// awaitColdGateLocked records SUB's wait at the standing cold gate, in words
// WHY, and, for a prompt whose origin passes the gate, starts the gate's pass
// in the same step (passGate). The caller holds the delivery lock (d).
func (q *queue) awaitColdGateLocked(ctx context.Context, d *delivery, sub underway, why string, log dlog.Logger) (Disposition, error) {
	disposition, err := q.awaitArrival(ctx, sub, promptstate.WaitColdGate, why, log)
	if err != nil || !passesColdGate(sub.Origin) {
		return disposition, err
	}
	if sub.gatePassSpent {
		recordGatePassSpent(sub.Turn, log)
		return disposition, nil
	}
	q.passGate(d.ws, []ids.TurnID{sub.Turn}, log)
	return disposition, nil
}

// passGate starts one pass of the gate WS stands at for TURNS, or joins them to
// the one running. A turn whose pass failed under this daemon starts none.
func (q *queue) passGate(ws ids.WorkspaceID, turns []ids.TurnID, log dlog.Logger) {
	s := q.state(ws)
	q.mu.Lock()
	running := s.gatePass
	var refused, taken []ids.TurnID
	for _, turn := range turns {
		if _, asked := s.gatePassTurns[turn]; asked && !running {
			refused = append(refused, turn)
			continue
		}
		taken = append(taken, turn)
	}
	for _, turn := range taken {
		if s.gatePassTurns == nil {
			s.gatePassTurns = map[ids.TurnID]struct{}{}
		}
		s.gatePassTurns[turn] = struct{}{}
		if running && !slices.Contains(s.gatePassJoined, turn) {
			s.gatePassJoined = append(s.gatePassJoined, turn)
		}
	}
	s.gatePass = running || len(taken) > 0
	q.mu.Unlock()
	for _, turn := range refused {
		recordGatePassSpent(turn, log)
	}
	if len(taken) == 0 {
		return
	}
	if running {
		for _, turn := range taken {
			log.Info(opGatePass, "an agent's prompt waits at the cold gate a pass is already compacting; it joins that pass", dlog.Context{"turn": string(turn)})
		}
		return
	}
	for _, turn := range taken {
		log.Info(opGatePass, "an agent's prompt waits at the cold gate; the gate is passed at once by a Haiku compaction of the whole context", dlog.Context{"turn": string(turn)})
	}
	q.gatePasses.Add(1)
	inflight.ForWorkspace(string(ws)).Go(func() {
		defer q.gatePasses.Done()
		q.runGatePass(ws, log)
	})
}

// recordGatePassSpent records that TURN's one pass of the cold gate failed
// before, so it starts none.
func recordGatePassSpent(turn ids.TurnID, log dlog.Logger) {
	log.Info(opGatePass, "the prompt's own pass of the cold gate already ran; it waits at the gate for the user's answer", dlog.Context{"turn": string(turn)})
}

// passGateForCreates passes WS's gate for each of PROMPTS whose pass is not
// spent.
func (q *queue) passGateForCreates(ws ids.WorkspaceID, prompts []promptstate.HeldPrompt, log dlog.Logger) {
	var turns []ids.TurnID
	for _, h := range prompts {
		if h.GatePassSpent {
			recordGatePassSpent(h.Turn, log)
			continue
		}
		turns = append(turns, h.Turn)
	}
	q.passGate(ws, turns, log)
}

// agentCreatePrompts answers the entries of STANDING that are the first prompt
// of a workspace an agent created, waiting on the session, and the
// workspace whose agent created it. The record is read only when a create
// prompt stands there.
func (q *queue) agentCreatePrompts(ctx context.Context, ws ids.WorkspaceID, standing []promptstate.HeldPrompt) ([]promptstate.HeldPrompt, *ids.WorkspaceID, error) {
	var prompts []promptstate.HeldPrompt
	for _, h := range standing {
		if createPromptAtGate(h) {
			prompts = append(prompts, h)
		}
	}
	if len(prompts) == 0 {
		return nil, nil, nil
	}
	record, err := q.deps.DB.Workspace(ctx, ws)
	if err != nil {
		return nil, nil, fmt.Errorf("read who created %q: %w", ws, err)
	}
	if record.RequestedBy == nil {
		return nil, nil, nil
	}
	return prompts, record.RequestedBy, nil
}

// createPromptAtGate reports whether H is a workspace's create prompt standing
// waiting on the session, whoever created the workspace.
func createPromptAtGate(h promptstate.HeldPrompt) bool {
	return standingSessionHold(h) &&
		promptorigin.Named(h.Origin) == conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_CREATED
}

// passGateForCreatePrompts passes the cold gate standing on WS for an agent's
// create prompt among STANDING. It does nothing while no gate stands: an
// answered gate already has its compaction or its answer. A failed read is
// recorded here and answered.
func (q *queue) passGateForCreatePrompts(ctx context.Context, ws ids.WorkspaceID, standing []promptstate.HeldPrompt, log dlog.Logger) error {
	if _, gate := q.coldGate(ws); gate != GateStanding {
		return nil
	}
	prompts, _, err := q.agentCreatePrompts(ctx, ws, standing)
	if err != nil {
		log.Error(opGatePass, "could not read whether an agent created the workspace; its create prompt's pass of the cold gate is not started", dlog.Context{"cause": err.Error()})
		return err
	}
	q.passGateForCreates(ws, prompts, log)
	return nil
}

// driveCreatePromptsAtGate is the boot's drive of the create prompts agents'
// workspaces hold at a cold gate: a gate standing is passed, and a workspace
// with no shim has its session revived, whose coming up raises the gate again
// or releases the prompt. Without it, a pass cut by the predecessor's exit
// left the prompt waiting for a user nobody told.
func (q *queue) driveCreatePromptsAtGate(ctx context.Context) error {
	global := q.deps.Log.Global()
	all, err := q.deps.DB.AllHeldPrompts(ctx)
	if err != nil {
		global.Error(opGatePass, "the boot could not read the held prompts; no create prompt at a cold gate is driven", dlog.Context{"cause": err.Error()})
		return fmt.Errorf("drive the create prompts at a cold gate: %w", err)
	}
	seen := map[ids.WorkspaceID]bool{}
	for _, h := range all {
		if createPromptAtGate(h) && !seen[h.Workspace] {
			seen[h.Workspace] = true
			q.driveCreatePrompt(ctx, h.Workspace)
		}
	}
	return nil
}

// driveCreatePrompt is the boot's drive of one workspace's create prompt. Its
// failures are recorded where they happen.
func (q *queue) driveCreatePrompt(ctx context.Context, ws ids.WorkspaceID) {
	log, err := q.logger(ctx, ws)
	if err != nil {
		return
	}
	d := q.lockDelivery(ws)
	defer d.unlock()
	standing, err := q.deps.DB.HeldPrompts(ctx, ws)
	if err != nil {
		log.Error(opGatePass, "could not read the held prompts; the create prompt at the cold gate is not driven", dlog.Context{"cause": err.Error()})
		return
	}
	prompts, _, err := q.agentCreatePrompts(ctx, ws, standing)
	if err != nil {
		log.Error(opGatePass, "could not read whether an agent created the workspace; its create prompt is not driven", dlog.Context{"cause": err.Error()})
		return
	}
	if len(prompts) == 0 {
		return
	}
	if _, gate := q.coldGate(ws); gate == GateStanding {
		q.passGateForCreates(ws, prompts, log)
		return
	}
	if _, shim := q.deps.Client(ws); shim {
		log.Debug(opGatePass, "the workspace has a shim; its session's own edges settle the create prompt", nil)
		return
	}
	log.Info(opGatePass, "an agent's create prompt is held for a cold gate and the workspace has no shim; its session is revived", nil)
	// NO WAIT IS NOTED: this one began under an earlier daemon (noteSessionWait).
	q.reviveForLease(ctx, ws, nil, log)
}

// runGatePass runs the pass of WS's cold gate to its end, off the delivery
// lock: the gate's answer settles the queue's own waits under that lock
// (ColdGateAnswered).
func (q *queue) runGatePass(ws ids.WorkspaceID, log dlog.Logger) {
	pass := q.passServedGate(ws, log)
	s := q.state(ws)
	q.mu.Lock()
	s.gatePass = false
	joined := s.gatePassJoined
	s.gatePassJoined = nil
	var spent []ids.TurnID
	switch pass.End {
	case GatePassUp, GatePassNone:
		// THE GATE IS GONE, ANSWERED, OR UNPASSED: a turn that meets a gate
		// again may pass it.
		s.gatePassTurns = nil
	case GatePassFailed:
		for turn := range s.gatePassTurns {
			spent = append(spent, turn)
		}
		slices.Sort(spent)
	}
	q.mu.Unlock()
	switch pass.End {
	case GatePassUp:
		log.Info(opGatePass, "the pass of the cold gate brought the session up; the prompts that waited at it are delivered as it serves", nil)
	case GatePassFailed:
		log.Error(opGatePass, "the pass of the cold gate an agent's prompt started failed; the prompts wait at the gate for the user's answer", dlog.Context{"cause": pass.Err.Error()})
		if err := q.deps.DB.SpendGatePasses(context.WithoutCancel(q.life), spent); err != nil {
			log.Error(opGatePass, "could not record that the prompts' pass of the cold gate failed; a later daemon may make it again", dlog.Context{"cause": err.Error()})
		}
		q.gatePassFailed(ws, pass, log)
	case GatePassNotBegun:
		log.Error(opGatePass, "the pass of the cold gate an agent's prompt started could not begin its compaction; the prompts wait at the gate for the user's answer", dlog.Context{"cause": pass.Err.Error()})
		q.gatePassFailed(ws, pass, log)
	case GatePassNone:
		fields := dlog.Context{"joined": len(joined)}
		if pass.Err != nil {
			fields["cause"] = pass.Err.Error()
		}
		// THE GATE IS READ AFTER THE PASS LET GO: a prompt that met the gate
		// before that joined this pass and is passed for here, and one that
		// meets it after starts its own. THIS IS NO RETRY: a prompt joins only
		// as an edge drives it to the gate while the pass runs (the gate raised
		// again, the workspace taken back), and that edge may be the last word
		// on the state the pass ended over. They start one pass together.
		if len(joined) > 0 && q.life.Err() == nil && q.standsAtColdGate(ws) {
			log.Info(opGatePass, "the pass of the cold gate was abandoned and the gate stands again; it is passed again for the prompts that joined the pass", fields)
			q.passGate(ws, joined, log)
			return
		}
		log.Info(opGatePass, "the pass of the cold gate found no gate to answer or was abandoned; the prompts wait for the gate's next answer", fields)
	}
}

// passServedGate waits for this daemon to adopt WS and passes its cold gate,
// answering how the pass ended. A wait that ends in no adoption makes no pass.
func (q *queue) passServedGate(ws ids.WorkspaceID, log dlog.Logger) GatePass {
	gate, served, err := q.deps.GatePass.AwaitServedGate(q.life, ws)
	switch {
	case err != nil && q.life.Err() != nil:
		return GatePass{End: GatePassNone, Err: err}
	case err != nil:
		log.Error(opGatePass, "the workspace was not adopted, so its cold gate is not passed; the prompts keep their pass", dlog.Context{"cause": err.Error()})
		return GatePass{End: GatePassNone, Err: err}
	case !served:
		log.Info(opGatePass, "another daemon serves the workspace, so its cold gate is that daemon's to pass; the prompts keep their pass", nil)
		return GatePass{End: GatePassNone}
	}
	// A DISABLED WORKSPACE'S GATE IS NOT PASSED (disabled.go), read once the
	// workspace is this daemon's; an unreadable record, recorded there, passes
	// nothing either.
	disabled, err := q.disabled(q.life, ws, log)
	if err == nil && disabled {
		err = ErrWorkspaceDisabled
	}
	if err != nil {
		log.Info(opGatePass, "the workspace is disabled or unreadable, so its cold gate is not passed", dlog.Context{"disabled": disabled})
		return GatePass{End: GatePassNone, Err: err}
	}
	return gate.Pass(q.life)
}

// gatePassFailed puts the prompts the failed PASS's answer drove back at the
// gate it stood again, and tells each sender whose prompt waits there.
func (q *queue) gatePassFailed(ws ids.WorkspaceID, pass GatePass, log dlog.Logger) {
	ctx := context.WithoutCancel(q.life)
	d := q.lockDelivery(ws)
	// THE ANSWER DROVE THE WAITS AT THE GATE ON TO THE SESSION it was
	// bringing up; the gate stands again, so they wait at it again.
	q.driveArrivalsLocked(ctx, d, arrivalGateRaised, log)
	senders, err := q.gateSenders(ctx, ws)
	d.unlock()
	if err != nil {
		log.Error(opGatePass, "could not read the prompts waiting at the cold gate; no sender is told the pass failed", dlog.Context{"cause": err.Error()})
		return
	}
	for _, sender := range senders {
		q.deps.GatePass.TellColdGatePassFailed(ctx, sender, ws, pass)
	}
}

// gateSenders answers, once each and in a stable order, the workspaces whose
// agents' prompts wait at WS's cold gate, the creator of a workspace whose
// create prompt is held there among them.
func (q *queue) gateSenders(ctx context.Context, ws ids.WorkspaceID) ([]ids.WorkspaceID, error) {
	waits, err := q.deps.DB.ArrivalWaits(ctx, ws)
	if err != nil {
		return nil, err
	}
	seen := map[ids.WorkspaceID]bool{}
	var senders []ids.WorkspaceID
	for _, w := range waits {
		if w.Reason != promptstate.WaitColdGate || w.SentBy == nil || seen[*w.SentBy] {
			continue
		}
		seen[*w.SentBy] = true
		senders = append(senders, *w.SentBy)
	}
	standing, err := q.deps.DB.HeldPrompts(ctx, ws)
	if err != nil {
		return nil, err
	}
	_, creator, err := q.agentCreatePrompts(ctx, ws, standing)
	if err != nil {
		return nil, err
	}
	if creator != nil && !seen[*creator] {
		senders = append(senders, *creator)
	}
	slices.Sort(senders)
	return senders, nil
}

// forgetGatePass drops TURN from the prompts that passed WS's gate or joined
// its running pass, once it was delivered.
func (q *queue) forgetGatePass(ws ids.WorkspaceID, turn ids.TurnID) {
	s := q.state(ws)
	q.mu.Lock()
	delete(s.gatePassTurns, turn)
	s.gatePassJoined = slices.DeleteFunc(s.gatePassJoined, func(joined ids.TurnID) bool { return joined == turn })
	q.mu.Unlock()
}
