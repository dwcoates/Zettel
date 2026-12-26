package promptqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"

	statepkg "zettel/daemon/internal/state"
	"zettel/daemon/internal/state/promptstate"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/promptorigin"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/footer"
)

// A PROMPT THAT ADDS TO THE RUNNING WORK JOINS THE RUNNING TURN (owner ruling,
// 2026-09-30). The classifier's after_tool_call verdict sends the prompt to
// the shim at once with StartTurnRequest.join_running_turn: nothing is
// interrupted, and the vendor takes the prompt in after the running turn's
// current tool call. The vendor decides its fate, and the session watcher
// reads it:
//
//   - FOLDED into the running turn: its prompt row names that turn, and its
//     own turn ends unrun (promptstate.CloseFolded);
//   - NOT FOLDED, because the running turn ended with no tool boundary left:
//     it runs as the next turn, standing in flight the moment the running
//     turn ends, so the turn end pops nothing into it.
//
// A FOLDED PROMPT IS ANSWERED ONLY IF THE TURN IT JOINED IS (owner ruling,
// 2026-10-01). The vendor can fold a prompt into a turn in the same instant
// that turn fails — a turn that ran out of API retries does exactly that — and
// the prompt is then in the transcript but never answered. So the queue keeps
// every prompt folded into a running turn until that turn ends, and when it
// ends FAILED it resubmits each as its own turn (resubmitFolded). A turn that
// completes answered them; one the user stopped, or an interjection
// superseded, runs no resubmission: the stop is the user ending the work, and
// an interjecting prompt runs next with the folded text already in its
// transcript.
//
// ONE PROMPT IS JUDGED TO JOIN AT A TIME. While one waits, a prompt behind it
// is never classified: it waits its turn, as it would behind a session act.
// A FLUSH (flush.go) sends every held prompt to join at once, and the shim
// takes any number: when the turn they joined ends with them unfolded, the
// OLDEST runs as its own turn and the rest join it, as the vendor runs them
// all as one prompt batch (shim.v1.StartTurnRequest.join_running_turn).

// opJoin is the operation a join's records are filed under.
const opJoin = "daemon.promptqueue.join"

// joiningPrompt is the prompt sent to join the running turn.
type joiningPrompt struct {
	// turn is the prompt's own turn.
	turn ids.TurnID
	// into is the turn it was sent to join.
	into ids.TurnID
	// said and origin are the prompt as it was submitted, kept so a prompt
	// folded into a turn that then fails can be resubmitted as it was sent.
	said   *conversationv1.UserSaid
	origin conversationv1.PromptOrigin
	sentBy *ids.WorkspaceID
	// unread marks a join restored from the session's facts whose prompt
	// could not be read back (joinrestore.go): its fold and end are a join's,
	// but it has no words to resubmit.
	unread bool
}

// joining answers the oldest prompt of the held line waiting to join the
// running turn, if one does. A prompt delivered on arrival that joins is not
// of that line (arrival.go): it keeps no prompt behind it from the classifier,
// and no judged join waits for it.
func (q *queue) joining(ws ids.WorkspaceID) (joiningPrompt, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	state, ok := q.states[ws]
	if !ok {
		return joiningPrompt{}, false
	}
	for _, joined := range state.joins {
		if !promptorigin.DeliveredOnArrival(joined.origin) {
			return joined, true
		}
	}
	return joiningPrompt{}, false
}

// behindJoinVerdict is the verdict a prompt earns while another waits to join
// the running turn: it waits its turn and is never classified.
func (q *queue) behindJoinVerdict() promptstate.Classification {
	return promptstate.Classification{
		Arm:    promptstate.ArmHoldForTurnEnd,
		Reason: "another prompt is joining the running turn; this one waits its turn and is never classified",
		At:     q.deps.Now(),
	}
}

// behindJoinNeverClassified records, at INFO, a prompt kept from the
// classifier by the prompt joining the running turn ahead of it.
func behindJoinNeverClassified(log dlog.Logger, held ids.TurnID, joining joiningPrompt) {
	log.Info(opClassify, "another prompt is joining the running turn; the prompt waits its turn and is never classified", dlog.Context{
		"held_turn": string(held), "joining_turn": string(joining.turn), "running_turn": string(joining.into),
	})
}

// settleJoin settles an after_tool_call verdict against the running turn.
//
// IT TAKES THE DELIVERY LOCK, THEN THE VERDICT LOCK, the one order the queue
// takes them in, and joins under the delivery lock: a turn end pops under it,
// so the running turn's end cannot deliver this prompt a second time while it
// is being sent to join that turn.
func (q *queue) settleJoin(ctx context.Context, sub underway, running ids.TurnID, epoch uint64, c promptstate.Classification, cause joinCause, log dlog.Logger) {
	d := q.lockDelivery(sub.WS)
	defer d.unlock()
	state := d.state
	if !state.lockFreshVerdict(sub.Turn, epoch, c, log) {
		return
	}
	q.record(ctx, sub, c, log)
	state.verdicts.Unlock()
	q.joinLocked(ctx, d, sub, running, cause, log)
}

