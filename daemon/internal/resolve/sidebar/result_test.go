package sidebar_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/state/promptstate"
	"zettel/daemon/internal/viewapi"
	conversationv1 "zettel/proto/conversation/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/ladder"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/shimclient"
)

// ---- the last turn result outlives the daemon that saw it ----

// resultReport is one call of the result sink.
type resultReport struct {
	ws     ids.WorkspaceID
	result *promptstate.TurnResult
}

// resultResolver builds a live resolver whose one workspace's durable record
// holds STORED, recording every result it reports.
func resultResolver(t *testing.T, stored *promptstate.TurnResult) (sidebar.Resolver, *[]resultReport) {
	t.Helper()
	reports := &[]resultReport{}
	r, _ := newResolver(t, sidebar.WithResultSink(
		func(ws ids.WorkspaceID, result *promptstate.TurnResult) {
			*reports = append(*reports, resultReport{ws: ws, result: result})
		}))
	rec := workspace(string(theWS), "one")
	rec.Result = stored
	r.SetRegistry(registry(rec))
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
	return r, reports
}

func TestARestoredResultDrawsTheRowAsItStood(t *testing.T) {
	tests := []struct {
		name       string
		stored     *promptstate.TurnResult
		wantStatus string
	}{
		{name: "an interrupted is interrupted", stored: &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}, wantStatus: "interrupted"},
		{name: "a failed turn is turn_failed", stored: &promptstate.TurnResult{End: promptstate.TurnResultFailed}, wantStatus: "turn_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange / Act: a daemon that did not see the turn end.
			r, reports := resultResolver(t, tt.stored)

			// Assert: nobody interacted with it, so it is FULL.
			row := onlyRow(t, r)
			if got := statusName(row); got != tt.wantStatus {
				t.Fatalf("status = %q, want %q", got, tt.wantStatus)
			}
			if row.GetViewed() != nil {
				t.Fatalf("viewed = %v, want unset with no durable viewed fact", row.GetViewed())
			}
			if len(*reports) != 0 {
				t.Fatalf("reports = %+v, want none: a restored result is already durable", *reports)
			}
		})
	}
}

func TestATurnEndIsReportedOnceAndAnInteractionReportsNoResult(t *testing.T) {
	// Arrange.
	r, reports := resultResolver(t, nil)
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})

	// Act.
	r.SetTurnEnded(theWS, promptstate.CloseCompleted)
	r.SetInteracted(theWS, afterTurnEnd)

	// Assert: the result is how the turn ended; viewing it is another fact.
	want := []promptstate.TurnResult{{End: promptstate.TurnResultDone}}
	if len(*reports) != len(want) {
		t.Fatalf("reports = %+v, want %v", *reports, want)
	}
	for i, report := range *reports {
		if report.ws != theWS || report.result == nil || *report.result != want[i] {
			t.Fatalf("report %d = %+v, want %v", i, report, want[i])
		}
	}
}

func TestANewTurnRetiresTheRestoredResultAndReportsItGone(t *testing.T) {
	// Arrange.
	r, reports := resultResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone})

	// Act.
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})

	// Assert.
	if got := statusName(onlyRow(t, r)); got != "submitting" {
		t.Fatalf("status = %q, want submitting", got)
	}
	if len(*reports) != 1 || (*reports)[0].result != nil {
		t.Fatalf("reports = %+v, want the result cleared once", *reports)
	}
}

// ---- the viewed fact outlives the daemon that saw the interaction ----

// viewedReport is one call of the viewed sink.
type viewedReport struct {
	ws  ids.WorkspaceID
	arm string
}

// viewedResolver builds a live resolver whose one workspace's durable record
// holds the turn end STORED and the viewed arm VIEWED, recording every viewed
// fact it reports.
func viewedResolver(t *testing.T, stored *promptstate.TurnResult, viewed string) (sidebar.Resolver, *[]viewedReport) {
	t.Helper()
	reports := &[]viewedReport{}
	r, _ := newResolver(t, sidebar.WithViewedSink(
		func(ws ids.WorkspaceID, arm string) {
			*reports = append(*reports, viewedReport{ws: ws, arm: arm})
		}))
	rec := workspace(string(theWS), "one")
	rec.Result = stored
	rec.ViewedStatus = viewed
	r.SetRegistry(registry(rec))
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
	return r, reports
}

