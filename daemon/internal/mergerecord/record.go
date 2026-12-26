// Package mergerecord is THE ONE RECORD OF A MERGE (owner ruling, 2026-12-26):
// each merge, or batch of merges, has one append-only history of events, and
// every status any surface draws is Project of that history.
//
// A MERGE IS IN EXACTLY ONE STEP AT EVERY INSTANT, by construction: a step
// event both begins its step and ends the one before it, at its one instant.
// The package holds no clock and no storage: Append decides what an observed
// change adds to a history, and Project draws a history.
package mergerecord

import "fmt"

// Step is a step a merge stands in: one subtab of the bubble.
type Step string

// The steps, in the order a merge usually takes them.
const (
	StepWaiting            Step = "waiting"
	StepFinishing          Step = "finishing"
	StepPreDeploy          Step = "pre_deploy"
	StepRebasing           Step = "rebasing"
	StepResolvingConflicts Step = "resolving_conflicts"
	StepTestRun            Step = "test_run"
	StepFixing             Step = "fixing"
	StepCommitting         Step = "committing"
	StepDeploying          Step = "deploying"
	StepPostDeploy         Step = "post_deploy"
	StepGithubQueue        Step = "github_queue"
)

// Tab is a top tab of the bubble.
type Tab string

// The four top tabs.
const (
	TabWaiting  Tab = "waiting"
	TabUpdating Tab = "updating"
	TabTesting  Tab = "testing"
	TabLanding  Tab = "landing"
)

// stepSpec is everything about a step's kind: its tab, its subtab label and
// the word every surface draws while it is current. THIS TABLE IS THE ONLY
// WORDING OF A MERGE STEP.
type stepSpec struct {
	tab   Tab
	label string
	word  string
}

var steps = map[Step]stepSpec{
	StepWaiting:            {TabWaiting, "waiting", "waiting"},
	StepFinishing:          {TabWaiting, "finishing", "finishing"},
	StepGithubQueue:        {TabWaiting, "GitHub queue", "waiting"},
	StepPreDeploy:          {TabUpdating, "pre-deploy", "pre-deploy"},
	StepRebasing:           {TabUpdating, "rebasing", "rebasing"},
	StepResolvingConflicts: {TabUpdating, "resolving conflicts", "resolving conflicts"},
	StepTestRun:            {TabTesting, "running", "testing"},
	StepFixing:             {TabTesting, "fixing", "fixing tests"},
	StepCommitting:         {TabLanding, "committing", "committing"},
	StepDeploying:          {TabLanding, "deploying", "deploying"},
	StepPostDeploy:         {TabLanding, "post-deploy", "deploying"},
}

var tabWords = map[Tab]string{
	TabWaiting:  "waiting",
	TabUpdating: "updating",
	TabTesting:  "testing",
	TabLanding:  "landing",
}

// specOf is STEP's row of the table. A step outside it is a bug, and panics.
func specOf(step Step) stepSpec {
	spec, ok := steps[step]
	if !ok {
		panic(fmt.Sprintf("mergerecord: no merge step %q", step))
	}
	return spec
}

// Result is how a merge ended.
type Result string

// The ways a merge ends.
const (
	ResultMerged    Result = "merged"
	ResultFailed    Result = "failed"
	ResultAbandoned Result = "abandoned"
)

// Outcome is how the current step came out, said before the record leaves it.
type Outcome string

// The outcomes.
const (
	OutcomePassed Outcome = "passed"
	OutcomeFailed Outcome = "failed"
)

// Member is one merge of a record.
type Member struct {
	Workspace string `json:"workspace"`
	Dir       string `json:"dir"`
	Name      string `json:"name"`
	// QueuedMS is when the merge joined its queue.
	QueuedMS int64 `json:"queued_ms"`
}

// Event is one append to a history. Exactly one of Member, Mediator, Step,
// Outcome, Held and End is set.
type Event struct {
	// Seq numbers the events of one record from one, with no gaps: the last is
	// the record's revision.
	Seq uint64 `json:"seq"`
	AtMS int64 `json:"at_ms"`

	// Member joins a merge to the record.
	Member *Member `json:"member,omitempty"`
	// Mediator names a batch's mediator, which is no member.
	Mediator *Member `json:"mediator,omitempty"`
	// Step begins a step, ending the one before it. Owner is the workspace
	// the step is one's alone, empty when it covers the whole record.
	Step  Step   `json:"step,omitempty"`
	Owner string `json:"owner,omitempty"`
	// Outcome is how the current step came out.
	Outcome Outcome `json:"outcome,omitempty"`
	// Held holds or releases the merge.
	Held *bool `json:"held,omitempty"`
	// End ends the merge.
	End Result `json:"end,omitempty"`
	// Partial marks the first step event of a record that did not see its
	// merge from its start.
	Partial bool `json:"partial,omitempty"`
}

