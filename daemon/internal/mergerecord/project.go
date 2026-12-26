package mergerecord

import (
	"fmt"
	"strconv"

	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
)

// Project draws the record ID's history H: THE ONE PROJECTION every surface
// reads. It is a pure function of the history, and answers nil for a history
// that stands in no step yet, which there is nothing to draw of.
func Project(id string, h History) *frontendv1.MergeRecord {
	s := h.state()
	if s.current == "" {
		return nil
	}
	record := &frontendv1.MergeRecord{
		Merge:    &frontendv1.MergeRef{Id: id},
		Revision: h.Revision(),
	}
	for _, m := range s.members {
		record.Members = append(record.Members, &frontendv1.MergeMember{Workspace: workspaceOf(m)})
		if record.QueuedAtMs == 0 || m.QueuedMS < record.QueuedAtMs {
			record.QueuedAtMs = m.QueuedMS
		}
	}

	if s.mediator != nil {
		record.Mediator = workspaceOf(*s.mediator)
	}

	spans := spansOf(h)
	for _, span := range spans {
		spec := specOf(span.step)
		step := &frontendv1.MergeStep{
			Id:    stepID(id, span.seq),
			Word:  &frontendv1.MergeWord{Text: spec.word},
			Label: &frontendv1.MergeWord{Text: spec.label},
			Span:  span.draw(),
		}
		setStepKind(step, span.step)
		if span.owner != "" && len(s.members) > 1 {
			step.Workspace = workspaceOf(memberOf(s.members, span.owner))
		}
		var tab *frontendv1.MergeTab
		if n := len(record.Tabs); n > 0 && tabOf(record.Tabs[n-1]) == spec.tab {
			tab = record.Tabs[n-1]
		} else {
			tab = &frontendv1.MergeTab{Id: step.Id, Word: &frontendv1.MergeWord{Text: tabWords[spec.tab]}}
			setTabKind(tab, spec.tab)
			record.Tabs = append(record.Tabs, tab)
		}
		tab.Steps = append(tab.Steps, step)
	}
	first := 0
	for _, tab := range record.Tabs {
		own := spans[first : first+len(tab.Steps)]
		first += len(tab.Steps)
		tab.Span = tabSpan(own)
	}
	if record.QueuedAtMs == 0 {
		record.QueuedAtMs = spans[0].startedMS
	}
	// THE TOTAL COUNTS FROM WHEN THE MERGE JOINED ITS QUEUE, and the tabs sum
	// to it, so the first tab and subtab count from there too. A record that
	// did not see the merge from its start says so instead.
	if partialFrom, partial := partialOf(h); partial {
		record.HistoryMissing = &frontendv1.MergeHistoryMissing{RecordedFromMs: partialFrom}
		record.QueuedAtMs = spans[0].startedMS
	} else if record.QueuedAtMs < spans[0].startedMS {
		record.Tabs[0].Span.StartedAtMs = record.QueuedAtMs
		record.Tabs[0].Steps[0].Span.StartedAtMs = record.QueuedAtMs
	}

	current := specOf(s.current)
	switch s.ended {
	case "":
		live := &frontendv1.MergeStandingLive{}
		if s.held {
			live.Paused = &frontendv1.MergePaused{}
		}
		record.Standing = &frontendv1.MergeRecord_Live{Live: live}
		record.Word = &frontendv1.MergeWord{Text: current.word}
	case ResultMerged:
		record.Standing = &frontendv1.MergeRecord_Merged{Merged: &frontendv1.MergeStandingMerged{EndedAtMs: s.lastAt}}
		record.Word = &frontendv1.MergeWord{Text: "merged"}
	case ResultFailed:
		record.Standing = &frontendv1.MergeRecord_Failed{Failed: &frontendv1.MergeStandingFailed{EndedAtMs: s.lastAt}}
		record.Word = &frontendv1.MergeWord{Text: "merge failed"}
	case ResultAbandoned:
		record.Standing = &frontendv1.MergeRecord_Abandoned{Abandoned: &frontendv1.MergeStandingAbandoned{EndedAtMs: s.lastAt}}
		record.Word = &frontendv1.MergeWord{Text: "abandoned"}
	default:
		panic(fmt.Sprintf("mergerecord: a merge ended %q", s.ended))
	}
	return record
}

// span is one step the history stood in, with its instants.
type span struct {
	seq       uint64
	step      Step
	owner     string
	startedMS int64
	// endedMS is zero while the step is the current one of a live merge.
	endedMS int64
	failed  bool
}

func spansOf(h History) []span {
	var out []span
	var outcome Outcome
	closeLast := func(at int64, failed bool) {
		if n := len(out); n > 0 && out[n-1].endedMS == 0 {
			out[n-1].endedMS = at
			out[n-1].failed = failed || outcome == OutcomeFailed
		}
		outcome = ""
	}
	for _, e := range h {
		switch {
		case e.Step != "":
			closeLast(e.AtMS, false)
			out = append(out, span{seq: e.Seq, step: e.Step, owner: e.Owner, startedMS: e.AtMS})
		case e.Outcome != "":
			outcome = e.Outcome
		case e.End != "":
			closeLast(e.AtMS, e.End == ResultFailed)
		}
	}
	return out
}