// joinCause is why a prompt is sent to join the running turn.
type joinCause int

const (
	// joinJudged is the classifier's after_tool_call verdict: one prompt
	// joins at a time.
	joinJudged joinCause = iota
	// joinFlushed is a flush of the held queue (flush.go): every held prompt
	// joins at once, beside the ones already waiting.
	joinFlushed
	// joinReleased is the user's release of one held prompt (Release): it
	// joins at once, beside any already waiting.
	joinReleased
)

// joinLocked sends SUB to join RUNNING, for CAUSE. The caller holds the
// delivery lock (d), which is released for the call itself (call.go). Every
// way the join cannot go leaves the prompt held for the running turn's end,
// with the reason stamped on its verdict. It answers what became of the
// prompt.
func (q *queue) joinLocked(ctx context.Context, d *delivery, sub underway, running ids.TurnID, cause joinCause, log dlog.Logger) joinOutcome {
	log = log.With(dlog.Context{"turn": string(sub.Turn), "running_turn": string(running)})
	held, err := q.standingHold(ctx, sub.WS, sub.Turn)
	switch {
	case errors.Is(err, ErrAlreadyDelivered), errors.Is(err, ErrNoSuchHold):
		log.Info(opJoin, "the prompt no longer stands; there is nothing to send to join the running turn", dlog.Context{"cause": err.Error()})
		return joinGone
	case err != nil:
		log.Error(opJoin, "could not read the prompt's hold; it waits for the running turn to end", dlog.Context{"cause": err.Error()})
		q.recordWaiting(ctx, sub, "the prompt's hold could not be read, so it waits for the running turn to end", log)
		return joinWaiting
	}
	// A SHIM CALL IN FLIGHT DEFERS THE JOIN, it does not refuse it (call.go):
	// one call at a time keeps the join off the shim until the call settles,
	// and the call (a StartTurn above all) is often the very one opening the
	// turn the prompt joins. Recorded waiting here, the prompt would wait out
	// a turn it was judged to join, because its verdict is never taken again
	// (integration TestTheOwnersWorkedExampleOfTheHeldQueue under load,
	// 2026-10-11). The call's settle takes the join again (redrive).
	if q.deferToCall(d, log, "join") {
		q.mu.Lock()
		d.state.deferredJoins = append(d.state.deferredJoins, deferredJoin{sub: sub.untimed(), running: running, cause: cause})
		q.mu.Unlock()
		return joinDeferred
	}
	if reason, blocked := q.joinBlocked(sub.WS, held, running, cause); blocked {
		log.Info(opJoin, "the prompt cannot join the running turn; it waits for it to end", dlog.Context{"why": reason})
		q.recordWaiting(ctx, sub, reason, log)
		return joinWaiting
	}
	sender, ok := q.deps.Client(sub.WS)
	if !ok {
		log.Info(opJoin, "the workspace has no session to send the prompt to; it waits for the running turn to end", nil)
		q.recordWaiting(ctx, sub, "the session was not there to take the prompt into the running turn, so it waits for it to end", log)
		return joinWaiting
	}
	watcher, ok := q.deps.Watcher(sub.WS)
	if !ok {
		log.Info(opJoin, "the workspace has no session watcher; the prompt waits for the running turn to end", nil)
		q.recordWaiting(ctx, sub, "the session was not there to take the prompt into the running turn, so it waits for it to end", log)
		return joinWaiting
	}
	if !watcher.OnTurnJoining(sub.WS, sub.Turn) {
		// A RELEASE INTERRUPTS A TURN IT CANNOT JOIN (owner ruling,
		// 2026-11-10: "Send now" means send now), so nothing is recorded
		// waiting here: the caller interrupts the turn (releaseByInterrupt).
		if cause == joinReleased {
			log.Info(opJoin, "the running turn is one the vendor started, which is never joined; the released prompt interrupts it instead", nil)
			return joinUnjoinable
		}
		log.Info(opJoin, "the running turn is one the vendor started, which is never joined; the prompt waits for it to end", nil)
		q.recordWaiting(ctx, sub, "the running turn is one the agent started on its own, which is never joined, so the prompt waits for it to end", log)
		return joinWaiting
	}
	switch outcome, err := q.sendJoinLocked(ctx, d, sub, running, sender, watcher, []ids.TurnID{sub.Turn}, cause.String(), log); outcome {
	case joinSendSent:
		// A retirement that fails is recorded at ERROR where it failed.
		_ = q.retireDelivered(ctx, sub.WS, sub.Turn, log)
		return joinSent
	case joinSendTurnUnrecorded:
		log.Error(opJoin, "could not record the turn before sending the prompt to join the running turn; it waits for it to end", dlog.Context{"cause": err.Error()})
		q.recordWaiting(ctx, sub, "the prompt's turn could not be recorded, so it waits for the running turn to end", log)
		return joinRefused
	case joinSendAskOpen:
		// A RELEASE INTERRUPTS THE TURN THE ASK BLOCKS, as it does a turn
		// it cannot join: the user chose to send this prompt now.
		if cause == joinReleased {
			log.Info(opJoin, "an ask blocks the vendor, so the released prompt cannot join the running turn; it interrupts it instead", dlog.Context{"cause": err.Error()})
			return joinAskOpen
		}
		log.Info(opJoin, "an ask blocks the vendor, so the prompt cannot join the running turn; it waits for it to end", dlog.Context{"cause": err.Error()})
		q.recordWaiting(ctx, sub, askOpenReason, log)
		return joinWaiting
	case joinSendRecorded:
		// THE PROMPT WAS ANSWERED WHEN IT WAS FIRST SENT: nothing joins
		// the running turn, and the entry retires as delivered
		// (alreadyRecorded, without the pop: the running turn's end pops).
		q.closeRecorded(ctx, sub.WS, sub.Turn, err, opJoin,
			logsite.Msg("the vendor already recorded the prompt sent to join the running turn, so its delivery was lost from the daemon's records; the entry is retired as delivered and nothing joins"), log)
		_ = q.retireDelivered(ctx, sub.WS, sub.Turn, log)
		return joinGone
	case joinSendNoSession:
		// THE HOLD IS THE RECONNECT'S, NOT THE RUNNING TURN'S: that turn's end
		// can be past already, and it would deliver into the same lost session.
		sub.fromHold = true
		if _, err := q.holdForReconnect(ctx, sub, err, log); err != nil {
			// Recorded where it failed. The prompt still stands, unstamped, so
			// the next pop delivers it or holds it again.
			return joinRefused
		}
		return joinNoSession
	default:
		log.Error(opJoin, "the shim refused the prompt sent to join the running turn; it waits for it to end", dlog.Context{"cause": err.Error()})
		q.recordWaiting(ctx, sub, "the session would not take the prompt into the running turn, so it waits for it to end", log)
		return joinRefused
	}
}

