package mergerecord

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"testing"

	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
)

// spanEnd is a settled span's end and whether it failed, or false while live.
func spanEnd(s *frontendv1.MergeSpan) (end int64, failed, ended bool) {
	switch state := s.GetState().(type) {
	case *frontendv1.MergeSpan_Passed:
		return state.Passed.GetEndedAtMs(), false, true
	case *frontendv1.MergeSpan_Failed:
		return state.Failed.GetEndedAtMs(), true, true
	case *frontendv1.MergeSpan_Live:
		return 0, false, false
	}
	panic("a span with no state")
}

func tabWordsOf(r *frontendv1.MergeRecord) []string {
	var out []string
	for _, tab := range r.GetTabs() {
		out = append(out, tab.GetWord().GetText())
	}
	return out
}

func TestAHistoryThatStandsInNoStepDrawsNothing(t *testing.T) {
	// Act
	got := Project("m", joined(t))

	// Assert
	if got != nil {
		t.Fatalf("drew %v", got)
	}
}

func TestTheWordIsTheCurrentStepsMostSpecific(t *testing.T) {
	words := map[Step]string{
		StepWaiting: "waiting", StepFinishing: "finishing", StepGithubQueue: "waiting",
		StepPreDeploy: "pre-deploy", StepRebasing: "rebasing", StepResolvingConflicts: "resolving conflicts",
		StepTestRun: "testing", StepFixing: "fixing tests",
		StepCommitting: "committing", StepDeploying: "deploying", StepPostDeploy: "deploying",
	}
	for step := range steps {
		t.Run(string(step), func(t *testing.T) {
			// Act
			got := Project("m", joined(t, step)).GetWord().GetText()

			// Assert
			if got != words[step] {
				t.Fatalf("word %q, want %q", got, words[step])
			}
		})
	}
}

func TestGoingBackOpensANewTabToTheRight(t *testing.T) {
	// Arrange
	h := joined(t, StepWaiting, StepRebasing, StepTestRun, StepFixing, StepWaiting, StepRebasing)

	// Act
	got := tabWordsOf(Project("m", h))

	// Assert
	want := "[waiting updating testing waiting updating]"
	if fmt.Sprint(got) != want {
		t.Fatalf("tabs %v, want %s", got, want)
	}
}

func TestATestingTabIsMarkedByItsLastRun(t *testing.T) {
	cases := []struct {
		name    string
		outcome Outcome
		failed  bool
	}{
		{"a failed run, then fixing", OutcomeFailed, true},
		{"a passed run", OutcomePassed, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Arrange
			h := joined(t, StepTestRun)
			e, ok := h.Came(c.outcome, 1500)
			h = appended(t, h, e, ok)
			e, ok = h.Enter(StepFixing, "", 2000)
			h = appended(t, h, e, ok)
			e, ok = h.Enter(StepCommitting, "", 3000)
			h = appended(t, h, e, ok)

			// Act
			_, failed, ended := spanEnd(Project("m", h).GetTabs()[0].GetSpan())

			// Assert
			if !ended || failed != c.failed {
				t.Fatalf("ended %t failed %t, want failed %t", ended, failed, c.failed)
			}
		})
	}
}

func TestAHeldMergeKeepsItsWordPaused(t *testing.T) {
	// Arrange
	h := joined(t, StepTestRun)
	e, ok := h.Hold(true, 1500)
	h = appended(t, h, e, ok)

	// Act
	got := Project("m", h)

	// Assert
	if got.GetWord().GetText() != "testing" || got.GetLive().GetPaused() == nil {
		t.Fatalf("got %v", got)
	}
}

func TestOnlyAStepOfOneWorkspaceOfABatchNamesIt(t *testing.T) {
	cases := []struct {
		name    string
		members []string
		owner   string
		want    string
	}{
		{"a batch's own workspace", []string{"a", "b"}, "b", "b"},
		{"a batch's shared step", []string{"a", "b"}, "", ""},
		{"a single merge", []string{"a"}, "a", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// Arrange
			var h History
			for i, name := range c.members {
				e, ok := h.Join(Member{Workspace: name, Name: name, QueuedMS: int64(1000 + i)}, 1000)
				h = appended(t, h, e, ok)
			}
			e, ok := h.Enter(StepResolvingConflicts, c.owner, 2000)
			h = appended(t, h, e, ok)

			// Act
			got := Project("m", h).GetTabs()[0].GetSteps()[0].GetWorkspace().GetName()

			// Assert
			if got != c.want {
				t.Fatalf("named %q, want %q", got, c.want)
			}
		})
	}
}

func TestARecordThatMissedTheStartSaysSo(t *testing.T) {
	// Arrange
	h := joined(t)
	e, ok := h.Enter(StepTestRun, "", 5000)
	e.Partial = true
	h = appended(t, h, e, ok)

	// Act
	got := Project("m", h)

	// Assert
	if got.GetHistoryMissing().GetRecordedFromMs() != 5000 || got.GetQueuedAtMs() != 5000 {
		t.Fatalf("got %v", got)
	}
}