func TestARestoredViewedFactDrawsTheRowViewedWhateverItsArm(t *testing.T) {
	tests := []struct {
		name        string
		viewed      string
		wantViewed  bool
		wantReports []viewedReport
	}{
		{name: "viewed on the arm the row draws is PARTIAL", viewed: "done", wantViewed: true},
		{name: "viewed on another arm is PARTIAL: only a turn lowers it", viewed: "thinking", wantViewed: true},
		{name: "no durable fact is FULL", viewed: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange / Act: a daemon that did not see the interaction.
			r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, tt.viewed)

			// Assert.
			row := onlyRow(t, r)
			if got := statusName(row); got != "done" {
				t.Fatalf("status = %q, want done", got)
			}
			if got := row.GetViewed() != nil; got != tt.wantViewed {
				t.Fatalf("viewed = %v, want %v", got, tt.wantViewed)
			}
			if !slices.Equal(*reports, tt.wantReports) {
				t.Fatalf("viewed reports = %+v, want %+v", *reports, tt.wantReports)
			}
		})
	}
}

func TestLeavingADraftLowersTheViewedFactAndReportsIt(t *testing.T) {
	// Arrange.
	r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")
	r.SetInteracted(theWS, afterTurnEnd)

	// Act.
	r.SetUnviewed(theWS, afterTurnEnd)

	// Assert: the row is unviewed and the durable record is told.
	if row := onlyRow(t, r); row.GetViewed() != nil {
		t.Fatalf("row viewed = %v, want absent after the draft was left", row.GetViewed())
	}
	want := []viewedReport{{ws: theWS, arm: "done"}, {ws: theWS, arm: ""}}
	if !slices.Equal(*reports, want) {
		t.Fatalf("viewed reports = %+v, want %+v", *reports, want)
	}
}

func TestLeavingADraftOnAnUnviewedRowReportsNothing(t *testing.T) {
	// Arrange.
	r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")

	// Act.
	r.SetUnviewed(theWS, afterTurnEnd)

	// Assert.
	if len(*reports) != 0 {
		t.Fatalf("viewed reports = %+v, want none", *reports)
	}
}

func TestInteractingAgainAfterLeavingADraftViewsTheRowAgain(t *testing.T) {
	// Arrange.
	r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")
	r.SetInteracted(theWS, afterTurnEnd)
	r.SetUnviewed(theWS, afterTurnEnd)

	// Act.
	r.SetInteracted(theWS, afterTurnEnd.Add(time.Second))

	// Assert.
	want := []viewedReport{{ws: theWS, arm: "done"}, {ws: theWS, arm: ""}, {ws: theWS, arm: "done"}}
	if !slices.Equal(*reports, want) {
		t.Fatalf("viewed reports = %+v, want %+v", *reports, want)
	}
}

// TestALinkFollowedBeforeADraftWasLeftViewsNothing: a followed link is told after
// the switch it made, which reports the draft left behind.
func TestALinkFollowedBeforeADraftWasLeftViewsNothing(t *testing.T) {
	// Arrange.
	r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")
	r.SetInteracted(theWS, afterTurnEnd)
	r.SetUnviewed(theWS, afterTurnEnd.Add(time.Second))

	// Act.
	r.SetInteracted(theWS, afterTurnEnd.Add(time.Millisecond))

	// Assert: it counts toward the recency alone, which the row's next fact
	// carries.
	r.FooterStatusChanged(theWS)
	row := onlyRow(t, r)
	if row.GetViewed() != nil {
		t.Fatalf("row viewed = %v, want absent with a draft waiting", row.GetViewed())
	}
	if at := row.GetLastInteracted().GetAtMs(); at != afterTurnEnd.Add(time.Millisecond).UnixMilli() {
		t.Fatalf("last interacted = %d, want the link's instant", at)
	}
	want := []viewedReport{{ws: theWS, arm: "done"}, {ws: theWS, arm: ""}}
	if !slices.Equal(*reports, want) {
		t.Fatalf("viewed reports = %+v, want %+v", *reports, want)
	}
}