func partialOf(h History) (int64, bool) {
	for _, e := range h {
		if e.Step != "" {
			return e.AtMS, e.Partial
		}
	}
	return 0, false
}

func (s span) draw() *frontendv1.MergeSpan {
	out := &frontendv1.MergeSpan{StartedAtMs: s.startedMS}
	switch {
	case s.endedMS == 0:
		out.State = &frontendv1.MergeSpan_Live{Live: &frontendv1.MergeSpanLive{}}
	case s.failed:
		out.State = &frontendv1.MergeSpan_Failed{Failed: &frontendv1.MergeSpanFailed{EndedAtMs: s.endedMS}}
	default:
		out.State = &frontendv1.MergeSpan_Passed{Passed: &frontendv1.MergeSpanPassed{EndedAtMs: s.endedMS}}
	}
	return out
}

// tabSpan is a tab's span over its STEPS: live while the last is, else settled
// by the last test run of a tab that ran tests, else by its last step.
func tabSpan(steps []span) *frontendv1.MergeSpan {
	last := steps[len(steps)-1]
	mark := last
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].step == StepTestRun {
			mark = steps[i]
			break
		}
	}
	return span{startedMS: steps[0].startedMS, endedMS: last.endedMS, failed: mark.failed}.draw()
}

func stepID(record string, seq uint64) string { return record + "/" + strconv.FormatUint(seq, 10) }

func workspaceOf(m Member) *frontendv1.MergeWorkspace {
	return &frontendv1.MergeWorkspace{Ref: &workspacev1.WorkspaceRef{Id: m.Workspace, Dir: m.Dir}, Name: m.Name}
}

func memberOf(members []Member, workspace string) Member {
	for _, m := range members {
		if m.Workspace == workspace {
			return m
		}
	}
	panic(fmt.Sprintf("mergerecord: a step is owned by %s, which is no member of its record", workspace))
}

func tabOf(t *frontendv1.MergeTab) Tab {
	switch t.GetKind().(type) {
	case *frontendv1.MergeTab_Waiting:
		return TabWaiting
	case *frontendv1.MergeTab_Updating:
		return TabUpdating
	case *frontendv1.MergeTab_Testing:
		return TabTesting
	case *frontendv1.MergeTab_Landing:
		return TabLanding
	}
	panic("mergerecord: a tab names no kind")
}

func setTabKind(t *frontendv1.MergeTab, tab Tab) {
	switch tab {
	case TabWaiting:
		t.Kind = &frontendv1.MergeTab_Waiting{Waiting: &frontendv1.MergeTabWaiting{}}
	case TabUpdating:
		t.Kind = &frontendv1.MergeTab_Updating{Updating: &frontendv1.MergeTabUpdating{}}
	case TabTesting:
		t.Kind = &frontendv1.MergeTab_Testing{Testing: &frontendv1.MergeTabTesting{}}
	case TabLanding:
		t.Kind = &frontendv1.MergeTab_Landing{Landing: &frontendv1.MergeTabLanding{}}
	default:
		panic(fmt.Sprintf("mergerecord: no tab %q", tab))
	}
}

func setStepKind(s *frontendv1.MergeStep, step Step) {
	switch step {
	case StepWaiting:
		s.Kind = &frontendv1.MergeStep_Waiting{Waiting: &frontendv1.MergeStepWaiting{}}
	case StepFinishing:
		s.Kind = &frontendv1.MergeStep_Finishing{Finishing: &frontendv1.MergeStepFinishing{}}
	case StepGithubQueue:
		s.Kind = &frontendv1.MergeStep_GithubQueue{GithubQueue: &frontendv1.MergeStepGithubQueue{}}
	case StepPreDeploy:
		s.Kind = &frontendv1.MergeStep_PreDeploy{PreDeploy: &frontendv1.MergeStepPreDeploy{}}
	case StepRebasing:
		s.Kind = &frontendv1.MergeStep_Rebasing{Rebasing: &frontendv1.MergeStepRebasing{}}
	case StepResolvingConflicts:
		s.Kind = &frontendv1.MergeStep_ResolvingConflicts{ResolvingConflicts: &frontendv1.MergeStepResolvingConflicts{}}
	case StepTestRun:
		s.Kind = &frontendv1.MergeStep_TestRun{TestRun: &frontendv1.MergeStepTestRun{}}
	case StepFixing:
		s.Kind = &frontendv1.MergeStep_Fixing{Fixing: &frontendv1.MergeStepFixing{}}
	case StepCommitting:
		s.Kind = &frontendv1.MergeStep_Committing{Committing: &frontendv1.MergeStepCommitting{}}
	case StepDeploying:
		s.Kind = &frontendv1.MergeStep_Deploying{Deploying: &frontendv1.MergeStepDeploying{}}
	case StepPostDeploy:
		s.Kind = &frontendv1.MergeStep_PostDeploy{PostDeploy: &frontendv1.MergeStepPostDeploy{}}
	default:
		panic(fmt.Sprintf("mergerecord: no merge step %q", step))
	}
}
