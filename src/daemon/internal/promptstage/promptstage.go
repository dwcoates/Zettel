// Package promptstage times the stages of a submitted prompt inside the
// daemon, so a slow submission names the stage that took the time.
//
// A LAP TIMER, SO THE STAGES OF ONE PROMPT ADD UP: a lap runs from the end of
// the lap before it, so no part of a submission is counted twice and none is
// left out. The timer travels with the submission through the one goroutine
// that answers it, and hands its laps to the Recorder only once the submission
// is answered. Taking a lap reads the clock and writes to the timer alone.
package promptstage

import "time"

// Stage is one stage of a prompt's way through the daemon: the `stage` label
// of zettel_prompt_stage_seconds.
type Stage string

// The stages a submission's own answer waits on, in the order they come. The
// laps of one submission add up to its SubmitPrompt's time in the handler.
const (
	// Prepare is the SubmitPrompt handler's entry to the submission handed to
	// the queue: the workspace resolved, the prompt recognized, its turn
	// minted and the notes the daemon owes the agent added.
	Prepare Stage = "prepare"
	// Decide is the queue choosing whether the prompt goes or is held, its
	// wait for the workspace's delivery lock included.
	Decide Stage = "decide"
	// DrawRow is a prompt chosen to go, to its turn recorded and its row
	// handed to the feed.
	DrawRow Stage = "draw_row"
	// DrawTray is a prompt chosen to be held, to its hold recorded and its
	// card handed to the held section.
	DrawTray Stage = "draw_tray"
	// OpenTurn is the row drawn to the shim asked to start the turn: the
	// status surfaces and the session watcher told of it.
	OpenTurn Stage = "open_turn"
	// StartTurn is the StartTurn call to the shim, alone.
	StartTurn Stage = "start_turn"
	// Answer is the shim's answer to SubmitPrompt's, for a prompt that went.
	Answer Stage = "answer"
	// AnswerHeld is the card drawn to SubmitPrompt's answer, for a prompt that
	// was held.
	AnswerHeld Stage = "answer_held"
	// Others is what the queue did for the workspace's other prompts under this
	// one's delivery lock, shim calls included: the holds it released ahead of
	// it, the oldest held prompt it tried because of it, and the decisions its
	// own shim call deferred. A held prompt the user sent to go at once leaves
	// its hold here too. Every prompt has one, near zero when nothing waited.
	Others Stage = "others"
)

// The stages nobody's answer waits on, each recorded alone.
const (
	// Classify is one classifier call that returned a verdict on a held prompt.
	Classify Stage = "classify"
	// SessionWait is a prompt held because its session was not up, from the hold
	// to the session coming up. What each wait covers is promptqueue's
	// noteSessionWait.
	SessionWait Stage = "session_wait"
)

// All is every stage, the closed vocabulary of the `stage` label.
var All = []Stage{Prepare, Decide, DrawRow, DrawTray, OpenTurn, StartTurn, Answer, AnswerHeld, Others, Classify, SessionWait}

// Recorder takes one stage's time (runtimemetrics.Surface). It is called on
// the submit path, so it must be one atomic update: no lock, no I/O.
type Recorder interface {
	ObservePromptStage(stage Stage, took time.Duration)
}

// lap is one stage's time so far.
type lap struct {
	stage Stage
	took  time.Duration
}

// Timer times one submission's stages. It belongs to the goroutine answering
// the submission and is never shared: whoever keeps the submission for later
// takes a copy without it.
//
// A NIL TIMER TIMES NOTHING, and is what every prompt no SubmitPrompt answers
// for carries (a daemon notice, a merge brief, a held prompt delivered later):
// their stages are nobody's wait.
type Timer struct {
	recorder Recorder
	now      func() time.Time
	last     time.Time
	// answer is the stage the submission's answer ends, once the prompt went or
	// was held; empty before, and for a submission that goes neither way.
	answer Stage
	// dropped reports that the submission is timed no more (Drop).
	dropped bool
	laps    []lap
}

// lapsPerPrompt is room for every lap of a delivered or a held prompt, so an
// ordinary submission allocates its laps once.
const lapsPerPrompt = 7

// Start starts timing a submission from now, on NOW's clock.
func Start(recorder Recorder, now func() time.Time) *Timer {
	return &Timer{recorder: recorder, now: now, last: now(), laps: make([]lap, 0, lapsPerPrompt)}
}

// Lap ends STAGE here, and starts the next. A stage reached twice in one
// submission (a decision interrupted by the queue's work for other prompts) is
// timed as the sum of both.
func (t *Timer) Lap(stage Stage) {
	if t == nil || t.dropped {
		return
	}
	now := t.now()
	took := now.Sub(t.last)
	t.last = now
	switch stage {
	case StartTurn:
		t.answer = Answer
	case DrawTray:
		t.answer = AnswerHeld
	}
	for i := range t.laps {
		if t.laps[i].stage == stage {
			t.laps[i].took += took
			return
		}
	}
	t.laps = append(t.laps, lap{stage: stage, took: took})
}

// ForOthers runs FN, the queue's work for other prompts, timed as Others. The
// submission's own stage pauses while it runs: the answer once the prompt went
// or was held, the decision before.
func (t *Timer) ForOthers(fn func()) {
	if t == nil {
		fn()
		return
	}
	own := t.answer
	if own == "" {
		own = Decide
	}
	t.Lap(own)
	fn()
	t.Lap(Others)
}

// Drop stops timing the submission, so nothing of it is recorded: the shim did
// not take its prompt, so its stages are those of a failure, and a hold it
// falls back to answers a wait no other held prompt has.
func (t *Timer) Drop() {
	if t != nil {
		t.dropped = true
	}
}

// Answered ends the submission's last stage and records every lap.
//
// ONLY A PROMPT THAT WENT OR WAS HELD IS RECORDED: one the shim took, or whose
// card was drawn. Anything else the same call answers (a command, a context
// cut, a prompt to a subagent, a prompt joining the running turn) went another
// way, and its laps would mix into stages it never had.
func (t *Timer) Answered() {
	if t == nil || t.dropped || t.answer == "" {
		return
	}
	t.Lap(t.answer)
	for _, l := range t.laps {
		t.recorder.ObservePromptStage(l.stage, l.took)
	}
}