func TestALiveTurnBeforeTheRegistryIsNotOverwrittenByTheRecord(t *testing.T) {
	// Arrange: the adopted shim's running turn is told before the registry.
	r, _ := newResolver(t)
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
	r.OnTurnRunningAtAttach(theWS, "turn-1", nil)

	// Act.
	rec := workspace(string(theWS), "one")
	rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
	r.SetRegistry(registry(rec))

	// Assert.
	if got := statusName(onlyRow(t, r)); got != "thinking" {
		t.Fatalf("status = %q, want thinking: the live turn outranks the stored result", got)
	}
}

// mirrorRow has the incumbent serve the workspace, its row drawing ARM.
func mirrorRow(r sidebar.Resolver, arm string) {
	r.SetIncumbentArms(map[ids.WorkspaceID]ladder.RowArms{theWS: {Status: arm}})
}

// TestAViewedFactAnotherDaemonRecordsIsTakenUntilOneIsDecidedHere: the roster
// takes each move of the record while nothing live has decided the fact here,
// and keeps its own otherwise.
func TestAViewedFactAnotherDaemonRecordsIsTakenUntilOneIsDecidedHere(t *testing.T) {
	mirrored := func(r sidebar.Resolver) { mirrorRow(r, "done") }
	tests := []struct {
		name          string
		before, after string
		here          func(r sidebar.Resolver)
		wantViewed    bool
	}{
		{name: "viewed there", here: mirrored, after: "done", wantViewed: true},
		{name: "a turn started there", here: mirrored, before: "done"},
		{name: "viewed there before the mirror let go of the row", after: "done", here: func(r sidebar.Resolver) {
			mirrored(r)
			r.SetIncumbentArms(nil)
		}, wantViewed: true},
		{name: "viewed by the daemon it was handed to", here: func(sidebar.Resolver) {}, after: "done", wantViewed: true},
		{name: "a turn started by the daemon it was handed to", here: func(sidebar.Resolver) {}, before: "done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, tt.before)
			tt.here(r)

			// Act.
			rec := workspace(string(theWS), "one")
			rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
			rec.ViewedStatus = tt.after
			r.SetRegistry(registry(rec))

			// Assert: nothing the record moved is written back.
			if got := onlyRow(t, r).GetViewed() != nil; got != tt.wantViewed {
				t.Fatalf("viewed = %v, want %v", got, tt.wantViewed)
			}
			if len(*reports) != 0 {
				t.Fatalf("viewed reports = %+v, want none", *reports)
			}
		})
	}
}

// TestAnInteractionOnARowStillMirroredIsDecidedHere: only the daemon that serves
// a workspace is told of the user's interactions with it, so a row the mirror
// has not let go of yet is this daemon's by then, and the record it was adopted
// with does not undo what the user did since.
func TestAnInteractionOnARowStillMirroredIsDecidedHere(t *testing.T) {
	tests := []struct {
		name       string
		recorded   string
		interact   func(r sidebar.Resolver)
		wantReport string
	}{
		{name: "a view", interact: func(r sidebar.Resolver) { r.SetInteracted(theWS, afterTurnEnd) }, wantReport: "done"},
		{name: "a draft left", recorded: "done", interact: func(r sidebar.Resolver) { r.SetUnviewed(theWS, afterTurnEnd) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, tt.recorded)
			mirrorRow(r, "done")
			tt.interact(r)

			// Act: the registry is read, and the mirror lets go of the row.
			rec := workspace(string(theWS), "one")
			rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
			rec.ViewedStatus = tt.recorded
			r.SetRegistry(registry(rec))
			r.SetIncumbentArms(nil)
			r.SettleFacts(theWS)

			// Assert
			if got := onlyRow(t, r).GetViewed() != nil; got != (tt.wantReport != "") {
				t.Fatalf("viewed = %v, want what the user did here", got)
			}
			if got := *reports; len(got) == 0 || got[len(got)-1].arm != tt.wantReport {
				t.Fatalf("viewed reports = %+v, want the last %q", got, tt.wantReport)
			}
		})
	}
}

