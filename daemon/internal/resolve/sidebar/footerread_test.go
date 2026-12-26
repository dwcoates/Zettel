package sidebar_test

import (
	"strconv"
	"testing"
	"time"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/visibilitystate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/ladder"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/logging/clock/clocktest"
)

// The footer's statuses the cases below move between.

func submittingStatus(withinGrace bool) *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Working{Working: &frontendv1.FooterStatusWorking{
		Substatus: &frontendv1.FooterStatusWorking_Submitting{Submitting: &frontendv1.FooterSubStatusWorkingSubmitting{WithinGrace: withinGrace}},
	}}}
}

func readingStatus() *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Working{Working: &frontendv1.FooterStatusWorking{
		Substatus: &frontendv1.FooterStatusWorking_Reading{Reading: &frontendv1.FooterSubStatusWorkingReading{}},
	}}}
}

func writingStatus() *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Working{Working: &frontendv1.FooterStatusWorking{
		Substatus: &frontendv1.FooterStatusWorking_Writing{Writing: &frontendv1.FooterSubStatusWorkingWriting{}},
	}}}
}

func awaitingStatus(name string) *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Background{Background: &frontendv1.FooterStatusBackground{
		Awaiting: &frontendv1.FooterStatusBackgroundAwaiting{AwaitedName: name},
	}}}
}

func enqueuedStatus(place uint32) *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Merging{Merging: &frontendv1.FooterStatusMerging{
		Substatus: &frontendv1.FooterStatusMerging_Enqueued{Enqueued: &frontendv1.FooterSubStatusMergingEnqueued{Place: place, Waiting: 9}},
	}}}
}

func awaitingFreeStatus() *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Merging{Merging: &frontendv1.FooterStatusMerging{
		Substatus: &frontendv1.FooterStatusMerging_AwaitingFree{AwaitingFree: &frontendv1.FooterSubStatusMergingAwaitingFree{}},
	}}}
}

func testingStatus() *frontendv1.FooterStatus {
	return &frontendv1.FooterStatus{Status: &frontendv1.FooterStatus_Merging{Merging: &frontendv1.FooterStatusMerging{
		Substatus: &frontendv1.FooterStatusMerging_Testing{Testing: &frontendv1.FooterSubStatusMergingTesting{}},
	}}}
}

func idleStatus() *frontendv1.FooterStatus { return idleFooter{}.Status(theWS) }

// started is the clock of a turn begun at MS, and ended that of one that ran
// from MS to END.
func started(ms int64) *frontendv1.FooterClock { return &frontendv1.FooterClock{TurnStartedAtMs: &ms} }
func ended(ms, end int64) *frontendv1.FooterClock {
	return &frontendv1.FooterClock{TurnStartedAtMs: &ms, TurnEndedAtMs: &end}
}