// joinSendOutcome is what became of one join's send (sendJoinLocked).
type joinSendOutcome int

const (
	// joinSendSent: the shim took the prompt into the running turn.
	joinSendSent joinSendOutcome = iota
	// joinSendTurnUnrecorded: the prompt's turn could not be recorded, so
	// nothing was sent.
	joinSendTurnUnrecorded
	// joinSendAskOpen: an ask blocks the vendor, so the shim refused it.
	joinSendAskOpen
	// joinSendRecorded: the vendor already recorded the prompt.
	joinSendRecorded
	// joinSendNoSession: no session took it (noSessionTook). Its accepted row
	// still stands: holdForReconnect, which settles this outcome, takes it down.
	joinSendNoSession
	// joinSendRefused: the shim refused it for any other cause.
	joinSendRefused
)

// ErrNoTurnToJoin is the SHIM's own refusal of a prompt sent to join the
// running turn because no turn is open there to join
// (StartTurnFailure.no_turn_to_join): the running turn already left the shim
// and its terminal is on its way. The sender's typed refusal answers errors.Is
// against it, and the prompt is held for the running turn's end exactly as
// under ErrAskOpen.
var ErrNoTurnToJoin = errors.New("promptqueue: the shim holds no turn to join")

// sendJoinLocked sends SUB to join RUNNING: the ONE send every join makes, a
// held prompt's (joinLocked) and a prompt delivered on arrival's
// (joinArrivalLocked), which then settle the outcome as each path's own. The
// watcher has already taken the join (OnTurnJoining); every outcome but
// joinSendSent has withdrawn what the send set up, and carries its cause. The
// call claims CLAIMS, the hold it sends when it sends one, and CAUSE says why
// it joins. The caller holds the delivery lock (d), released for the call
// itself (call.go).
func (q *queue) sendJoinLocked(ctx context.Context, d *delivery, sub underway, running ids.TurnID, sender Sender, watcher Watcher, claims []ids.TurnID, cause string, log dlog.Logger) (joinSendOutcome, error) {
	text := saidText(sub.Said)
	if err := q.recordTurn(ctx, promptstate.Turn{
		ID: sub.Turn, Workspace: sub.WS, Text: text, Origin: sub.Origin.String(), SentBy: sub.SentBy, StartedAt: q.deps.Now(),
	}, log); err != nil {
		watcher.OnTurnOpenFailed(sub.WS, sub.Turn)
		return joinSendTurnUnrecorded, err
	}
	q.mirrorAccepted(sub)
	// THE JOIN IS RECORDED BEFORE THE PROMPT IS SENT. The shim's answer and
	// the vendor's fold travel on different streams: the session watcher can
	// read the prompt folded into the running turn (or the running turn
	// ending with it standing) before the call's answer is taken here, and a
	// join recorded only after the answer was then read as "a folded close for
	// a turn the queue never sent to join" (integration
	// TestAFoldedJoinRunsNoTurnOfItsOwn under load, 2026-10-03). A refused
	// send withdraws it.
	q.addJoin(sub.WS, joiningPrompt{turn: sub.Turn, into: running, said: sub.Said, origin: sub.Origin, sentBy: sub.SentBy})
	var success *shimv1.StartTurnSuccess
	var err error
	d.outside(shimCall{what: "join", turn: sub.Turn, holds: claims}, log, func() {
		var sentBy *SentBy
		if sentBy, err = q.sentByOf(ctx, sub, log); err == nil {
			success, err = sender.JoinRunningTurn(ctx, sub.Turn, sub.Said, sub.Origin, sentBy)
		}
	})
	if err != nil {
		joining := q.withdrawJoining(sub.WS, sub.Turn)
		watcher.OnTurnOpenFailed(sub.WS, sub.Turn)
		if !joining && watcher.TurnInFlight() == nil {
			// THE TURN IT WAS TO JOIN ENDED DURING THE CALL, so the prompt was
			// drawn running in its place (onJoinedTurnStood), and it never ran.
			q.setTurn(sub.WS, nil)
			log.Info(opJoin, "the refused prompt was drawn running since the turn it was to join ended; no turn is drawn now", nil)
		}
		if noSessionTook(err) {
			return joinSendNoSession, err
		}
		// THE ACCEPTED ROW DRAWN BEFORE THE CALL COMES DOWN: the prompt did
		// not go, so the feed must not show it accepted.
		q.retractAccepted(sub.WS, sub.Turn)
		switch {
		case errors.Is(err, ErrAskOpen):
			return joinSendAskOpen, err
		case errors.Is(err, ErrNoTurnToJoin):
			// THE SHIM'S VIEW IS AHEAD OF THE QUEUE'S: the running turn left
			// the shim, and its terminal is on its way here. The prompt is
			// held for that turn's end and delivered as the next turn, exactly
			// as a prompt an ask kept out is.
			log.Info(opJoin, "the shim holds no turn for the prompt to join; it is held for the running turn's end, as a prompt an ask keeps out is", dlog.Context{"running_turn": string(running), "cause": err.Error()})
			return joinSendAskOpen, err
		case errors.Is(err, ErrPromptRecorded):
			return joinSendRecorded, err
		}
		return joinSendRefused, err
	}
	q.deps.Footer.OnSubmission(sub.WS, footer.Submission{Stage: footer.StageAfterToolCall})
	handOver(sub.WS, success, watcher)
	q.recordWork(ctx, sub.WS, log)
	log.Info(opJoin, "sent the prompt to join the running turn after its current tool call; nothing was interrupted", dlog.Context{"cause": cause})
	return joinSendSent, nil
}