// TestAnInteractionBeforeTheLastTurnStartedViewsNothing: a followed link is told
// once the serving daemon is known, by when a turn the user has not seen may run.
// It counts toward the user's recency all the same.
func TestAnInteractionBeforeTheLastTurnStartedViewsNothing(t *testing.T) {
	started := epoch.Add(time.Minute)
	tests := []struct {
		name  string
		start func(r sidebar.Resolver)
	}{
		{name: "a turn heard here", start: func(r sidebar.Resolver) {
			r.SetTurn(theWS, &viewapi.TurnStarted{At: started, Act: viewapi.ActPrompt})
		}},
		{name: "a turn running when its shim was adopted", start: func(r sidebar.Resolver) {
			r.OnTurnRunningAtAttach(theWS, "turn-1", &started)
		}},
		{name: "a turn another daemon recorded", start: func(r sidebar.Resolver) {
			rec := workspace(string(theWS), "one")
			rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
			rec.LastTurnStartedAt = &started
			r.SetRegistry(registry(rec))
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, at := range []struct {
				name       string
				at         time.Time
				wantViewed bool
			}{
				{name: "before it", at: started.Add(-time.Millisecond)},
				{name: "as it started", at: started, wantViewed: true},
			} {
				t.Run(at.name, func(t *testing.T) {
					// Arrange
					r, _ := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")
					tt.start(r)

					// Act
					r.SetInteracted(theWS, at.at)

					// Assert
					row := onlyRow(t, r)
					if got := row.GetViewed() != nil; got != at.wantViewed {
						t.Fatalf("viewed = %v, want %v", got, at.wantViewed)
					}
					if got := row.GetLastInteracted().GetAtMs(); got != at.at.UnixMilli() {
						t.Fatalf("last interacted = %d, want %d", got, at.at.UnixMilli())
					}
				})
			}
		})
	}
}

func TestAResultTheDaemonARowWasHandedToRecordsIsDrawnHere(t *testing.T) {
	tests := []struct {
		name          string
		before, after *promptstate.TurnResult
		want          string
	}{
		{name: "a result cleared there", before: &promptstate.TurnResult{End: promptstate.TurnResultDone}, want: "ready"},
		{name: "a turn that ended there", after: &promptstate.TurnResult{End: promptstate.TurnResultFailed}, want: "turn_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a row drawn from this daemon's own facts, nothing
			// mirroring it.
			r, reports := resultResolver(t, tt.before)

			// Act: the daemon that serves the workspace now records its turn.
			rec := workspace(string(theWS), "one")
			rec.Result = tt.after
			r.SetRegistry(registry(rec))

			// Assert: the row follows, and nothing is written back.
			if got := statusName(onlyRow(t, r)); got != tt.want {
				t.Fatalf("status = %q, want %q", got, tt.want)
			}
			if len(*reports) != 0 {
				t.Fatalf("reports = %+v, want none", *reports)
			}
		})
	}
}

func TestAResultAnotherDaemonRecordsStandsWhenItsRowIsLetGo(t *testing.T) {
	tests := []struct {
		name       string
		before     *promptstate.TurnResult
		after      *promptstate.TurnResult
		wantStatus string
	}{
		{name: "a turn that ended there", after: &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}, wantStatus: "interrupted"},
		{name: "a turn that ended otherwise there", before: &promptstate.TurnResult{End: promptstate.TurnResultDone}, after: &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}, wantStatus: "interrupted"},
		{name: "a result cleared there", before: &promptstate.TurnResult{End: promptstate.TurnResultDone}, wantStatus: "ready"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the incumbent serves the workspace and records its turn.
			r, reports := resultResolver(t, tt.before)
			mirrorRow(r, "thinking")
			rec := workspace(string(theWS), "one")
			rec.Result = tt.after
			r.SetRegistry(registry(rec))

			// Act: the workspace is this daemon's, and its facts are settled.
			r.SettleFacts(theWS)
			r.SetIncumbentArms(nil)

			// Assert.
			if got := statusName(onlyRow(t, r)); got != tt.wantStatus {
				t.Fatalf("status = %q, want %q", got, tt.wantStatus)
			}
			if len(*reports) != 0 {
				t.Fatalf("reports = %+v, want none: the record already holds it", *reports)
			}
		})
	}
}

