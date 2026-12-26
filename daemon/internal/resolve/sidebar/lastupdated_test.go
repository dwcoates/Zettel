package sidebar_test

import (
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock/clocktest"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	"zettel/protohelpers/rosterwalk"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/shimclient"
)

// ---- the update recency the editor's switcher orders by ----

// rowsEverywhere is every row the roster draws: its streams' rows through
// the one walk, then every merged row a page resolves.
func rowsEverywhere(t *testing.T, r sidebar.Resolver) []*frontendv1.RosterRow {
	t.Helper()
	return append(rosterwalk.AllRows(latestPush(t, r)), mergedRows(t, r)...)
}

func TestTheRowStatesTheLatestUpdateItsRecordHolds(t *testing.T) {
	tests := []struct {
		name string
		edit func(*workspacestate.Workspace)
		want time.Time
	}{
		{name: "a fresh workspace was last updated when it was created", edit: func(*workspacestate.Workspace) {}, want: epoch},
		{name: "a turn start or close", edit: func(ws *workspacestate.Workspace) { ws.LastActivityAt = at(time.Minute) }, want: *at(time.Minute)},
		{name: "a turn end", edit: func(ws *workspacestate.Workspace) { ws.LastTurnEndedAt = at(2 * time.Minute) }, want: *at(2 * time.Minute)},
		{name: "a close", edit: func(ws *workspacestate.Workspace) {
			ws.Finished = true
			ws.Finish = &workspacestate.Finish{At: *at(3 * time.Minute), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeAbandoned}
		}, want: *at(3 * time.Minute)},
		{name: "a hide", edit: func(ws *workspacestate.Workspace) { ws.Backlogged, ws.BackloggedAt = true, at(4*time.Minute) }, want: *at(4 * time.Minute)},
		{name: "a merge landing", edit: func(ws *workspacestate.Workspace) { ws.MergedAt = at(5 * time.Minute) }, want: *at(5 * time.Minute)},
		{name: "a durable status change", edit: func(ws *workspacestate.Workspace) { ws.StatusChangedAt = at(7 * time.Minute) }, want: *at(7 * time.Minute)},
		{name: "the latest of several wins", edit: func(ws *workspacestate.Workspace) {
			ws.LastActivityAt, ws.LastTurnEndedAt, ws.StatusChangedAt = at(9*time.Minute), at(8*time.Minute), at(time.Minute)
		}, want: *at(9 * time.Minute)},
		{name: "a selection is not an update", edit: func(ws *workspacestate.Workspace) { ws.LastSelectedAt = at(time.Hour) }, want: epoch},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			r, _ := newResolver(t)
			rec := workspace(string(theWS), "one")
			tt.edit(&rec)

			// Act.
			r.SetRegistry(registry(rec))

			// Assert.
			row := rowFor(rowsEverywhere(t, r), string(theWS))
			if row == nil {
				t.Fatalf("no row for %s", theWS)
			}
			if got := row.GetLastUpdated().GetAtMs(); got != tt.want.UnixMilli() {
				t.Fatalf("last_updated = %d, want %d", got, tt.want.UnixMilli())
			}
		})
	}
}

// statusChangeReport is one call of the status change sink.
type statusChangeReport struct {
	ws ids.WorkspaceID
	at time.Time
}

// statusChangeResolver builds a live resolver whose one workspace's durable
// record holds DURABLE as its status change, read at a clock the test moves,
// recording every status change it reports. The bring-up's own arm moves are
// reported before it returns, and are dropped.
func statusChangeResolver(t *testing.T, durable *time.Time) (sidebar.Resolver, *clocktest.Fake, func() []statusChangeReport) {
	t.Helper()
	var mu sync.Mutex
	var reports []statusChangeReport
	clk := clocktest.NewFake(t, epoch)
	r, _ := newResolver(t,
		sidebar.WithClock(clk),
		sidebar.WithStatusChangeSink(func(ws ids.WorkspaceID, at time.Time) {
			mu.Lock()
			defer mu.Unlock()
			reports = append(reports, statusChangeReport{ws: ws, at: at})
		}))
	rec := workspace(string(theWS), "one")
	rec.StatusChangedAt = durable
	r.SetRegistry(registry(rec))
	r.OnLink(theWS, shimclient.LinkConnected)
	r.OnSessionStarted(theWS, &conversationv1.SessionStarted{VendorSessionId: "vendor-1"})
	mu.Lock()
	reports = nil
	mu.Unlock()
	return r, clk, func() []statusChangeReport {
		mu.Lock()
		defer mu.Unlock()
		return append([]statusChangeReport(nil), reports...)
	}
}

func TestAStatusChangeIsStampedAndReportedOnce(t *testing.T) {
	// Arrange.
	r, clk, reports := statusChangeResolver(t, nil)
	clk.Advance(time.Hour)

	// Act: the arm moves from ready to submitting.
	r.SetTurn(theWS, &footer.TurnStarted{At: epoch, Act: footer.ActPrompt})

	// Assert.
	row := onlyRow(t, r)
	if got := statusName(row); got != "submitting" {
		t.Fatalf("status = %q, want submitting", got)
	}
	if got := row.GetLastUpdated().GetAtMs(); got != clk.Now().UnixMilli() {
		t.Fatalf("last_updated = %d, want the status change at %d", got, clk.Now().UnixMilli())
	}
	got := reports()
	if len(got) != 1 || got[0].ws != theWS || !got[0].at.Equal(clk.Now()) {
		t.Fatalf("reports = %+v, want one status change for %s at %v", got, theWS, clk.Now())
	}
}

func TestARenderThatMovesNoArmReportsNoStatusChange(t *testing.T) {
	// Arrange.
	r, clk, reports := statusChangeResolver(t, nil)
	clk.Advance(time.Hour)

	// Act: a registry snapshot that moves no arm.
	r.SetRegistry(registry(workspace(string(theWS), "one")))

	// Assert.
	if got := reports(); len(got) != 0 {
		t.Fatalf("reports = %+v, want none", got)
	}
	if got := onlyRow(t, r).GetLastUpdated().GetAtMs(); got >= clk.Now().UnixMilli() {
		t.Fatalf("last_updated = %d, want an instant before the unmoved render at %d", got, clk.Now().UnixMilli())
	}
}

func TestADurableStatusChangeLaterThanTheLiveOneWins(t *testing.T) {
	// Arrange: the record holds a status change later than any this daemon saw.
	durable := epoch.Add(2 * time.Hour)
	r, clk, _ := statusChangeResolver(t, &durable)
	clk.Advance(time.Hour)

	// Act.
	r.SetTurn(theWS, &footer.TurnStarted{At: epoch, Act: footer.ActPrompt})

	// Assert.
	if got := onlyRow(t, r).GetLastUpdated().GetAtMs(); got != durable.UnixMilli() {
		t.Fatalf("last_updated = %d, want the durable status change at %d", got, durable.UnixMilli())
	}
}