// joinOutcome is what became of a prompt sent to join the running turn.
type joinOutcome int

const (
	// joinSent: the shim took it into the running turn.
	joinSent joinOutcome = iota
	// joinDeferred: a shim call stands, and its settle sends it (redrive).
	joinDeferred
	// joinWaiting: it could not go, and waits for the running turn's end with
	// the reason on its verdict.
	joinWaiting
	// joinGone: it no longer stands; something else delivered or dropped it.
	joinGone
	// joinRefused: the session refused it (the shim answered the join with an
	// error, or its turn could not be recorded), and it waits for the running
	// turn's end with the reason on its verdict.
	joinRefused
	// joinNoSession: no session took it, though the daemon believed one up
	// (noSessionTook); it waits under the reconnect hold.
	joinNoSession
	// joinUnjoinable: the running turn is one the vendor started, which is
	// never joined. Answered for a release alone, which interrupts the turn
	// instead, so nothing is recorded waiting; every other cause waits.
	joinUnjoinable
	// joinAskOpen: an ask blocks the vendor, so it cannot join. Answered for
	// a release alone, which interrupts the turn instead; every other cause
	// waits.
	joinAskOpen
)

func (c joinCause) String() string {
	switch c {
	case joinJudged:
		return "judged"
	case joinFlushed:
		return "flushed"
	case joinReleased:
		return "released"
	default:
		return fmt.Sprintf("join_cause(%d)", int(c))
	}
}