func TestATurnHeardDuringTheAdoptionOutranksAnOlderRecord(t *testing.T) {
	// Arrange: this daemon hears the adopted session's turn end while the
	// mirror still holds the row.
	r, _ := resultResolver(t, nil)
	mirrorRow(r, "thinking")
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
	r.SetTurnEnded(theWS, promptstate.CloseCompleted)

	// Act: the registry brings a result recorded before that turn, and the
	// mirror lets go of the row.
	rec := workspace(string(theWS), "one")
	rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}
	r.SetRegistry(registry(rec))
	r.SettleFacts(theWS)
	r.SetIncumbentArms(nil)

	// Assert.
	if got := statusName(onlyRow(t, r)); got != "done" {
		t.Fatalf("status = %q, want done, how the turn heard here ended", got)
	}
}

// TestAGivenUpRowFollowsTheRecordOverWhatWasHeardHere: the workspace is the next
// daemon's, whose turns this one hears only through the registry.
func TestAGivenUpRowFollowsTheRecordOverWhatWasHeardHere(t *testing.T) {
	giveUp := func(r sidebar.Resolver) { r.ReleaseFacts(theWS) }
	tests := []struct {
		name       string
		then       func(r sidebar.Resolver)
		after      *promptstate.TurnResult
		wantStatus string
	}{
		{name: "a row still served here keeps its own", then: func(sidebar.Resolver) {}, after: &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}, wantStatus: "done"},
		{name: "a turn that ended there", then: giveUp, after: &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}, wantStatus: "interrupted"},
		{name: "a result cleared there", then: giveUp, wantStatus: "ready"},
		{name: "a turn heard here since, as a taken-back row hears one", then: func(r sidebar.Resolver) {
			giveUp(r)
			r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
			r.SetTurnEnded(theWS, promptstate.CloseCompleted)
		}, after: &promptstate.TurnResult{End: promptstate.TurnResultInterrupted}, wantStatus: "done"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a turn ended here.
			r, _ := resultResolver(t, nil)
			r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
			r.SetTurnEnded(theWS, promptstate.CloseCompleted)
			tt.then(r)

			// Act
			rec := workspace(string(theWS), "one")
			rec.Result = tt.after
			r.SetRegistry(registry(rec))

			// Assert
			if got := statusName(onlyRow(t, r)); got != tt.wantStatus {
				t.Fatalf("status = %q, want %q", got, tt.wantStatus)
			}
		})
	}
}

func TestAGivenUpRowFollowsTheRecordOverAnInteractionHere(t *testing.T) {
	// Arrange: the user viewed the row here, and the workspace was given up.
	r, _ := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")
	r.SetInteracted(theWS, afterTurnEnd)
	r.ReleaseFacts(theWS)

	// Act: a turn started and ended there, clearing the fact.
	rec := workspace(string(theWS), "one")
	rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
	r.SetRegistry(registry(rec))

	// Assert
	if onlyRow(t, r).GetViewed() != nil {
		t.Fatal("the row is viewed, want the record's cleared fact")
	}
}

// TestAnInteractionOnAGivenUpRowIsNotDecidedHere: the daemon that serves the
// workspace ran a turn since, and the row taken back must not undo it.
func TestAnInteractionOnAGivenUpRowIsNotDecidedHere(t *testing.T) {
	tests := []struct {
		name       string
		before     string
		interact   func(r sidebar.Resolver)
		wantViewed bool
	}{
		{name: "a view", interact: func(r sidebar.Resolver) { r.SetInteracted(theWS, afterTurnEnd) }},
		{name: "a draft left", before: "done", interact: func(r sidebar.Resolver) { r.SetUnviewed(theWS, afterTurnEnd) }, wantViewed: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: given up, then interacted with here.
			r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, tt.before)
			r.ReleaseFacts(theWS)
			tt.interact(r)
			*reports = nil
			rec := workspace(string(theWS), "one")
			rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
			rec.ViewedStatus = tt.before
			r.SetRegistry(registry(rec))

			// Act: the workspace is taken back.
			r.SettleFacts(theWS)

			// Assert
			if got := onlyRow(t, r).GetViewed() != nil; got != tt.wantViewed {
				t.Fatalf("viewed = %v, want the record's %v", got, tt.wantViewed)
			}
			if len(*reports) != 0 {
				t.Fatalf("viewed reports = %+v, want none", *reports)
			}
		})
	}
}