func TestAFooterPublicationRendersOnlyWhenItMovesWhatTheRosterDraws(t *testing.T) {
	tests := []struct {
		name          string
		before, after footerReading
		// renders is how many rosters the publication renders.
		renders int
	}{
		{name: "the same status again", before: footerReading{status: readingStatus()}, after: footerReading{status: readingStatus()}, renders: 0},
		{name: "a waiting merge's new place in its line", before: footerReading{status: enqueuedStatus(3)}, after: footerReading{status: enqueuedStatus(2)}, renders: 0},
		{name: "a step the row draws as the step before it", before: footerReading{status: readingStatus()}, after: footerReading{status: writingStatus()}, renders: 0},
		{name: "another name of the workspace awaited", before: footerReading{status: awaitingStatus("one")}, after: footerReading{status: awaitingStatus("two")}, renders: 0},
		{name: "a frozen clock's new end", before: footerReading{clock: ended(1, 2)}, after: footerReading{clock: ended(1, 3)}, renders: 0},
		{name: "a status on another rung", before: footerReading{}, after: footerReading{status: readingStatus()}, renders: 1},
		{name: "another arm of the same rung", before: footerReading{status: readingStatus()}, after: footerReading{status: submittingStatus(false)}, renders: 1},
		{name: "the end of a vendor wait's hold", before: footerReading{status: submittingStatus(true)}, after: footerReading{status: submittingStatus(false)}, renders: 1},
		{name: "correspondence awaited", before: footerReading{}, after: footerReading{status: awaitingStatus("one")}, renders: 1},
		{name: "a merge joining its line", before: footerReading{status: awaitingFreeStatus()}, after: footerReading{status: enqueuedStatus(1)}, renders: 1},
		{name: "a session's status appearing beneath a merge", before: footerReading{status: testingStatus()}, after: footerReading{status: testingStatus(), beneath: idleStatus()}, renders: 1},
		{name: "a session's status moving beneath a merge", before: footerReading{status: testingStatus(), beneath: idleStatus()}, after: footerReading{status: testingStatus(), beneath: readingStatus()}, renders: 1},
		{name: "a merge's start", before: footerReading{status: testingStatus()}, after: footerReading{status: testingStatus(), mergeStarted: ptr(int64(5))}, renders: 1},
		{name: "a turn's start", before: footerReading{}, after: footerReading{clock: started(5)}, renders: 1},
		{name: "a turn's end", before: footerReading{clock: started(5)}, after: footerReading{clock: ended(5, 6)}, renders: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, foot := scriptedRoster(t, clocktest.NewFake(t, epoch), registry(workspace(string(theWS), "one"), workspace("w2", "two")))
			foot.state(theWS, tt.before)
			r.FooterStatusChanged(theWS)
			r.Settle()
			foot.state(theWS, tt.after)
			mark := len(r.surfaces.Records())

			// Act
			r.FooterStatusChanged(theWS)
			r.Settle()

			// Assert
			cost := costSince(t, r.surfaces.Records(), mark)
			if cost.renders != tt.renders {
				t.Fatalf("the publication rendered %d rosters, want %d", cost.renders, tt.renders)
			}
			if cost.treesBuilt != 0 {
				t.Fatalf("the publication built %d Open trees, want none: it moves no row's place", cost.treesBuilt)
			}
		})
	}
}

func TestAFooterPublicationWithNoRowToMove(t *testing.T) {
	tests := []struct {
		name string
		// ready is whether the roster holds a registry when it is told.
		ready bool
		about ids.WorkspaceID
		// recorded is whether the roster records having taken the fact.
		recorded bool
	}{
		{name: "a workspace the registry does not carry moves nothing", ready: true, about: "w-unknown", recorded: false},
		{name: "a publication before any registry is recorded as taken early", ready: false, about: theWS, recorded: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			foot, surfaces := newScriptedFooter(), dlog.NewTestSurfaces()
			r, err := sidebar.New(testColors(), surfaces, foot, sidebar.WithClock(clocktest.NewFake(t, epoch)))
			if err != nil {
				t.Fatalf("sidebar.New: %v", err)
			}
			if tt.ready {
				r.SetRegistry(registry(workspace(string(theWS), "one")))
			}
			r.Settle()
			foot.state(tt.about, footerReading{status: readingStatus()})
			mark := len(surfaces.Records())

			// Act
			r.FooterStatusChanged(tt.about)
			r.Settle()

			// Assert
			if got := costSince(t, surfaces.Records(), mark).renders; got != 0 {
				t.Fatalf("the publication rendered %d rosters, want none", got)
			}
			if got := hasRecord(surfaces.Records()[mark:], "debug", "daemon.sidebar.footer_status_changed"); got != tt.recorded {
				t.Fatalf("the publication was recorded = %v, want %v", got, tt.recorded)
			}
		})
	}
}