// joinBlocked answers why HELD cannot join RUNNING now, if something keeps
// it: the running turn ended before the prompt was sent (it then waits for the
// pop, in order), its kill is confirmed and it is stopping (stopping.go),
// another prompt already joins it (for a judged join alone: a
// flush sends every prompt beside the rest), the workspace drains for a
// bounce, or an edit withholds the prompt. A shim call in flight is not among
// them: it defers the join to its settle (joinLocked).
func (q *queue) joinBlocked(ws ids.WorkspaceID, held promptstate.HeldPrompt, running ids.TurnID, cause joinCause) (string, bool) {
	if !q.isRunning(ws, running) {
		return "the turn it was to join ended before it was sent, so it waits its turn", true
	}
	if q.isStopping(ws, running) {
		return stoppingReason, true
	}
	if other, ok := q.joining(ws); ok && cause == joinJudged {
		return "another prompt (" + string(other.turn) + ") is already joining the running turn, so this one waits for it to end", true
	}
	if q.isDraining(ws) {
		return "the workspace is draining for a bounce, so the prompt waits for the new session", true
	}
	if q.withheldByEdit(ws, held) {
		return "the prompt is being edited, so it waits for the running turn to end", true
	}
	return "", false
}

// addJoin records a prompt sent to join the running turn, behind any already
// waiting.
func (q *queue) addJoin(ws ids.WorkspaceID, joined joiningPrompt) {
	q.mu.Lock()
	defer q.mu.Unlock()
	state := q.stateLocked(ws)
	state.joins = append(state.joins, joined)
}

// withdrawJoining clears the joining prompt whose own turn is TURN: a send
// the shim refused joined nothing. It reports whether the prompt was still
// joining: the end of the turn it was sent into takes it from the joins.
func (q *queue) withdrawJoining(ws ids.WorkspaceID, turn ids.TurnID) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, joining := q.stateLocked(ws).endJoiningLocked(turn)
	return joining
}

// endJoiningLocked clears the joining prompt whose own turn is TURN, and
// answers it; q.mu is held.
func (state *wsState) endJoiningLocked(turn ids.TurnID) (joiningPrompt, bool) {
	for i, joined := range state.joins {
		if joined.turn != turn {
			continue
		}
		state.joins = slices.Delete(state.joins, i, i+1)
		return joined, true
	}
	return joiningPrompt{}, false
}

// standJoinsLocked takes the prompts sent to join ENDED, which ended without
// folding them in, and answers the OLDEST, which now runs as its own turn: the
// rest now join it, as the vendor runs them all as one prompt batch. q.mu is
// held.
func (state *wsState) standJoinsLocked(ended ids.TurnID) (joiningPrompt, bool) {
	var stood joiningPrompt
	found := false
	kept := state.joins[:0]
	for _, joined := range state.joins {
		switch {
		case joined.into != ended:
			kept = append(kept, joined)
		case !found:
			stood, found = joined, true
		default:
			joined.into = stood.turn
			kept = append(kept, joined)
		}
	}
	state.joins = kept
	// ANOTHER TURN'S END LEAVES THE JOIN STOOD IN FLIGHT WHERE IT IS. A join
	// waiting behind it can be told ended first, when the vendor ran that one and
	// a catch-up brings its terminal ahead of the row folding this one into it.
	if found || state.stood.turn == ended {
		state.stood = stood
	}
	return stood, found
}

// restandLocked moves the turn in flight from FOLDED, a join stood when the
// turn it joined ended, to RUNNING, the join the vendor folded it into: every
// prompt that joined FOLDED, waiting or already folded in, joins RUNNING, and
// FOLDED is answered as a join of RUNNING. It answers false, changing nothing,
// when FOLDED was not the join stood or RUNNING does not wait to join it. q.mu
// is held.
func (state *wsState) restandLocked(folded, running ids.TurnID) (was, now joiningPrompt, ok bool) {
	if state.stood.turn == "" || state.stood.turn != folded {
		return joiningPrompt{}, joiningPrompt{}, false
	}
	at := slices.IndexFunc(state.joins, func(joined joiningPrompt) bool {
		return joined.turn == running && joined.into == folded
	})
	if at < 0 {
		return joiningPrompt{}, joiningPrompt{}, false
	}
	was, now = state.stood, state.joins[at]
	state.joins = slices.Delete(state.joins, at, at+1)
	for i := range state.joins {
		if state.joins[i].into == folded {
			state.joins[i].into = running
		}
	}
	for _, joined := range state.takeFoldedLocked(folded) {
		joined.into = running
		state.keepFoldedLocked(joined)
	}
	now.into = was.into
	was.into = running
	state.stood = now
	return was, now, true
}

// keepFoldedLocked keeps a prompt the vendor folded in until the turn it
// joined ends: answered if that turn completes, resubmitted if it fails
// (resubmitFolded). q.mu is held.
func (state *wsState) keepFoldedLocked(joined joiningPrompt) {
	if state.folded == nil {
		state.folded = map[ids.TurnID][]joiningPrompt{}
	}
	state.folded[joined.into] = append(state.folded[joined.into], joined)
}