func TestAnInteractionOnAGivenUpRowIsDrawnUntilTheRegistryIsReadAgain(t *testing.T) {
	// Arrange: given up, and followed since.
	r, _ := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "")
	r.ReleaseFacts(theWS)
	rec := workspace(string(theWS), "one")
	rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
	r.SetRegistry(registry(rec))

	// Act: the user views the row, and the roster renders again.
	r.SetInteracted(theWS, afterTurnEnd)
	r.SetOpening(theWS, true)
	r.SetOpening(theWS, false)

	// Assert
	if onlyRow(t, r).GetViewed() == nil {
		t.Fatal("the row is not viewed, want the view just made drawn")
	}
}

// TestAGivenUpRowStandsUntilTheRegistryIsReadAgain: the registry held here was
// read before the result and the viewed fact this daemon wrote itself.
func TestAGivenUpRowStandsUntilTheRegistryIsReadAgain(t *testing.T) {
	// Arrange: a turn ended here and was viewed, over a registry holding neither.
	r, _ := resultResolver(t, nil)
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
	r.SetTurnEnded(theWS, promptstate.CloseCompleted)
	r.SetInteracted(theWS, afterTurnEnd)

	// Act: the workspace is given up, and the roster renders again.
	r.ReleaseFacts(theWS)
	r.SetOpening(theWS, true)
	r.SetOpening(theWS, false)

	// Assert
	row := onlyRow(t, r)
	if got := statusName(row); got != "done" || row.GetViewed() == nil {
		t.Fatalf("status = %q, viewed = %v, want the viewed done this daemon wrote", got, row.GetViewed() != nil)
	}
}

// TestASettledRowHandsTheRecordAgainWhatWasDecidedHere: the store refused it
// while another daemon held the row. What only the record decided stays there.
func TestASettledRowHandsTheRecordAgainWhatWasDecidedHere(t *testing.T) {
	done := &promptstate.TurnResult{End: promptstate.TurnResultDone}
	tests := []struct {
		name        string
		here        func(r sidebar.Resolver)
		wantResults []*promptstate.TurnResult
		wantViewed  []string
	}{
		{name: "nothing decided here", here: func(sidebar.Resolver) {}},
		{name: "a turn that ended here", here: func(r sidebar.Resolver) {
			r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
			r.SetTurnEnded(theWS, promptstate.CloseCompleted)
		}, wantResults: []*promptstate.TurnResult{done}, wantViewed: []string{""}},
		{name: "an interaction here", here: func(r sidebar.Resolver) { r.SetInteracted(theWS, afterTurnEnd) }, wantViewed: []string{"done"}},
		{name: "a row given up since", here: func(r sidebar.Resolver) {
			r.SetInteracted(theWS, afterTurnEnd)
			r.ReleaseFacts(theWS)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var results []*promptstate.TurnResult
			var viewed []string
			statuses := 0
			r, _ := newResolver(t,
				sidebar.WithResultSink(func(_ ids.WorkspaceID, result *promptstate.TurnResult) { results = append(results, result) }),
				sidebar.WithViewedSink(func(_ ids.WorkspaceID, arm string) { viewed = append(viewed, arm) }),
				sidebar.WithStatusChangeSink(func(ids.WorkspaceID, time.Time) { statuses++ }))
			rec := workspace(string(theWS), "one")
			rec.Result = done
			r.SetRegistry(registry(rec))
			r.OnLink(theWS, shimclient.LinkConnected)
			r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
			tt.here(r)
			results, viewed, statuses = nil, nil, 0

			// Act
			r.SettleFacts(theWS)

			// Assert
			if !reflect.DeepEqual(results, tt.wantResults) || !slices.Equal(viewed, tt.wantViewed) {
				t.Fatalf("handed over results %v and viewed facts %q, want %v and %q", results, viewed, tt.wantResults, tt.wantViewed)
			}
			if statuses != 0 {
				t.Fatalf("status changes handed over = %d, want none: the row's next change writes a later one", statuses)
			}
		})
	}
}

