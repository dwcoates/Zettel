package leadlanding

import (
	"testing"

	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"
)

// reloadFailed is a hot reload that failed.
func reloadFailed() *frontendv1.FeedHotReload {
	return &frontendv1.FeedHotReload{State: &frontendv1.FeedHotReload_Settled{Settled: failed(6_000, 7_000, "the build failed")}}
}

func TestResolveReadsTheBadgeAndTheStateOffTheNewestTab(t *testing.T) {
	tests := []struct {
		name     string
		tab      *frontendv1.FeedLandingTab
		standing Standing
		badge    string
		live     bool
		summary  string
	}{
		{name: "a gate running", tab: testingTab(liveGate(1)), standing: UnderWay, badge: "testing", live: true},
		{name: "a gate failed, the lead fixing", tab: testingTab(failedGate(1)), standing: UnderWay, badge: "fixing", live: true},
		{name: "a gate passed, the lead landing", tab: testingTab(passedGate(1)), standing: UnderWay, badge: "landing", live: true},
		{name: "landed", tab: testingTab(passedGate(1)), standing: Deployed, badge: "landed"},
		{name: "given up at a failed gate", tab: testingTab(failedGate(1)), standing: GivenUp, badge: "failed", summary: "2 suites failed"},
		{name: "given up past its gate", tab: testingTab(passedGate(1)), standing: GivenUp, badge: "failed", summary: summaryGivenUp},
		{name: "reloading", tab: reloadingTab(6_000, reloadLive()), standing: Deployed, badge: "reloading", live: true},
		{name: "reloaded", tab: reloadingTab(6_000, reloadDone()), standing: Deployed, badge: "reloaded"},
		{name: "a reload that failed", tab: reloadingTab(6_000, reloadFailed()), standing: Deployed, badge: "failed", summary: "the build failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			l := &frontendv1.FeedLanding{Head: headOf(labelLanding), Tabs: []*frontendv1.FeedLandingTab{testingTab(failedGate(9)), tt.tab}}

			// Act
			resolve(l, 1_000, tt.standing)

			// Assert
			if l.GetHead().GetBadge().GetText() != tt.badge || (l.GetLive() != nil) != tt.live || l.GetSettled().GetFailed().GetSummary() != tt.summary {
				t.Fatalf("resolved %v, want %s live %v %q", l, tt.badge, tt.live, tt.summary)
			}
			if started := l.GetLive().GetStartedAtMs() + l.GetSettled().GetStartedAtMs(); started != 1_000 {
				t.Fatalf("started %d, want the landing's start", started)
			}
		})
	}
}

func TestResolvePanicsOnAnImpossibleLanding(t *testing.T) {
	tests := []struct {
		name     string
		tabs     []*frontendv1.FeedLandingTab
		standing Standing
	}{
		{"no tab", nil, UnderWay},
		{"a tab with no phase", []*frontendv1.FeedLandingTab{{}}, UnderWay},
		{"ended with its gate running", []*frontendv1.FeedLandingTab{testingTab(liveGate(1))}, Deployed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("the landing resolved")
				}
			}()

			// Act
			resolve(&frontendv1.FeedLanding{Head: headOf(labelLanding), Tabs: tt.tabs}, 1_000, tt.standing)
		})
	}
}

func TestCloseGateLeavesASettledGateAlone(t *testing.T) {
	// Arrange
	gate := passedGate(1)

	// Act
	got := closeGate(gate, 9_000, "cut")

	// Assert
	if !proto.Equal(got, gate) {
		t.Fatalf("closed %v, want it as it settled", got)
	}
}

func TestOfRetiredGateIsASettledLandingOfThatTab(t *testing.T) {
	tests := []struct {
		name    string
		gate    *frontendv1.FeedFixGate
		badge   string
		summary string
	}{
		{"one that passed", passedGate(2), "passed", ""},
		{"one that failed", failedGate(2), "failed", "2 suites failed"},
		{"one left running", liveGate(2), "failed", summaryRetiredGate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			l := OfRetiredGate(tt.gate)

			// Assert
			if l.GetSettled() == nil || l.GetSettled().GetStartedAtMs() != 2_000 || l.GetSettled().GetFailed().GetSummary() != tt.summary || l.GetHead().GetBadge().GetText() != tt.badge {
				t.Fatalf("landing %v, want it settled %s %q", l, tt.badge, tt.summary)
			}
			if tabIDs(l) != "testing-2" || l.GetTabs()[0].GetTesting().GetSettled() == nil {
				t.Fatalf("tabs %v, want the attempt's alone, settled", l.GetTabs())
			}
		})
	}
}

func TestOfRetiredReloadIsTheBubbleItsDeployGoesOnDrawing(t *testing.T) {
	tests := []struct {
		name   string
		reload *frontendv1.FeedHotReload
	}{
		{"one under way", reloadLive()},
		{"one settled", reloadDone()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b, feed := newBook(t)
			b.Reloading(lead, 0, 6_000, tt.reload)
			_, want := feed.last(t)

			// Act
			got := OfRetiredReload(tt.reload)

			// Assert
			if !proto.Equal(got, want) {
				t.Fatalf("landing %v, want what the deploy draws %v", got, want)
			}
		})
	}
}