// onFolded closes the turn of a prompt the vendor folded into INTO. It ran no
// turn of its own, so nothing about the running turn changes: no interrupt
// clears, no session act retires, nothing is popped, and no banner is raised. A
// prompt that already stood as its own turn, folded into another that was to
// join it, hands that other the turn in flight.
//
// THE PROMPT'S FATE IS INTO'S, which the row names; which turn runs now says
// nothing of it. While INTO runs the prompt is kept until it ends. INTO may be
// over already, since a catch-up wider than one page can bring its terminal
// ahead of the fold: its own end then came too early to resubmit the prompt, so
// UNANSWERED is what the caller resubmits when INTO failed.
//
// GOESON is whether the session's turn goes on. A prompt that stood as its own
// turn and hands it to no other leaves that turn over, and the caller ends it as
// a turn end, which stands the next join or delivers what is held.
func (q *queue) onFolded(ctx context.Context, ws ids.WorkspaceID, turn, into ids.TurnID, log dlog.Logger) (unanswered []joiningPrompt, goesOn bool) {
	fields := dlog.Context{"folded_into": string(into)}
	over, failed := q.foldTargetOver(ctx, ws, into, log)
	q.mu.Lock()
	state := q.stateLocked(ws)
	joined, wasJoining := state.endJoiningLocked(turn)
	if !wasJoining && turn != "" && state.stood.turn == turn {
		// THE JOIN STOOD IN FLIGHT WAS FOLDED INTO ANOTHER JOIN, which is the
		// one that runs: the watcher already stands it in flight.
		if was, restood, moved := state.restandLocked(turn, into); moved {
			state.keepFoldedLocked(was)
			q.mu.Unlock()
			q.closeFolded(ctx, ws, turn, fields, log)
			q.onJoinedTurnStood(ws, restood, log)
			return nil, true
		}
		// WHAT IT TOOK IN WHILE IT STOOD WENT WHERE IT WENT.
		took := append([]joiningPrompt{state.stood}, state.takeFoldedLocked(turn)...)
		state.stood = joiningPrompt{}
		q.mu.Unlock()
		log.Info(opJoin, "a prompt that had already stood as its own turn was folded into a turn that is over; its turn ends unrun", dlog.Merge(fields, dlog.Context{
			"folded_into_failed": failed,
		}))
		if failed {
			unanswered = took
		}
		return unanswered, false
	}
	switch {
	case wasJoining && over && failed:
		unanswered = []joiningPrompt{joined}
	case wasJoining && !over:
		joined.into = into
		state.keepFoldedLocked(joined)
	}
	q.mu.Unlock()
	if !wasJoining {
		log.Error(opJoin, "a turn closed as folded that was not the prompt joining the running turn", dlog.Merge(fields, dlog.Context{
			"invariant_violation": "a folded close for a turn the queue never sent to join",
		}))
	}
	q.closeFolded(ctx, ws, turn, fields, log)
	return unanswered, true
}

// closeFolded closes a folded prompt's turn, beside a turn that goes on.
func (q *queue) closeFolded(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, fields dlog.Context, log dlog.Logger) {
	_ = q.closeTurn(ctx, ws, turn, promptstate.CloseFolded, log)
	log.Info(opJoin, "the vendor folded the prompt into the running turn; its own turn closed unrun", fields)
}

// foldTargetOver reads off its durable row whether INTO, the turn that took a
// folded prompt, is over, and whether it failed. A turn with no row is one the
// queue never recorded, and runs as far as it can tell. A row that cannot be
// read is recorded at ERROR: the prompt is then kept as for a running turn.
func (q *queue) foldTargetOver(ctx context.Context, ws ids.WorkspaceID, into ids.TurnID, log dlog.Logger) (over, failed bool) {
	record, err := q.deps.DB.Turn(ctx, ws, into)
	switch {
	case errors.Is(err, statepkg.ErrNotFound):
		return false, false
	case err != nil:
		log.Error(opJoin, "could not read whether the turn that took a folded prompt is over; if it failed, the prompt is not resubmitted",
			dlog.Context{"folded_into": string(into), "cause": err.Error()})
		return false, false
	}
	return record.Close != nil, record.Close != nil && record.Close.Failed()
}

// askOpenReason is the verdict reason of a prompt held because an ask blocked
// the vendor before the prompt joined the running turn: refused at the join
// (StartTurnFailure.ask_open), or given back by the vendor after it
// (conversation.v1.SessionJoinWithdrawn).
const askOpenReason = "a question or permission ask is waiting on you, so the prompt waits for the running turn to end"

