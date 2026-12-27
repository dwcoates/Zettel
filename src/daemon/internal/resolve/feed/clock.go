package feed

import (
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// THE HEAD'S CLOCK. Every purple-titled tool card -- a tool call, a question,
// a permission, a skill, a hook -- heads with one FeedToolCardClock: the
// instant its unit began, and, once it settles, the instant it stopped. The
// client ticks the running one and draws the stopped one's span, so the
// daemon states instants and never a figure. These three builders are the
// only way a card gets its clock, so every card's clock obeys one rule: no
// start, no clock; a stop before the start, no clock.

// runningClock is the clock of a unit under way since STARTMS, or nil when no
// start was stated.
func runningClock(startMs int64) *frontendv1.FeedToolCardClock {
	if startMs <= 0 {
		return nil
	}
	return &frontendv1.FeedToolCardClock{
		StartedAtMs: startMs,
		Span:        &frontendv1.FeedToolCardClock_Running{Running: &frontendv1.FeedToolCardClockRunning{}},
	}
}

// stoppedClock is the clock of a unit that ran from STARTMS to ENDMS, or nil
// when either instant is missing or the stop precedes the start: a settled
// card can neither tick nor show a span it does not know.
func stoppedClock(startMs, endMs int64) *frontendv1.FeedToolCardClock {
	if startMs <= 0 || endMs <= 0 || endMs < startMs {
		return nil
	}
	return &frontendv1.FeedToolCardClock{
		StartedAtMs: startMs,
		Span: &frontendv1.FeedToolCardClock_Stopped{
			Stopped: &frontendv1.FeedToolCardClockStopped{EndedAtMs: endMs},
		},
	}
}

// settledClock is the clock of a unit whose SETTLE carries its instant: from
// its start (clockStart) to the settle. Nil when the settle states no instant.
func settledClock(heldStartMs int64, settled *conversationv1.AgentActivitySettledAt) *frontendv1.FeedToolCardClock {
	if settled == nil {
		return nil
	}
	return stoppedClock(clockStart(heldStartMs, settled), settled.GetAtMs())
}

// clockStart is the start a settled unit's clock counts from. A START THIS
// PROCESS HELD STANDS: the restated start is the same instant, and taking the
// held one keeps a live card's clock exactly where it was. A replayed card,
// whose start the store no longer holds, counts from the start its settle
// RESTATES. Zero when neither is known.
func clockStart(heldStartMs int64, settled *conversationv1.AgentActivitySettledAt) int64 {
	if heldStartMs != 0 {
		return heldStartMs
	}
	return settled.GetStartedAt().GetAtMs()
}

// runStart is what is known of when a run began, for a run drawn as a BUBBLE
// HEAD -- a subagent's or a detached shell's -- whose clock is a bare start
// instant beside its state rather than a FeedToolCardClock.
//
// A LIVE RUN AND A STOPPED ONE ARE TWO QUESTIONS, asked of two methods. Only
// `live` is handed the daemon's clock, so a run that has stopped can never be
// stamped with the moment it was drawn, which for a replayed run lies hours
// after its end.
type runStart struct {
	// statedMs is the start the producer stated: a start frame's own instant,
	// or the one a settle restates. Zero until one is known.
	statedMs int64
	// derivedMs is the start a settle's duration gives (end less duration),
	// used only while none is stated. Zero until one is known.
	derivedMs int64
	// seenMs is the daemon-clock instant the run was first drawn LIVE with no
	// start stated, stamped once. It is the live clock's stand-in, so the
	// clock counts from a sane instant rather than the epoch until the start
	// lands.
	//
	// A RUN'S FIRST FRAME NEED NOT BE ITS START. Two producers write one run
	// under one key (the shim's stream and the sidecar's file tail), so a
	// reconnect or a replay can deliver an update before the re-announced
	// start.
	seenMs int64
}

// state records MS as the run's start. A frame that names no instant (zero)
// says nothing, and leaves what is known.
func (s *runStart) state(ms int64) {
	if ms != 0 {
		s.statedMs = ms
	}
}

// restate records the start SETTLED closes, unless one is already known: the
// restated start is the same instant, and the one held stands (clockStart).
func (s *runStart) restate(settled *conversationv1.AgentActivitySettledAt) {
	s.statedMs = clockStart(s.statedMs, settled)
}

// derive records the start of a run that ended at ENDMS after DURATIONMS. The
// first one derived stands; a pair that gives no start says nothing.
func (s *runStart) derive(endMs int64, durationMs uint64) {
	if s.derivedMs == 0 {
		s.derivedMs = startFromDuration(endMs, durationMs)
	}
}

// startFromDuration answers the start of a run that ended at ENDMS after
// DURATIONMS, or zero when either is not stated or the duration is longer than
// any run that ended then could have taken.
func startFromDuration(endMs int64, durationMs uint64) int64 {
	if endMs <= 0 || durationMs == 0 || durationMs >= uint64(endMs) {
		return 0
	}
	return endMs - int64(durationMs)
}

// neverSeenLive drops the first-drawn instant: the run it stood in for had
// already stopped when it was drawn, so nobody watched it from there.
func (s *runStart) neverSeenLive() { s.seenMs = 0 }

// known answers the start the producer's own facts give, stated before
// derived, or zero when they give none.
func (s runStart) known() int64 {
	if s.statedMs != 0 {
		return s.statedMs
	}
	return s.derivedMs
}

// live answers the instant a run under way counts from: its known start, else
// the instant it was first drawn live, stamped here once off NOW.
func (s *runStart) live(now func() time.Time) int64 {
	if start := s.known(); start != 0 {
		return start
	}
	if s.seenMs == 0 {
		s.seenMs = now().UnixMilli()
	}
	return s.seenMs
}

// ended answers the start of a run that stopped at ENDMS, or zero when it is
// not known, by stoppedClock's rule: no start, no clock; a stop before the
// start, no clock. A run watched live with no start known keeps the instant
// it counted from, as long as that lies before its end. A run whose end nobody
// observed (zero: a person's stop, a loss) keeps the start it knows, which
// contradicts nothing.
func (s runStart) ended(endMs int64) int64 {
	start := s.known()
	if endMs == 0 {
		return start
	}
	if start == 0 {
		start = s.seenMs
	}
	return stoppedClock(start, endMs).GetStartedAtMs()
}
