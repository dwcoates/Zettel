package leadlanding

import (
	"fmt"

	frontendv1 "zettel/proto/frontend/v1"
)

// THE BUBBLE IS RESOLVED HERE, AND ONLY HERE: its badge and its state are read
// off its tabs and off how its landing stands, so the client derives nothing.

// The head's labels.
const (
	labelLanding   = "landing"
	labelReloading = "hot-reloading"
)

// The head's badge words.
const (
	wordTesting   = "testing"
	wordFixing    = "fixing"
	wordLanding   = "landing"
	wordLanded    = "landed"
	wordPassed    = "passed"
	wordReloading = "reloading"
	wordReloaded  = "reloaded"
	wordFailed    = "failed"
)

// The accounts of a landing that was given up where no gate says why.
const (
	summaryCutGate = "the landing was given up while its gate ran"
	summaryGivenUp = "the landing was given up after its gate passed"
	// summaryRetiredGate is the account of a gate attempt an earlier build
	// left running in a bubble of its own: the attempt that runs it again is
	// drawn in its landing's bubble.
	summaryRetiredGate = "this run ended unseen; its landing is drawn in a bubble of its own"
)

// Standing is how a landing stands beside its tabs.
type Standing int

// The standings.
const (
	// UnderWay: the lead is still at it (testing, fixing or landing).
	UnderWay Standing = iota + 1
	// Deployed: it landed, and the deploy that carries it took it on.
	Deployed
	// GivenUp: it ended without landing.
	GivenUp
)

// resolved is a bubble's badge word and its state.
type resolved struct {
	word  string
	state any
}

// newest answers LANDING's last tab. A landing with no tab is a caller's bug.
func newest(l *frontendv1.FeedLanding) *frontendv1.FeedLandingTab {
	tabs := l.GetTabs()
	if len(tabs) == 0 {
		panic("leadlanding: a landing has a tab from its first draw")
	}
	return tabs[len(tabs)-1]
}

// resolve sets L's badge and state from its tabs and STANDING. A landing whose
// deploy is reloading stands as its reload does, whatever STANDING says: the
// lead's part is over.
func resolve(l *frontendv1.FeedLanding, startedMS int64, standing Standing) {
	var r resolved
	switch phase := newest(l).GetPhase().(type) {
	case *frontendv1.FeedLandingTab_Testing:
		r = resolveGate(phase.Testing, startedMS, standing)
	case *frontendv1.FeedLandingTab_Reloading:
		r = resolveReload(phase.Reloading, startedMS)
	default:
		panic(fmt.Sprintf("leadlanding: a tab carries no phase (%T)", phase))
	}
	l.Head.Badge = &frontendv1.FeedLandingBadge{Text: r.word}
	switch st := r.state.(type) {
	case *frontendv1.FeedMergeTabLive:
		l.State = &frontendv1.FeedLanding_Live{Live: st}
	case *frontendv1.FeedMergeTabSettled:
		l.State = &frontendv1.FeedLanding_Settled{Settled: st}
	default:
		panic(fmt.Sprintf("leadlanding: a bubble stands as %T, which is no state", st))
	}
}

// resolveGate is a landing whose newest tab is gate attempt GATE.
func resolveGate(gate *frontendv1.FeedFixGate, startedMS int64, standing Standing) resolved {
	settled := gate.GetSettled()
	switch {
	case settled == nil && standing == UnderWay:
		return resolved{wordTesting, live(startedMS)}
	case settled == nil:
		// closeGate settles a cut attempt before its landing is resolved.
		panic("leadlanding: a landing ended with its gate still running")
	case standing == UnderWay && settled.GetFailed() != nil:
		return resolved{wordFixing, live(startedMS)}
	case standing == UnderWay:
		return resolved{wordLanding, live(startedMS)}
	case standing == Deployed:
		return resolved{wordLanded, succeeded(startedMS, settled.GetEndedAtMs())}
	case settled.GetFailed() != nil:
		return resolved{wordFailed, failed(startedMS, settled.GetEndedAtMs(), settled.GetFailed().GetSummary())}
	default:
		return resolved{wordFailed, failed(startedMS, settled.GetEndedAtMs(), summaryGivenUp)}
	}
}

// resolveReload is a landing whose newest tab is hot reload RELOAD.
func resolveReload(reload *frontendv1.FeedHotReload, startedMS int64) resolved {
	settled := reload.GetSettled()
	switch {
	case settled == nil:
		return resolved{wordReloading, live(startedMS)}
	case settled.GetFailed() != nil:
		return resolved{wordFailed, failed(startedMS, settled.GetEndedAtMs(), settled.GetFailed().GetSummary())}
	default:
		return resolved{wordReloaded, succeeded(startedMS, settled.GetEndedAtMs())}
	}
}