// onWithdrawn takes a prompt the vendor gave back before taking it into the
// running turn (conversation.v1.SessionJoinWithdrawn) BACK TO THE HELD TRAY
// (owner ruling, 2026-10-23): an ask opened while it waited, so it must not
// stand in the feed as accepted beside a card the user has not answered.
//
//   - Its accepted row comes down, and its own turn closes unrun
//     (promptstate.CloseWithdrawn), drawing no ending.
//   - It is held again in its ORIGINAL PLACE (its hold's QueuedAt) under a
//     NEW turn id, waiting for the running turn's end: a turn id is started
//     once, and the shim derives the prompt's vendor uuid from it, so the
//     uuid the vendor cancelled is never sent again.
//
// It answers whether the prompt was still waiting to join. One that had
// already stood as its own turn (the turn it joined ended before the vendor
// gave it back) was the session's turn, and the caller ends it as a turn end,
// which delivers what is held, this prompt first.
func (q *queue) onWithdrawn(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, log dlog.Logger) bool {
	q.mu.Lock()
	joined, wasJoining := q.stateLocked(ws).endJoiningLocked(turn)
	q.mu.Unlock()
	if !wasJoining {
		q.retractAccepted(ws, turn)
		q.reholdWithdrawn(ctx, ws, turn, log)
		log.Info(opJoin, "the vendor gave back a prompt that had already stood as its own turn; it is held again and the turn ends", nil)
		return false
	}
	d := q.lockDelivery(ws)
	defer d.unlock()
	q.retractAccepted(ws, turn)
	_ = q.closeTurn(ctx, ws, turn, promptstate.CloseWithdrawn, log)
	q.reholdWithdrawn(ctx, ws, turn, log)
	log.Info(opJoin, "an ask opened before the vendor took in the prompt sent to join the running turn; it is held again", dlog.Context{
		"joined_turn": string(joined.into),
	})
	return true
}

// reholdWithdrawn puts the withdrawn prompt of TURN back in the held tray, in
// its original place, under a new turn id and the ask-open verdict.
//
// A JOINING PROMPT ALWAYS CAME FROM A HOLD (a judged join and a flush both send
// a standing hold), so its hold's record is there to restore. One that is not
// is an invariant violation, recorded at ERROR: the prompt is then lost from
// the queue, and the record names it.
func (q *queue) reholdWithdrawn(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, log dlog.Logger) {
	fields := dlog.Context{"withdrawn_turn": string(turn)}
	held, found, err := q.deps.DB.HeldPromptByTurn(ctx, turn)
	switch {
	case err != nil:
		log.Error(opJoin, "could not read the withdrawn prompt's hold; it is lost from the queue", dlog.Merge(fields, dlog.Context{"cause": err.Error()}))
		return
	case !found:
		q.rewaitWithdrawnArrival(ctx, ws, turn, fields, log)
		return
	}
	again := heldAgain(held, nil, &promptstate.Classification{Arm: promptstate.ArmHoldForTurnEnd, Reason: askOpenReason, At: q.deps.Now()})
	fields["held_turn"] = string(again.Turn)
	if err := q.deps.DB.PutHeldPrompt(ctx, again); err != nil {
		log.Error(opJoin, "could not hold the withdrawn prompt again; it is lost from the queue", dlog.Merge(fields, dlog.Context{"cause": err.Error()}))
		return
	}
	log.Info(opJoin, "the withdrawn prompt is held again in its place, waiting for the running turn to end", fields)
	// A tray that could not be republished is recorded at ERROR by pushTray;
	// the hold itself is durable either way.
	_ = q.pushTray(ctx, ws, log)
}