// TestAFactThatMovesNothingRendersOnceTheClockMovedSomething walks everything
// a roster draws that the clock moves with no fact: a fact that moves nothing
// itself renders nothing until the instant one of them falls due, and the
// roster it renders from then on draws the move.
func TestAFactThatMovesNothingRendersOnceTheClockMovedSomething(t *testing.T) {
	dayStart := time.Date(epoch.Year(), epoch.Month(), epoch.Day(), 0, 0, 0, 0, epoch.Location())
	landedToday := newQueueFixture()
	for i, ws := range landedToday.reg.Workspaces {
		if ws.ID == "w-testing" {
			landedToday.reg.Workspaces[i].MergedAt = &epoch
		}
	}
	yesterday := workspace("w-landed", "landed")
	lastSecond := dayStart.Add(-time.Second)
	yesterday.Finished, yesterday.MergedAt = true, &lastSecond
	pair := registry(workspace("a", "a"), workspace("b", "b"))
	tests := []struct {
		name string
		reg  sidebar.Registry
		// arrange brings the roster to where only the clock moves it.
		arrange func(r sidebarResolver)
		// about is the workspace the unmoving fact is told of.
		about ids.WorkspaceID
		due   time.Time
		// drawn reads what the clock moves, wanted after at DUE.
		drawn         func(t *testing.T, r sidebarResolver) string
		before, after string
	}{
		{name: "midnight ends the day a merge landed on", reg: landedToday.reg, about: "w-testing",
			arrange: func(r sidebarResolver) { queueAll(r, nil) },
			due:     dayStart.AddDate(0, 0, 1),
			drawn: func(t *testing.T, r sidebarResolver) string {
				return strconv.Itoa(int(queueSpaceOf(t, latest(t, r)).GetSpace().GetMergeQueue().GetLastMerge().GetMergesToday()))
			}, before: "1", after: "0"},
		{name: "a merge leaves the last 24 hours", reg: registry(workspace("a", "a"), yesterday), about: "a",
			arrange: func(sidebarResolver) {},
			due:     lastSecond.Add(24*time.Hour + time.Nanosecond),
			drawn: func(t *testing.T, r sidebarResolver) string {
				return strconv.Itoa(len(recentOf(summaryOf(t, r))))
			}, before: "1", after: "0"},
		{name: "a backlogged workspace's gated cache lapses", reg: registry(backloggedLapsing(30*time.Minute, true)), about: theWS,
			arrange: func(sidebarResolver) {},
			due:     epoch.Add(30 * time.Minute),
			drawn: func(t *testing.T, r sidebarResolver) string {
				return strconv.FormatBool(statusName(onlyBackloggedRow(t, r)) == "cold_gate")
			}, before: "false", after: "true"},
		{name: "a page's leave grace runs out", reg: pair, about: "b",
			arrange: func(r sidebarResolver) { liveRegistry(r, pair); r.SetSelected("a"); r.SetSelected("b") },
			due:     epoch.Add(sidebar.PageLeaveGrace),
			drawn: func(t *testing.T, r sidebarResolver) string {
				return pageName(rowFor(repoRows(t, latest(t, r)), "a"))
			}, before: "loaded", after: "unloaded"},
		{name: "an idle shim's hold runs out", reg: pair, about: "b",
			arrange: func(r sidebarResolver) { liveRegistry(r, pair); r.SetInteracted("a", epoch) },
			due:     epoch.Add(sessionstate.ShimIdleHold),
			drawn: func(_ *testing.T, r sidebarResolver) string {
				return strconv.FormatBool(r.ShimHold("a") == visibilitystate.ShimHold{})
			}, before: "false", after: "true"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			clock := clocktest.NewFake(t, epoch)
			r, _ := scriptedRoster(t, clock, tt.reg)
			tt.arrange(r)
			clock.Advance(tt.due.Sub(epoch) - time.Nanosecond)
			mark := len(r.surfaces.Records())
			r.FooterStatusChanged(tt.about)
			r.Settle()
			if got := costSince(t, r.surfaces.Records(), mark).renders; got != 0 {
				t.Fatalf("the fact rendered %d rosters before anything fell due, want none", got)
			}
			if got := tt.drawn(t, r); got != tt.before {
				t.Fatalf("before the clock moved it the roster draws %q, want %q", got, tt.before)
			}
			clock.Advance(time.Nanosecond)

			// Act
			r.FooterStatusChanged(tt.about)
			r.Settle()

			// Assert
			if got := costSince(t, r.surfaces.Records(), mark).renders; got != 1 {
				t.Fatalf("the fact rendered %d rosters once the clock moved something, want 1", got)
			}
			if got := tt.drawn(t, r); got != tt.after {
				t.Fatalf("after the clock moved it the roster draws %q, want %q", got, tt.after)
			}
		})
	}
}