func TestEveryEndSettlesTheRecord(t *testing.T) {
	cases := []struct {
		result Result
		word   string
		failed bool
	}{
		{ResultMerged, "merged", false},
		{ResultFailed, "merge failed", true},
		{ResultAbandoned, "abandoned", false},
	}
	for _, c := range cases {
		t.Run(string(c.result), func(t *testing.T) {
			// Arrange
			h := joined(t, StepCommitting)
			e, ok := h.End(c.result, 4000)
			h = appended(t, h, e, ok)

			// Act
			got := Project("m", h)

			// Assert
			end, failed, ended := spanEnd(got.GetTabs()[0].GetSpan())
			if got.GetWord().GetText() != c.word || !ended || end != 4000 || failed != c.failed || got.GetLive() != nil {
				t.Fatalf("got %v", got)
			}
		})
	}
}

// generated is a history of random changes to a batch, the clock only going
// forward, a restart between changes: the history is written out and read
// back, as the store holds it, and nothing else is kept.
func generated(t *testing.T, rng *rand.Rand) History {
	t.Helper()
	all := []Step{StepWaiting, StepFinishing, StepGithubQueue, StepPreDeploy, StepRebasing, StepResolvingConflicts, StepTestRun, StepFixing, StepCommitting, StepDeploying, StepPostDeploy}
	names := []string{"a", "b", "c"}
	var h History
	at := int64(1000)
	add := func(e Event, ok bool) {
		if ok {
			h = append(h, e)
		}
	}
	add(h.Join(Member{Workspace: "a", Name: "a", QueuedMS: at}, at))
	add(h.Enter(StepWaiting, "", at))
	for range 40 {
		at += rng.Int64N(5000)
		name := names[rng.IntN(len(names))]
		switch rng.IntN(8) {
		case 0:
			add(h.Join(Member{Workspace: name, Name: name, QueuedMS: at}, at))
		case 1:
			add(h.Hold(rng.IntN(2) == 0, at))
		case 2:
			add(h.Came([]Outcome{OutcomePassed, OutcomeFailed}[rng.IntN(2)], at))
		case 3:
			// A RESTART: the daemon that serves next reads the history back.
			stored, err := json.Marshal(h)
			if err != nil {
				t.Fatal(err)
			}
			h = nil
			if err := json.Unmarshal(stored, &h); err != nil {
				t.Fatal(err)
			}
		case 4:
			if rng.IntN(10) == 0 {
				add(h.End([]Result{ResultMerged, ResultFailed, ResultAbandoned}[rng.IntN(3)], at))
			}
		default:
			owner := ""
			if rng.IntN(3) == 0 && h.Has(name) {
				owner = name
			}
			add(h.Enter(all[rng.IntN(len(all))], owner, at))
		}
	}
	return h
}

// checkInvariants asserts what every projected record holds.
func checkInvariants(t *testing.T, r *frontendv1.MergeRecord, h History) {
	t.Helper()
	live, spanned := 0, int64(0)
	next := r.GetQueuedAtMs()
	var lastTab string
	lastEnd := int64(0)
	for i, tab := range r.GetTabs() {
		word := tab.GetWord().GetText()
		if word == lastTab {
			t.Fatalf("tab %q stands twice in a row: %v", word, r)
		}
		lastTab = word
		if tab.GetSpan().GetStartedAtMs() != next {
			t.Fatalf("tab %d starts at %d, want %d: %v", i, tab.GetSpan().GetStartedAtMs(), next, r)
		}
		for j, step := range tab.GetSteps() {
			if step.GetSpan().GetStartedAtMs() != next {
				t.Fatalf("step %d of tab %d starts at %d, want %d: %v", j, i, step.GetSpan().GetStartedAtMs(), next, r)
			}
			end, _, ended := spanEnd(step.GetSpan())
			if !ended {
				live++
				if i != len(r.GetTabs())-1 || j != len(tab.GetSteps())-1 {
					t.Fatalf("a step other than the last is live: %v", r)
				}
				continue
			}
			spanned += end - step.GetSpan().GetStartedAtMs()
			next, lastEnd = end, end
		}
		tabEnd, _, tabEnded := spanEnd(tab.GetSpan())
		stepEnd, _, stepEnded := spanEnd(tab.GetSteps()[len(tab.GetSteps())-1].GetSpan())
		if tabEnded != stepEnded || tabEnd != stepEnd {
			t.Fatalf("tab %d does not end with its last subtab: %v", i, r)
		}
	}
	if want := map[bool]int{true: 0, false: 1}[h.Ended()]; live != want {
		t.Fatalf("%d steps live, want %d: %v", live, want, r)
	}
	if h.Ended() {
		if spanned != lastEnd-r.GetQueuedAtMs() {
			t.Fatalf("the steps sum to %d of a total of %d: %v", spanned, lastEnd-r.GetQueuedAtMs(), r)
		}
		return
	}
	current := r.GetTabs()[len(r.GetTabs())-1].GetSteps()
	if r.GetWord().GetText() != current[len(current)-1].GetWord().GetText() {
		t.Fatalf("the word is not the current step's: %v", r)
	}
}

func TestGeneratedHistoriesKeepTheInvariants(t *testing.T) {
	for seed := range uint64(500) {
		// Arrange
		rng := rand.New(rand.NewPCG(seed, 1))
		h := generated(t, rng)

		// Act
		got := Project("m", h)

		// Assert
		checkInvariants(t, got, h)
		if !proto.Equal(got, Project("m", h)) {
			t.Fatalf("seed %d: two projections of one history differ", seed)
		}
		if got.GetRevision() != uint64(len(h)) {
			t.Fatalf("seed %d: revision %d of %d writes", seed, got.GetRevision(), len(h))
		}
	}
}
