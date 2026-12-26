package promptqueue

import (
	"context"
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/state/promptstate"
	"zettel/logging/logsite"
)

// The messages a release's records carry, one per outcome, shared by a fresh
// press and a replayed one so the two read alike.
const (
	msgReleaseWaits     = "the release cannot go yet; it is accepted and goes the moment what keeps it clears"
	msgReleaseRefused   = "the release is refused"
	msgReleaseWithdrawn = "the waiting Send now is withdrawn: the release is now refused"
)

// settleRelease applies DECISION to HELD: a waiting press is marked (or its
// mark updated) and the tray republished, a refusal clears any mark and
// answers its typed cause, and a sent prompt answers nothing. REPLAY is a
// waiting press taken again (replaySentNow), whose unchanged wait is recorded
// at DEBUG rather than said again. The caller holds the delivery lock.
func (q *queue) settleRelease(ctx context.Context, d *delivery, held promptstate.HeldPrompt, decision releaseDecision, replay bool, log dlog.Logger) error {
	switch decision.verdict {
	case releaseSent:
		return nil
	case releaseFailed:
		return decision.err
	case releaseWaits:
		if held.SentNow != nil && held.SentNow.WaitsFor == decision.waitsFor {
			log.Debug(opRelease, "the waiting Send now still waits", dlog.Context{"waits_for": decision.waitsFor, "replay": replay})
			return nil
		}
		if err := q.markSentNow(ctx, d, held, &promptstate.SentNow{At: q.deps.Now(), WaitsFor: decision.waitsFor}, log); err != nil {
			return err
		}
		log.Info(opRelease, msgReleaseWaits, dlog.Context{"waits_for": decision.waitsFor, "replay": replay})
		return nil
	case releaseRefused:
		message := logsite.Msg(msgReleaseRefused)
		if held.SentNow != nil {
			message = logsite.Msg(msgReleaseWithdrawn)
			if err := q.markSentNow(ctx, d, held, nil, log); err != nil {
				return err
			}
		}
		log.Log(dlog.LevelInfo, opRelease, message, dlog.Context{"cause": string(decision.refusal), "replay": replay})
		return &ReleaseRefusedError{Cause: decision.refusal}
	default:
		panic("promptqueue: unknown release verdict")
	}
}

// markSentNow records MARK on HELD (nil clears it) and republishes the tray.
// A hold retired meanwhile has gone, and is answered as delivered.
func (q *queue) markSentNow(ctx context.Context, d *delivery, held promptstate.HeldPrompt, mark *promptstate.SentNow, log dlog.Logger) error {
	if err := q.deps.DB.SetHeldPromptSentNow(ctx, held.Turn, mark); err != nil {
		if errors.Is(err, promptstate.ErrHoldRetired) {
			log.Info(opRelease, "the prompt was retired before its Send now could be recorded", dlog.Context{"cause": err.Error()})
			return ErrAlreadyDelivered
		}
		log.Error(opRelease, "could not record the Send now on the held prompt", dlog.Context{
			"cause": err.Error(), "sent_now": mark != nil,
		})
		return err
	}
	if mark != nil {
		q.noteSentNowStanding(d.ws)
	}
	return q.pushTray(ctx, d.ws, log)
}

// noteSentNowStanding records that a "Send now" mark stands on WS, so the
// next release of its delivery lock takes it (replaySentNow). It is the ONE
// place a mark's recording clears the replay's "none waiting" shortcut.
func (q *queue) noteSentNowStanding(ws ids.WorkspaceID) {
	q.mu.Lock()
	q.stateLocked(ws).sentNowNone = false
	q.mu.Unlock()
}

// replaySentNow takes again every "Send now" waiting on the workspace, in the
// order the prompts were queued, on the path a fresh press takes. It runs at
// every release of the delivery lock (delivery.unlock), with the lock held
// and no shim call standing; a call's settle replays instead.
func (q *queue) replaySentNow(d *delivery) {
	q.mu.Lock()
	skip := d.state.sentNowNone || d.state.call != nil
	q.mu.Unlock()
	if skip {
		return
	}
	ctx := context.Background()
	log, err := q.logger(ctx, d.ws)
	if err != nil {
		// q.logger recorded the failure. The marks are durable, and the pop
		// still takes them first.
		return
	}
	standing, err := q.deps.DB.HeldPrompts(ctx, d.ws)
	if err != nil {
		log.Error(opRelease, "could not read the holds to take a waiting Send now again; the marks stand", dlog.Context{"cause": err.Error()})
		return
	}
	marked := 0
	for _, held := range inQueueOrder(standing) {
		if held.Tombstone != nil || held.SentNow == nil {
			continue
		}
		marked++
		held := held
		hlog := log.With(dlog.Context{"turn": string(held.Turn)})
		if q.claimedByCall(d.ws, held.Turn) {
			continue
		}
		if err := q.settleRelease(ctx, d, held, q.decideRelease(ctx, d, held, hlog), true, hlog); err != nil {
			var refusal *ReleaseRefusedError
			if !errors.As(err, &refusal) {
				hlog.Info(opRelease, "a waiting Send now could not be taken again; its mark stands", dlog.Context{"cause": err.Error()})
			}
		}
		// A send makes a call, which can stand only inside it; anything owed
		// to it is the unlock's to run before the next replay.
		if q.redriveOwed(d.state) {
			return
		}
	}
	if marked == 0 {
		q.mu.Lock()
		d.state.sentNowNone = true
		q.mu.Unlock()
	}
}