func live(startedMS int64) *frontendv1.FeedMergeTabLive {
	return &frontendv1.FeedMergeTabLive{StartedAtMs: startedMS}
}

func succeeded(startedMS, endedMS int64) *frontendv1.FeedMergeTabSettled {
	return &frontendv1.FeedMergeTabSettled{StartedAtMs: startedMS, EndedAtMs: endedMS,
		Outcome: &frontendv1.FeedMergeTabSettled_Succeeded{Succeeded: &frontendv1.FeedMergeTabSucceeded{}}}
}

func failed(startedMS, endedMS int64, summary string) *frontendv1.FeedMergeTabSettled {
	return &frontendv1.FeedMergeTabSettled{StartedAtMs: startedMS, EndedAtMs: endedMS,
		Outcome: &frontendv1.FeedMergeTabSettled_Failed{Failed: &frontendv1.FeedMergeTabFailed{Summary: summary}}}
}

// closeGate answers GATE as it is, or settled failed at ENDEDMS with SUMMARY
// when it still runs: a gate whose landing ended judges nothing any more.
func closeGate(gate *frontendv1.FeedFixGate, endedMS int64, summary string) *frontendv1.FeedFixGate {
	if gate.GetSettled() != nil {
		return gate
	}
	return &frontendv1.FeedFixGate{Head: gate.GetHead(), Output: gate.GetOutput(),
		State: &frontendv1.FeedFixGate_Settled{Settled: failed(gate.GetLive().GetStartedAtMs(), endedMS, summary)}}
}

// testingTab is gate attempt GATE as its tab, one per attempt.
func testingTab(gate *frontendv1.FeedFixGate) *frontendv1.FeedLandingTab {
	return &frontendv1.FeedLandingTab{
		Id:    &frontendv1.FeedLandingTabId{Value: fmt.Sprintf("testing-%d", gate.GetHead().GetAttempt())},
		Phase: &frontendv1.FeedLandingTab_Testing{Testing: gate},
	}
}

// reloadingTab is the hot reload RELOAD of the deploy that began at DEPLOYMS as
// its tab, one per deploy.
func reloadingTab(deployMS int64, reload *frontendv1.FeedHotReload) *frontendv1.FeedLandingTab {
	return &frontendv1.FeedLandingTab{
		Id:    &frontendv1.FeedLandingTabId{Value: fmt.Sprintf("reloading-%d", deployMS)},
		Phase: &frontendv1.FeedLandingTab_Reloading{Reloading: reload},
	}
}

// OfRetiredGate is a gate attempt stored as a bubble of its own, as a landing
// of that one tab. It is settled: nothing draws that bubble again.
func OfRetiredGate(gate *frontendv1.FeedFixGate) *frontendv1.FeedLanding {
	started := gate.GetLive().GetStartedAtMs()
	if settled := gate.GetSettled(); settled != nil {
		started = settled.GetStartedAtMs()
	}
	gate = closeGate(gate, started, summaryRetiredGate)
	l := &frontendv1.FeedLanding{Head: headOf(gate.GetHead().GetLabel().GetText()), Tabs: []*frontendv1.FeedLandingTab{testingTab(gate)}}
	settled := gate.GetSettled()
	word := wordPassed
	if settled.GetFailed() != nil {
		word = wordFailed
	}
	l.Head.Badge = &frontendv1.FeedLandingBadge{Text: word}
	l.State = &frontendv1.FeedLanding_Settled{Settled: settled}
	return l
}

// OfRetiredReload is a hot reload stored as a bubble of its own, as the
// landing of that one tab a deploy carrying no landing draws.
func OfRetiredReload(reload *frontendv1.FeedHotReload) *frontendv1.FeedLanding {
	started := reload.GetLive().GetStartedAtMs()
	if settled := reload.GetSettled(); settled != nil {
		started = settled.GetStartedAtMs()
	}
	l := &frontendv1.FeedLanding{Head: headOf(labelReloading), Tabs: []*frontendv1.FeedLandingTab{reloadingTab(started, reload)}}
	resolve(l, started, Deployed)
	return l
}

// headOf is a head labeled TEXT, its badge not yet resolved.
func headOf(text string) *frontendv1.FeedLandingHead {
	return &frontendv1.FeedLandingHead{Label: &frontendv1.FeedLandingLabel{Text: text}}
}