// History is a record's events in order.
type History []Event

// state is what a history stands at, folded from its events.
type state struct {
	members []Member
	mediator *Member
	current Step
	owner   string
	outcome Outcome
	held    bool
	ended   Result
	lastAt  int64
}

func (h History) state() state {
	var s state
	for _, e := range h {
		switch {
		case e.Member != nil:
			s.members = append(s.members, *e.Member)
		case e.Mediator != nil:
			s.mediator = e.Mediator
		case e.Step != "":
			s.current, s.owner, s.outcome = e.Step, e.Owner, ""
			s.lastAt = e.AtMS
		case e.Outcome != "":
			s.outcome = e.Outcome
		case e.Held != nil:
			s.held = *e.Held
		case e.End != "":
			s.ended = e.End
			s.lastAt = e.AtMS
		}
	}
	return s
}

// Ended reports whether the merge is over: nothing more is appended.
func (h History) Ended() bool { return h.state().ended != "" }

// Members is the record's merges, in the order they joined it.
func (h History) Members() []Member { return h.state().members }

// Has reports whether WORKSPACE's merge is in the record.
func (h History) Has(workspace string) bool {
	for _, m := range h.state().members {
		if m.Workspace == workspace {
			return true
		}
	}
	return false
}

// Current is the step the merge stands in, empty before its first.
func (h History) Current() Step { return h.state().current }

// Revision is the number of the record's last write.
func (h History) Revision() uint64 {
	if len(h) == 0 {
		return 0
	}
	return h[len(h)-1].Seq
}

// next is the event that follows h at AT. An instant never goes back: a step
// begins no earlier than the one it ends.
func (h History) next(at int64) Event {
	s := h.state()
	if at < s.lastAt {
		at = s.lastAt
	}
	return Event{Seq: h.Revision() + 1, AtMS: at}
}

// Join is the event joining M, false when M is in the record or it has ended.
func (h History) Join(m Member, at int64) (Event, bool) {
	if h.Ended() || h.Has(m.Workspace) {
		return Event{}, false
	}
	e := h.next(at)
	e.Member = &m
	return e, true
}

// Mediator is the batch's mediator, nil for a single merge.
func (h History) Mediator() *Member { return h.state().mediator }

// Mediate is the event naming M the batch's mediator, false when the record
// names one or has ended.
func (h History) Mediate(m Member, at int64) (Event, bool) {
	if h.Ended() || h.Mediator() != nil {
		return Event{}, false
	}
	e := h.next(at)
	e.Mediator = &m
	return e, true
}

// Enter is the event beginning STEP (OWNER's alone when set) at AT, false when
// the record stands in it already or has ended.
func (h History) Enter(step Step, owner string, at int64) (Event, bool) {
	specOf(step)
	s := h.state()
	if s.ended != "" || (s.current == step && s.owner == owner) {
		return Event{}, false
	}
	e := h.next(at)
	e.Step, e.Owner = step, owner
	return e, true
}

// Came is the event saying how the current step came out, false when it stands
// no step, says so already, or has ended.
func (h History) Came(outcome Outcome, at int64) (Event, bool) {
	s := h.state()
	if s.ended != "" || s.current == "" || s.outcome == outcome {
		return Event{}, false
	}
	e := h.next(at)
	e.Outcome = outcome
	return e, true
}

// Hold is the event holding or releasing the merge, false when it stands so
// already or has ended.
func (h History) Hold(held bool, at int64) (Event, bool) {
	s := h.state()
	if s.ended != "" || s.held == held {
		return Event{}, false
	}
	e := h.next(at)
	e.Held = &held
	return e, true
}

// End is the event ending the merge with RESULT, false when it has ended or
// never stood in a step.
func (h History) End(result Result, at int64) (Event, bool) {
	s := h.state()
	if s.ended != "" || s.current == "" {
		return Event{}, false
	}
	e := h.next(at)
	e.End = result
	return e, true
}