// TestADaemonScopedFootersMoveIsDrawnOnEveryRowItMoved tells the roster the
// footer's edge for every workspace at once, and counts the arms the one
// render it costs derives again.
func TestADaemonScopedFootersMoveIsDrawnOnEveryRowItMoved(t *testing.T) {
	tests := []struct {
		name          string
		moved         []ids.WorkspaceID
		renders, arms int
	}{
		{name: "no row's footer moved", renders: 0, arms: 0},
		{name: "one row's footer moved", moved: []ids.WorkspaceID{"w2"}, renders: 1, arms: 1},
		{name: "two rows' footers moved", moved: []ids.WorkspaceID{theWS, "w2"}, renders: 1, arms: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, foot := scriptedRoster(t, clocktest.NewFake(t, epoch), registry(workspace(string(theWS), "one"), workspace("w2", "two"), workspace("w3", "three")))
			for _, ws := range tt.moved {
				foot.state(ws, footerReading{status: readingStatus()})
			}
			mark := len(r.surfaces.Records())

			// Act
			r.FooterStatusChanged("")
			r.Settle()

			// Assert
			if got := costSince(t, r.surfaces.Records(), mark); got.renders != tt.renders || got.armsDerived != tt.arms {
				t.Fatalf("the edge rendered %d rosters deriving %d arms, want %d and %d", got.renders, got.armsDerived, tt.renders, tt.arms)
			}
		})
	}
}

func TestADaemonFaultReachesAWorkspaceTheFooterHasPublishedNothingFor(t *testing.T) {
	// Arrange: the roster holds the workspace, and nothing has bound it to the
	// footer or told the footer a fact of it.
	pair, ok := newResolverOn(t, dlog.NewTestSurfaces()).(*fanned)
	if !ok {
		t.Fatal("newResolverOn answered no fanned pair")
	}
	pair.Resolver.SetRegistry(registry(workspace(string(theWS), "one")))
	before := statusName(onlyRow(t, pair))
	fault := footerFault(t, "fault-1", health.KindWsmReadOnly, true)

	// Act
	pair.footer.OpenFault("", fault)
	open := statusName(onlyRow(t, pair))
	pair.footer.CloseFault("", fault.ID)
	closed := statusName(onlyRow(t, pair))

	// Assert
	if open != "daemon_impaired" || closed != before {
		t.Fatalf("the row draws %q while the fault stands and %q after it, want daemon_impaired and %q", open, closed, before)
	}
}

// TestARowHeldOnTheIncumbentsArmTakesItsFootersMoveOnce holds a row this
// joining daemon has not adopted to one render per move of its own footer,
// though it draws none of it.
func TestARowHeldOnTheIncumbentsArmTakesItsFootersMoveOnce(t *testing.T) {
	// Arrange
	r, foot := scriptedRoster(t, clocktest.NewFake(t, epoch), registry(workspace(string(theWS), "one")))
	r.SetIncumbentArms(map[ids.WorkspaceID]ladder.RowArms{theWS: {Status: "thinking"}})
	foot.state(theWS, footerReading{status: testingStatus()})
	r.FooterStatusChanged(theWS)
	r.Settle()
	mark := len(r.surfaces.Records())

	// Act
	r.FooterStatusChanged(theWS)
	r.Settle()

	// Assert
	if got := costSince(t, r.surfaces.Records(), mark).renders; got != 0 {
		t.Fatalf("the footer publishing what stood rendered %d rosters, want none", got)
	}
	if got := statusName(onlyRow(t, r)); got != "thinking" {
		t.Fatalf("the row draws %q, want the incumbent's thinking", got)
	}
}

// TestAnInteractionLeavesARenderOwedOnlyWhenSomethingCountsFromIt walks whose
// moved instant the next fact renders for, told a fact that moves nothing.
func TestAnInteractionLeavesARenderOwedOnlyWhenSomethingCountsFromIt(t *testing.T) {
	tests := []struct {
		name                string
		selected, interacts ids.WorkspaceID
		renders             int
	}{
		{name: "the selected workspace, whose shim and page the selection holds", selected: "w-a", interacts: "w-a", renders: 0},
		{name: "a workspace that is not selected", selected: "w-b", interacts: "w-a", renders: 1},
		{name: "the selected thread, whose recency every roster states", selected: "t-1", interacts: "t-1", renders: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, _ := scriptedRoster(t, clocktest.NewFake(t, epoch), registry(workspace("w-a", "a"), workspace("w-b", "b"), thread("t-1", "why", nil)))
			r.SetSelected(tt.selected)
			r.SetInteracted(tt.interacts, epoch.Add(time.Minute))
			r.SetInteracted(tt.interacts, epoch.Add(2*time.Minute))
			mark := len(r.surfaces.Records())

			// Act
			r.FooterStatusChanged("w-b")
			r.Settle()

			// Assert
			if got := costSince(t, r.surfaces.Records(), mark).renders; got != tt.renders {
				t.Fatalf("the fact rendered %d rosters, want %d", got, tt.renders)
			}
		})
	}
}