// rewaitWithdrawnArrival puts a withdrawn prompt that had no hold, which is a
// prompt delivered on arrival (arrival.go), back under an arrival wait for the
// running turn's end, under a new turn id for the reason reholdWithdrawn's
// prompt takes one. Its turn record holds what it said.
func (q *queue) rewaitWithdrawnArrival(ctx context.Context, ws ids.WorkspaceID, turn ids.TurnID, fields dlog.Context, log dlog.Logger) {
	// EVERY JOINING PROMPT WAS SENT FROM A STANDING HOLD OR ARRIVED, and its
	// turn was recorded before it was sent: one with neither is lost, at
	// ERROR, naming what is missing.
	record, err := q.deps.DB.Turn(ctx, ws, turn)
	if err != nil || !promptorigin.DeliveredOnArrival(promptorigin.Named(record.Origin)) {
		missing := dlog.Context{
			"origin":              record.Origin,
			"invariant_violation": "every prompt sent to join the running turn was sent from a standing hold or arrived",
		}
		if err != nil {
			missing["cause"] = err.Error()
		}
		log.Error(opJoin, "the withdrawn prompt has no hold to restore; it is lost from the queue", dlog.Merge(fields, missing))
		return
	}
	origin := promptorigin.Named(record.Origin)
	again := ids.NewTurnID()
	fields["waiting_turn"] = string(again)
	if err := q.deps.DB.RecordTurnSuccession(ctx, promptstate.TurnSuccession{
		Workspace: ws, Turn: turn, Kind: promptstate.SuccessionReheld, Successor: again, At: q.deps.Now(),
	}); err != nil {
		log.Error(opJoin, "could not record the move of the withdrawn prompt; it is lost from the queue", dlog.WithCause(fields, err))
		return
	}
	sub := underway{Submission: Submission{WS: ws, Turn: again, Said: feed.SaidText(record.Text), Origin: origin, SentBy: record.SentBy, Delivery: promptstate.DeliveryDeferred}}
	if _, err := q.awaitArrival(ctx, sub, promptstate.WaitTurnEnd, askOpenReason, log); err != nil {
		log.Error(opJoin, "could not put the withdrawn prompt back under its wait; it is lost from the queue", dlog.WithCause(fields, err))
		return
	}
	log.Info(opJoin, "the withdrawn prompt waits again for the running turn to end", fields)
}

// onJoinedTurnStood gives the footer and the roster the turn fact of a joining
// prompt that now runs as its own turn: the turn it was sent to join ended
// without folding it in.
func (q *queue) onJoinedTurnStood(ws ids.WorkspaceID, joined joiningPrompt, log dlog.Logger) {
	started := &footer.TurnStarted{ID: joined.turn, At: q.deps.Now(), Act: footer.ActPrompt}
	q.deps.Footer.SetTurn(ws, started)
	q.deps.Sidebar.SetTurn(ws, started)
	q.ackTurn(ws)
	log.Info(opJoin, "the turn the prompt was sent to join ended without folding it in; it runs as its own turn", dlog.Context{
		"joining_turn": string(joined.turn), "joined_turn": string(joined.into),
	})
}

// takeFoldedLocked removes and answers the prompts folded into TURN; q.mu is
// held. Every end of a turn takes them, so none outlives the turn it joined.
func (state *wsState) takeFoldedLocked(turn ids.TurnID) []joiningPrompt {
	folded := state.folded[turn]
	delete(state.folded, turn)
	return folded
}

// resubmitFolded resubmits, each as its own turn and in the order they were
// folded, the prompts the vendor folded into a turn that then FAILED: they are
// in the transcript, but the turn that took them never answered them. It runs
// after the failed turn's end has released the delivery lock, so each goes
// through submit — delivered at once into a free session, or held, DEFERRED,
// behind whatever the turn end delivered first — and is not counted again:
// Submit counted it when it first arrived.
func (q *queue) resubmitFolded(ws ids.WorkspaceID, failed ids.TurnID, folded []joiningPrompt, log dlog.Logger) {
	for _, prompt := range folded {
		if prompt.unread {
			log.Error(opJoin, "a prompt folded into a turn that failed was restored without its words, so it cannot be resubmitted and stays unanswered", dlog.Context{
				"failed_turn": string(failed), "folded_turn": string(prompt.turn),
			})
			continue
		}
		again := ids.NewTurnID()
		fields := dlog.Context{"failed_turn": string(failed), "folded_turn": string(prompt.turn), "resubmitted_turn": string(again)}
		// THE MOVE IS RECORDED BEFORE THE NEW TURN IS SUBMITTED, so what
		// follows the prompt already follows it there when it runs. A move
		// that could not be recorded leaves the prompt unresubmitted: it
		// would run as a turn nothing following it can find.
		if err := q.deps.DB.RecordTurnSuccession(context.Background(), promptstate.TurnSuccession{
			Workspace: ws, Turn: prompt.turn, Kind: promptstate.SuccessionResubmitted, Successor: again, At: q.deps.Now(),
		}); err != nil {
			fields["cause"] = err.Error()
			log.Error(opJoin, "could not record the move of a prompt folded into a turn that failed; it is not resubmitted and stays unanswered", fields)
			continue
		}
		disposition, err := q.submit(context.Background(), underway{Submission: Submission{
			WS: ws, Turn: again, Said: prompt.said, Origin: prompt.origin, SentBy: prompt.sentBy,
			// DEFERRED: it runs as its own turn and never interrupts one the
			// failed turn's end delivered ahead of it.
			Delivery: promptstate.DeliveryDeferred,
		}})
		if err != nil {
			fields["cause"] = err.Error()
			log.Error(opJoin, "could not resubmit a prompt folded into a turn that failed; it stays unanswered", fields)
			continue
		}
		fields["delivered"] = disposition.Delivered
		log.Info(opJoin, "resubmitted a prompt folded into a turn that failed, so it is answered as its own turn", fields)
	}
}