func TestARestoredViewedFactWaitsOutTheBringUpsArms(t *testing.T) {
	// Arrange: the registry arrives before the shim's link, so the row draws
	// the bring-up's arms first, as a booting daemon does.
	reports := &[]viewedReport{}
	r, _ := newResolver(t, sidebar.WithViewedSink(func(ws ids.WorkspaceID, arm string) {
		*reports = append(*reports, viewedReport{ws: ws, arm: arm})
	}))
	rec := workspace(string(theWS), "one")
	rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
	rec.ViewedStatus = "done"
	r.SetRegistry(registry(rec))
	r.OnLink(theWS, shimclient.LinkDialing)

	// Act: the link connects and the row settles on its restored done.
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})

	// Assert.
	row := onlyRow(t, r)
	if got := statusName(row); got != "done" {
		t.Fatalf("status = %q, want done", got)
	}
	if row.GetViewed() == nil {
		t.Fatal("viewed = unset, want the restored fact standing once the row reached its arm")
	}
	if len(*reports) != 0 {
		t.Fatalf("viewed reports = %+v, want none: the bring-up's arms lowered nothing", *reports)
	}
}

func TestATurnBeforeTheRestoredArmDropsTheRestoredViewedFact(t *testing.T) {
	// Arrange: the row is still bringing up when a prompt is accepted.
	reports := &[]viewedReport{}
	r, _ := newResolver(t, sidebar.WithViewedSink(func(ws ids.WorkspaceID, arm string) {
		*reports = append(*reports, viewedReport{ws: ws, arm: arm})
	}))
	rec := workspace(string(theWS), "one")
	rec.Result = &promptstate.TurnResult{End: promptstate.TurnResultDone}
	rec.ViewedStatus = "done"
	r.SetRegistry(registry(rec))
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})

	// Act: that turn ends on done, the arm the fact was restored for.
	r.SetTurnEnded(theWS, promptstate.CloseCompleted)

	// Assert: the new done is a result the user has not interacted with.
	if got := onlyRow(t, r).GetViewed(); got != nil {
		t.Fatalf("viewed = %v, want unset after a new turn", got)
	}
	want := []viewedReport{{ws: theWS, arm: ""}}
	if !slices.Equal(*reports, want) {
		t.Fatalf("viewed reports = %+v, want the restored fact cleared once", *reports)
	}
}

func TestAnInteractionAnyTimeAfterATurnsEndViewsTheRow(t *testing.T) {
	tests := []struct {
		name  string
		after time.Duration
	}{
		{name: "at the turn's end", after: 0},
		{name: "a millisecond after the turn's end", after: time.Millisecond},
		{name: "a minute after the turn's end", after: time.Minute},
		{name: "an hour after the turn's end", after: time.Hour},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a turn ended at epoch, the test clock.
			r := finished(t, arrange(t))

			// Act
			r.SetInteracted(theWS, epoch.Add(tt.after))

			// Assert
			row := onlyRow(t, r)
			if row.GetViewed() == nil {
				t.Fatal("viewed = unset, want the row viewed")
			}
			if got := row.GetLastInteracted(); got == nil || got.GetAtMs() != epoch.Add(tt.after).UnixMilli() {
				t.Fatalf("last interacted = %v, want the interaction's instant", got)
			}
			if !hasRecord(r.surfaces.Records(), "info", "daemon.sidebar.row_viewed") {
				t.Fatal("no daemon.sidebar.row_viewed record")
			}
		})
	}
}

func TestAnInteractionDuringARunningTurnViewsTheRow(t *testing.T) {
	// Arrange: a turn ended at epoch and the next one runs.
	r := finished(t, arrange(t))
	r.SetTurn(theWS, &viewapi.TurnStarted{At: epoch, Act: viewapi.ActPrompt})
	r.AckTurn(theWS)

	// Act
	r.SetInteracted(theWS, epoch.Add(time.Minute))

	// Assert
	if onlyRow(t, r).GetViewed() == nil {
		t.Fatal("viewed = unset, want a running turn viewed by the interaction")
	}
}

func TestARestoredViewedFactSurvivesATurnEndTheAdoptionReplays(t *testing.T) {
	// Arrange: a daemon that booted after the user read the workspace.
	r, reports := viewedResolver(t, &promptstate.TurnResult{End: promptstate.TurnResultDone}, "done")

	// Act: the adopted session's last turn end reaches this daemon.
	r.SetTurnEnded(theWS, promptstate.CloseCompleted)

	// Assert
	if onlyRow(t, r).GetViewed() == nil {
		t.Fatal("viewed = unset, want the restored fact standing: a turn's end lowers no viewed marker")
	}
	if len(*reports) != 0 {
		t.Fatalf("viewed reports = %+v, want none: nothing changed", *reports)
	}
}
