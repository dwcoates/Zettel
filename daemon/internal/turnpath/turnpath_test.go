package turnpath_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"zettel/daemon/internal/state/accountstate"
	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/faultstate"
	"zettel/daemon/internal/state/mergestate"
	"zettel/daemon/internal/state/noticestate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/integration/fakeshim/shimfacts"
	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/classifier"
	"zettel/daemon/internal/commandcatalog/catalogtest"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/lockwatch"
	"zettel/daemon/internal/opentabs"
	"zettel/daemon/internal/promptqueue"
	"zettel/daemon/internal/promptstage"
	"zettel/daemon/internal/ratelimittest"
	"zettel/daemon/internal/resolve/feed"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/resolve/topbar"
	"zettel/daemon/internal/startslots"
	"zettel/daemon/internal/turnpath"
	"zettel/daemon/internal/turnpath/turnpathtest"
	"zettel/daemon/internal/viewquiet"
	"zettel/daemon/internal/wsm"
)

// Each test below names one connection New makes and fails when it is gone.
// The connections nothing can observe are not tested: sessionwatcher.Sinks.Holds
// is an interface with no method, so no watcher tells it anything.

// TestAPromptHeldBehindARunningTurnIsDeliveredWhenItEnds is the one ordering
// every view and the queue take part in: the second prompt is held while the
// first turn runs, the turn's end releases it, and at each step the feed, the
// held tray, the footer and the roster row show the same state.
func TestAPromptHeldBehindARunningTurnIsDeliveredWhenItEnds(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.Expect("with the session up", turnpathtest.Shown{Footer: "idle.ready", Row: "ready"})

	// Act, Assert: the first prompt opens a turn.
	first := ws.Submit("first")
	ws.Expect("while the first turn runs", turnpathtest.Shown{
		Feed: []string{"prompt: first"}, Footer: "working.thinking", Row: "thinking",
	})

	// Act, Assert: the second is held for the turn's end.
	second := ws.Submit("second")
	ws.Expect("with the second prompt held", turnpathtest.Shown{
		Feed: []string{"prompt: first"}, Held: []string{"second (hold_for_turn_end)"},
		Footer: "working.thinking", Row: "thinking",
	})
	if got := ws.Running(); got != first {
		t.Fatalf("the shim runs turn %q with the second prompt held, want the first, %q", got, first)
	}

	// Act, Assert: the first turn's end sends the second, and no view shows
	// the workspace free in between or the prompt held after.
	ws.Answer("one")
	ws.Expect("once the first turn ended", turnpathtest.Shown{
		Feed:   []string{"prompt: first", "response: one", "ended: concluded", "prompt: second"},
		Footer: "working.thinking", Row: "thinking",
	})
	if got := ws.Running(); got != second {
		t.Fatalf("the shim runs turn %q once the first ended, want the second, %q", got, second)
	}

	// Act, Assert: nothing is left to hold or run.
	ws.Answer("two")
	ws.Expect("once the second turn ended", turnpathtest.Shown{
		Feed: []string{
			"prompt: first", "response: one", "ended: concluded",
			"prompt: second", "response: two", "ended: concluded",
		},
		Footer: "idle.done", Row: "done",
	})
}

// ---- the edges between two parts inside the boundary ----

// blocked and served are the vendor's verdict on the account's week: a rejected
// one blocks the session's prompts, and an allowed one serves them again.
func blocked() *conversationv1.SessionUpdate {
	return ratelimittest.Update(ratelimittest.Rejected(ratelimittest.SevenDay()))
}

func served() *conversationv1.SessionUpdate {
	return ratelimittest.Update(ratelimittest.Allowed(ratelimittest.SevenDay()))
}

// TestAPromptHeldBehindAVendorBlockIsDeliveredWhenTheVendorServes proves the
// footer tells the queue the vendor serves again (footer.WithVendorServes),
// and that the queue reads the block off the footer: a prompt sent while the
// vendor refuses the session waits unclassified for the reconnect and is never
// sent (owner ruling, 2026-10-06).
func TestAPromptHeldBehindAVendorBlockIsDeliveredWhenTheVendorServes(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.ServeUpdate(blocked())
	ws.Expect("once the vendor refuses", turnpathtest.Shown{Footer: "vendor_fault.usage_limit", Row: "vendor_blocked"})

	// Act, Assert: the prompt waits, and the shim is asked for nothing.
	turn := ws.Submit("held")
	ws.Expect("with the prompt held", turnpathtest.Shown{
		Held: []string{"held (daemon_held, reconnect)"}, Footer: "vendor_fault.usage_limit", Row: "vendor_blocked",
	})
	if got := d.Told.Count("Shim.StartTurn", ws.ID); got != 0 {
		t.Fatalf("the shim was asked for %d turn(s) while the vendor refuses, want none", got)
	}

	// Act, Assert: the vendor's next verdict sends that same prompt.
	ws.ServeUpdate(served())
	ws.Expect("once the vendor serves", turnpathtest.Shown{
		Feed: []string{"prompt: held"}, Footer: "working.thinking", Row: "thinking",
	})
	if got := d.Told.Of("Shim.StartTurn", ws.ID); !slices.Equal(got, []any{turn}) {
		t.Fatalf("the shim was asked for the turns %v once the vendor serves, want the held %q alone", got, turn)
	}
}

// TestAColdWorkspacesFirstPromptWalksItsRowStraightToThinking pins every arm
// the roster publishes while a workspace's first prompt brings its session up:
// none, init, thinking. Never `ready`, which the row read between the session's
// start and the held prompt's release while the queue told the views of the
// turn only at the release, and never a step back, which the row took when the
// watcher published the client's replayed first dial (its own test is
// sessionwatcher.TestABringUpLinkReplayNeverWalksTheLinkBackToDialing).
func TestAColdWorkspacesFirstPromptWalksItsRowStraightToThinking(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.RegisterWorkspace("feature")
	var turn ids.TurnID

	// Act
	walk := ws.RowWalk(func() { turn = ws.Submit("bring the session up") })

	// Assert
	if want := []string{"none", "init", "thinking"}; !slices.Equal(walk, want) {
		t.Fatalf("the bring-up published the row as %v, want %v", walk, want)
	}
	if got := ws.Running(); got != turn {
		t.Fatalf("the shim runs turn %q once the session is up, want the prompt's, %q", got, turn)
	}
}

// TestTheTopbarsContextFillHeatsTheRosterRow proves topbar.BindContextFill.
func TestTheTopbarsContextFillHeatsTheRosterRow(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	if heat := ws.Row().GetContextHeat(); heat != nil {
		t.Fatalf("the row is heated by %v with a small context, want none", heat)
	}

	// Act
	ws.ServeUpdate(turnpathtest.ContextUsage(sidebar.ContextHeatTokens))

	// Assert
	if got := ws.Row().GetContextHeat().GetWindowFill(); got != 0.4 {
		t.Fatalf("the row's window fill = %v, want the 0.4 the topbar states", got)
	}
}

// TestASilentVendorShowsOnTheRosterRowToo proves the footer tells the roster its
// status moved (footer.WithStatusChanged), by a move no watcher and no queue
// edge accompanies: the clock alone says the vendor has been silent too long.
func TestASilentVendorShowsOnTheRosterRowToo(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.Submit("first")

	// Act
	d.Advance(footer.DefaultVendorSilence)

	// Assert
	if got := ws.Shown(); got.Footer != "working.waiting" || got.Row != "vendor_silent" {
		t.Fatalf("with the vendor silent the footer shows %s and the row %s, want working.waiting and vendor_silent", got.Footer, got.Row)
	}
}

// TestAFinishedChildIsInItsParentsMenu proves the children tracker's Topbar.
func TestAFinishedChildIsInItsParentsMenu(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	parent := d.OpenWorkspace("parent")
	parent.ServeUpdate(turnpathtest.VendorTitle("what the parent does")) // the menu hangs off the title
	child := parent.RegisterChild("child")

	// Act
	d.ListRegistry(func(registry *sidebar.Registry) {
		i := slices.IndexFunc(registry.Workspaces, func(ws workspacestate.Workspace) bool { return ws.ID == child.ID })
		registry.Workspaces[i].Finished = true
		registry.Workspaces[i].Finish = &workspacestate.Finish{At: turnpathtest.Epoch, By: workspacestate.FinishByAgent, Outcome: workspacestate.OutcomeDelivered}
	})

	// Assert
	items := parent.Topbar().GetTitle().GetChildMenu().GetItems()
	if len(items) != 1 || items[0].GetName().GetText() != "child" || items[0].GetBadge().GetFinished() == nil {
		t.Fatalf("the parent's title lists the children %v, want the finished one alone", items)
	}
}

// TestAQuietDaemonDrawsNoView proves Deps.Quiet reaches all four views.
func TestAQuietDaemonDrawsNoView(t *testing.T) {
	// Arrange
	var quiet *viewquiet.Gate
	d := turnpathtest.NewWith(t, func(deps *turnpath.Deps) { quiet = deps.Quiet })
	ws := d.OpenWorkspace("feature")
	d.Do("go quiet", func(context.Context) error { quiet.Set(true); return nil })

	// Act
	ws.ServeUpdate(turnpathtest.VendorTitle("a title"))
	ws.Submit("first")

	// Assert
	skipped := d.Told.Of("Quiet.CountViewRenderSkipped", "")
	for _, view := range []string{footer.QuietViewName, topbar.QuietViewName, sidebar.QuietViewName, feed.QuietViewName} {
		if !slices.Contains(skipped, any(view)) {
			t.Errorf("the %s was drawn while the daemon was quiet: only %v were skipped", view, skipped)
		}
	}
}

// TestAnOpenChildIsDrawnOnItsParentsFooter proves the four facts the children
// tracker is told: the registry, the row's mark (a child without one is
// withheld), the topbar's shared columns and the workspace's summary, which
// its bubble on the parent's feed carries.
func TestAnOpenChildIsDrawnOnItsParentsFooter(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	parent := d.OpenWorkspace("parent")
	child := parent.RegisterChild("child")
	child.StartSession()

	// Act
	child.ServeUpdate(turnpathtest.VendorTitle("what the child does"))
	d.Do("set the child's summary", func(context.Context) error {
		d.Path.Summaries.SetSummary(child.ID, workspacestate.WorkspaceSummary{Short: "its short summary"})
		return nil
	})

	// Assert: the registry and the mark.
	rows := parent.Footer().GetExpanded().GetChildren().GetRows()
	if len(rows) != 1 || rows[0].GetName().GetText() != "child" || rows[0].GetMark() == nil {
		t.Fatalf("the parent's footer lists the children %v, want the marked child alone", rows)
	}
	// Assert: the shared columns, whose title the summary became.
	if got := rows[0].GetShortSummary().GetText(); got != "its short summary" {
		t.Fatalf("the child's row says %q, want the title its topbar draws", got)
	}
	// Assert: the summary, on the topbar and on the bubble.
	if got := child.Topbar().GetTitle().GetText(); got != "its short summary" {
		t.Fatalf("the child's topbar title = %q, want its summary", got)
	}
	feed, _ := parent.RootFeed()
	i := slices.IndexFunc(feed, func(row *frontendv1.FeedRow) bool { return row.GetChild() != nil })
	if i < 0 || feed[i].GetChild().GetSummary().GetShortSummary().GetText() != "its short summary" {
		t.Fatalf("the parent's feed draws %v, want the child's bubble with its summary", feed)
	}
}

// TestTheTopbarsTitleReachesTheRosterRow proves the shared columns' other
// half: the roster row wears the title the topbar draws.
func TestTheTopbarsTitleReachesTheRosterRow(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")

	// Act
	ws.ServeUpdate(turnpathtest.VendorTitle("the vendor's title"))

	// Assert
	if row := ws.Row(); !strings.Contains(row.String(), "the vendor's title") {
		t.Fatalf("the roster row %v does not carry the title", row)
	}
}

// TestAStoredSubscriptionIsListedOnTheFooter proves the followings read at
// New reach the children tracker.
func TestAStoredSubscriptionIsListedOnTheFooter(t *testing.T) {
	// Arrange: a state that already holds a subscription between two
	// workspaces.
	const subscriber, followed = "ws-subscriber", "ws-followed"
	d := turnpathtest.NewWith(t, func(deps *turnpath.Deps) {
		deps.State = subscriptions{DB: deps.State, held: []noticestate.WorkspaceSubscription{{
			Subscriber: subscriber, Followed: followed, SubscribedAt: turnpathtest.Epoch,
			Events: noticestate.AllWorkspaceEvents(),
		}}}
		resolve, dir := deps.WorkspaceDir, t.TempDir()
		deps.WorkspaceDir = func(ws ids.WorkspaceID) (string, error) {
			if ws == subscriber || ws == followed {
				return dir, nil
			}
			return resolve(ws)
		}
	})

	home := d.RegisterWorkspace("home")

	// Act: both open.
	d.ListRegistry(func(registry *sidebar.Registry) {
		i := slices.IndexFunc(registry.Workspaces, func(ws workspacestate.Workspace) bool { return ws.ID == home.ID })
		for _, id := range []ids.WorkspaceID{subscriber, followed} {
			listed := registry.Workspaces[i]
			listed.ID, listed.Name = id, strings.TrimPrefix(string(id), "ws-")
			registry.Workspaces = append(registry.Workspaces, listed)
		}
	})
	d.Do("bind the subscriber's footer", func(context.Context) error {
		return d.Path.Footer.SetWorkspaceDir(subscriber, t.TempDir())
	})

	// Assert
	view, _ := d.Path.Footer.Topic(subscriber).Latest()
	rows := view.GetExpanded().GetSubscriptions().GetRows()
	if len(rows) != 1 || rows[0].GetName().GetText() != "followed" {
		t.Fatalf("the subscriber's footer lists the subscriptions %v, want the stored one", rows)
	}
}

// subscriptions is a state client that holds these workspace subscriptions.
type subscriptions struct {
	wsm.DB
	held []noticestate.WorkspaceSubscription
}

func (s subscriptions) WorkspaceSubscriptions(context.Context) ([]noticestate.WorkspaceSubscription, error) {
	return s.held, nil
}

// TestAShellsFooterRowJumpsToTheEntryTheFeedDrew proves feed.Deps.EntryPlaced.
func TestAShellsFooterRowJumpsToTheEntryTheFeedDrew(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.Submit("run it in the background")
	ws.Serve(turnpathtest.MainAgent, turnpathtest.BashStarted("bash-1", "npm test"))

	// Act
	ws.Serve(turnpathtest.MainAgent, turnpathtest.BashDetached("shell-1", "bash-1"))

	// Assert
	rows := ws.Footer().GetExpanded().GetShells().GetRows()
	if len(rows) != 1 || rows[0].GetJump().GetEntry().GetValue() == "" {
		t.Fatalf("the footer's shells are %v, want one whose jump names the entry the feed drew", rows)
	}
	feed, _ := ws.RootFeed()
	if !slices.ContainsFunc(feed, func(row *frontendv1.FeedRow) bool {
		return row.GetId().GetValue() == rows[0].GetJump().GetEntry().GetValue()
	}) {
		t.Fatalf("the jump names %v, which is no row of the feed", rows[0].GetJump())
	}
}

// TestAReadersPageIsReadThroughTheSessions proves the feed's history source is
// the fleet Deps.Sessions built.
func TestAReadersPageIsReadThroughTheSessions(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.Submit("first")
	ws.Answer("one")
	before := d.Told.Count("History.ReadHistory", ws.ID)

	// Act
	d.Do("read the newest page", func(ctx context.Context) error {
		return d.Path.Feed.ReadNewest(ctx, ws.ID)
	})

	// Assert
	if got := d.Told.Count("History.ReadHistory", ws.ID) - before; got != 1 {
		t.Fatalf("the sessions were asked for %d page(s), want one", got)
	}
}

// ---- the faults ----

// TestANetworkFaultStandsOnEverySurfaceUntilItCloses proves the state client
// the views are built with shows them a fault, and the feed the network's.
func TestANetworkFaultStandsOnEverySurfaceUntilItCloses(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	d.JudgesItsOwnWarnings()

	// Act
	ws.ServeUpdate(shimfacts.NetworkUnreachableDiagnostics("no route to host"))

	// Assert
	if got := ws.Shown(); !strings.HasPrefix(got.Footer, "network_fault") || got.Row != "network_fault" {
		t.Fatalf("with the network down the footer shows %s and the row %s, want network_fault on both", got.Footer, got.Row)
	}
	if got := d.Told.Count("Network.FaultOpened", ws.ID); got != 1 {
		t.Fatalf("the network was told of %d opened fault(s), want one", got)
	}
	feedSaid := func(message string) int {
		return len(dlog.FilterRecords(d.Log.Records(), dlog.RecordQuery{Match: func(r dlog.Record) bool {
			return r.Message == message
		}}))
	}
	if got := feedSaid("the feed took a standing network fault"); got != 1 {
		t.Fatalf("the feed took %d network fault(s), want one", got)
	}

	// Act: the network is back.
	ws.ServeUpdate(shimfacts.HealthyDiagnostics())

	// Assert
	if got := ws.Shown(); got.Footer != "idle.ready" || got.Row != "ready" {
		t.Fatalf("with the network back the footer shows %s and the row %s, want idle and ready", got.Footer, got.Row)
	}
	if got := d.Told.Count("Network.FaultClosed", ws.ID); got != 1 {
		t.Fatalf("the network was told of %d closed fault(s), want one", got)
	}
	if got := feedSaid("the connection came back and no connection-failed card was drawn; nothing was retired"); got != 1 {
		t.Fatalf("the feed heard the network fault close %d time(s), want once", got)
	}
}

// TestALoudFaultReachesEveryEmacs proves Deps.LoudFaults is one of the fault
// surfaces.
func TestALoudFaultReachesEveryEmacs(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)

	// Act
	d.Do("fail a deploy", func(ctx context.Context) error {
		_, err := d.Path.State.OpenFault(ctx, faultstate.Fault{Kind: health.KindDeployFailed, Detail: "the build failed", OpenedAt: turnpathtest.Epoch})
		return err
	})

	// Assert
	standing, _ := d.Loud.Topic().Latest()
	if got := standing.GetFaults(); len(got) != 1 {
		t.Fatalf("every Emacs is told the faults %v, want the failed deploy", got)
	}
}

// ---- what a bring-up tells the views ----

// TestABringUpAndAReplacementReachBothStatusSurfaces proves Status.BringingUp
// and Status.Replacing by each surface's own record of the fact, since a
// surface that missed one can still draw the right status off the other.
func TestABringUpAndAReplacementReachBothStatusSurfaces(t *testing.T) {
	tests := []struct {
		name       string
		tell       func(*turnpath.Path) func(ids.WorkspaceID, bool)
		operations []string
	}{
		{"a bring-up", func(p *turnpath.Path) func(ids.WorkspaceID, bool) { return p.BringingUp },
			[]string{"daemon.footer.set_bringing_up", "daemon.sidebar.set_bringing_up"}},
		{"a replacement", func(p *turnpath.Path) func(ids.WorkspaceID, bool) { return p.Replacing },
			[]string{"daemon.footer.set_replacing", "daemon.sidebar.set_replacing"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := turnpathtest.New(t)
			ws := d.RegisterWorkspace("feature")

			// Act: it begins, then it is over.
			for _, underWay := range []bool{true, false} {
				d.Do("tell both surfaces", func(context.Context) error {
					tt.tell(d.Path)(ws.ID, underWay)
					return nil
				})
			}

			// Assert
			for _, operation := range tt.operations {
				if got := dlog.FilterRecords(d.Log.Records(), dlog.RecordQuery{Match: func(r dlog.Record) bool { return r.Operation == operation }}); len(got) != 2 {
					t.Errorf("%d record(s) of %s, want one as it began and one as it ended", len(got), operation)
				}
			}
		})
	}
}

// TestALoadingShimShowsOnTheRowAndTheHeldPrompt proves
// SessionWiring.ShimLoading on both of its surfaces.
func TestALoadingShimShowsOnTheRowAndTheHeldPrompt(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.ServeUpdate(blocked())
	ws.Submit("held")

	// Act
	d.Do("begin a bring-up", func(context.Context) error {
		d.Path.ShimLoading(ws.ID, opentabs.Step{Kind: opentabs.StepStartingSession})
		return nil
	})

	// Assert
	if ws.Row().GetReviving() == nil {
		t.Errorf("the row wears no reviving shimmer while the shim loads")
	}
	if got := ws.Shown().Held; !slices.Equal(got, []string{"held (daemon_held, loading)"}) {
		t.Errorf("the tray holds %q while the shim loads, want the prompt held for the loading", got)
	}
}

// TestAForkIsMadeWhileDeliveriesAreHeld proves SessionWiring.Deliveries is the
// prompt queue.
func TestAForkIsMadeWhileDeliveriesAreHeld(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	during := "never made"

	// Act: a prompt is submitted while the fork is made.
	turn := ids.NewTurnID()
	d.Do("make a fork", func(ctx context.Context) error {
		return d.Path.Deliveries.Exclusively(ctx, ws.ID, "a fork", func(ctx context.Context) error {
			_, err := d.Path.Queue.Submit(ctx, promptqueue.Submission{
				WS: ws.ID, Turn: turn, Said: turnpathtest.Said("meanwhile"),
				Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
			})
			during = string(ws.Running())
			return err
		})
	})

	// Assert
	if during != "" || ws.Running() != turn {
		t.Fatalf("while the fork was made the shim ran %q, and after it %q; want no turn, then %q", during, ws.Running(), turn)
	}
}

// ---- what the watchers' sinks reach ----

// TestWhatAShimServesReachesTheComponentsOutside proves each of the watchers'
// sinks that ends outside the boundary, by one frame that feeds it.
func TestWhatAShimServesReachesTheComponentsOutside(t *testing.T) {
	update := func(u *conversationv1.SessionUpdate) func(*turnpathtest.Workspace) {
		return func(ws *turnpathtest.Workspace) { ws.ServeUpdate(u) }
	}
	tests := []struct {
		name  string
		serve func(ws *turnpathtest.Workspace)
		told  []string
	}{
		{"a cache lapse", update(&conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_CacheLapse{CacheLapse: &conversationv1.SessionCacheLapse{
			LapsesAtMs: turnpathtest.Epoch.UnixMilli(), AfterLapse: &conversationv1.SessionCacheLapse_Ungated{Ungated: &conversationv1.SessionCacheLapseUngated{}},
		}}}), []string{"CacheKeeper.OnCacheLapse"}},
		{"the vendor's title", update(turnpathtest.VendorTitle("a title")), []string{"Summaries.OnVendorTitle"}},
		{"the shim's measurements", func(ws *turnpathtest.Workspace) { ws.ServeMeasurements(&shimv1.ShimMeasurements{}) },
			[]string{"Measurements.FoldShimMeasurements"}},
		{"a permission ask", func(ws *turnpathtest.Workspace) {
			ws.Submit("read it")
			ws.Serve(turnpathtest.MainAgent, turnpathtest.PermissionAsked("permission-1", "Claude wants to read a file"))
		}, []string{"Edges.NeedsInput", "MergeAsks.OnPermission", "Attention.Notify"}},
		{"a question", func(ws *turnpathtest.Workspace) {
			ws.Submit("ask me")
			ws.Serve(turnpathtest.MainAgent, turnpathtest.QuestionAsked("question-1", "Which one?"))
		}, []string{"Edges.NeedsInput", "MergeAsks.OnQuestion", "Attention.Notify"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := turnpathtest.New(t)
			ws := d.OpenWorkspace("feature")

			// Act
			tt.serve(ws)

			// Assert
			for _, edge := range tt.told {
				if got := d.Told.Count(edge, ws.ID); got != 1 {
					t.Errorf("%s was told %d time(s), want once", edge, got)
				}
			}
		})
	}
}

// TestASessionsCommandsAreMarkedInAPrompt proves the one catalog table is the
// watchers' sink and the feed's source both.
func TestASessionsCommandsAreMarkedInAPrompt(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.ServeUpdate(&conversationv1.SessionUpdate{Update: &conversationv1.SessionUpdate_CommandCatalog{CommandCatalog: catalogtest.Named("deploy")}})

	// Act
	ws.Submit("/deploy now")

	// Assert
	feed, _ := ws.RootFeed()
	if len(feed) != 1 || len(feed[0].GetUserPrompt().GetCommands()) != 1 {
		t.Fatalf("the feed draws %v, want the prompt with its command marked", feed)
	}
}

// TestARejectedCredentialOpensTheLogin proves the watchers' footer sink also
// asks the topbar for the login.
func TestARejectedCredentialOpensTheLogin(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	d.JudgesItsOwnWarnings()
	ws.Submit("first")

	// Act
	ws.Fail(&conversationv1.AgentFailure{Failure: &conversationv1.AgentFailure_ApiRequestFailed{ApiRequestFailed: &conversationv1.ApiRequestFailed{
		Kind: &conversationv1.ApiRequestFailed_AuthenticationFailed{AuthenticationFailed: &conversationv1.ApiAuthenticationFailed{}},
	}}})

	// Assert
	if ws.Topbar().GetAccount().GetSignInRequest() == nil {
		t.Fatalf("the topbar's account %v asks for no login", ws.Topbar().GetAccount())
	}
}

// TestASessionComingUpIsTold proves SessionWiring.SessionUp reaches the
// lifecycle sink.
func TestASessionComingUpIsTold(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)

	// Act
	ws := d.OpenWorkspace("feature")

	// Assert
	if got := d.Told.Count("CacheKeeper.SessionUp", ws.ID); got != 1 {
		t.Errorf("the cache keeper was told of %d session(s) up, want one", got)
	}
}

// atColdGate composes the turn path with sessions that stand at a cold gate
// while GATED.
func atColdGate(t *testing.T, gated *atomic.Bool) *turnpathtest.Driver {
	return turnpathtest.NewWith(t, func(deps *turnpath.Deps) {
		build := deps.Sessions
		deps.Sessions = func(wiring turnpath.SessionWiring) (turnpath.Sessions, error) {
			sessions, err := build(wiring)
			sessions.ColdGate = func(ids.WorkspaceID) (string, promptqueue.GateState) {
				if gated.Load() {
					return "the cache is cold", promptqueue.GateStanding
				}
				return "", promptqueue.GateNone
			}
			return sessions, err
		}
	})
}

// TestAPromptWaitingAtTheColdGateGoesOnceTheGateIsGone proves
// SessionWiring.ColdGateChanged reaches the lifecycle sink.
func TestAPromptWaitingAtTheColdGateGoesOnceTheGateIsGone(t *testing.T) {
	// Arrange: a notice, which waits the gate out.
	var gated atomic.Bool
	gated.Store(true)
	d := atColdGate(t, &gated)
	ws := d.OpenWorkspace("feature")
	turn, did := ws.SubmitAs("a notice", func(s *promptqueue.Submission) {
		s.Origin = conversationv1.PromptOrigin_PROMPT_ORIGIN_WORKSPACE_NOTICE
	})
	if !did.Parked() || ws.Running() != "" {
		t.Fatalf("at the gate the notice was answered %+v and the shim runs %q; want it parked and no turn", did, ws.Running())
	}

	// Act
	gated.Store(false)
	d.Do("the gate is gone", func(context.Context) error {
		d.Path.ColdGateChanged(ws.ID)
		return nil
	})

	// Assert
	if got := ws.Running(); got != turn {
		t.Fatalf("with the gate gone the shim runs %q, want the notice's turn, %q", got, turn)
	}
}

// TestTheHostViewIsPublishedAtALinksEdgeAndAtAnEdits proves both ends of
// Deps.PublishHost: the lifecycle sink's, at a link's attachment, and the
// queue's, at a held prompt's edit.
func TestTheHostViewIsPublishedAtALinksEdgeAndAtAnEdits(t *testing.T) {
	// Arrange
	const edge = "Deps.PublishHost"
	d := turnpathtest.New(t)

	// Act, Assert: the session's link attaches.
	ws := d.OpenWorkspace("feature")
	attached := d.Told.Count(edge, ws.ID)
	if attached != 1 {
		t.Fatalf("the host view was published %d time(s) at the link's attachment, want one", attached)
	}

	// Act, Assert: a held prompt is opened for editing.
	ws.Submit("first")
	held := ws.Submit("second")
	before := d.Told.Count(edge, ws.ID)
	d.Do("edit the held prompt", func(ctx context.Context) error {
		return d.Path.Queue.BeginEdit(ctx, ws.ID, held, func() bool { return true })
	})
	if got := d.Told.Count(edge, ws.ID) - before; got != 1 {
		t.Fatalf("the host view was published %d time(s) as the edit began, want one", got)
	}
}

// ---- what a turn tells the components outside ----

// TestOneWholeTurnTellsEveryComponentOutside proves, by one turn from its
// submission to its end, every edge of the queue, the footer, the feed, the
// roster and the lifecycle sink that a turn raises.
func TestOneWholeTurnTellsEveryComponentOutside(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	before := map[string]int{}
	// told is each edge the turn raises, and how often: 0 is at least once,
	// for an edge raised once per change of what it carries.
	told := map[string]int{
		"Edges.TurnStarted": 1, "Edges.TurnEnded": 1,
		"TurnBanners.OnTurnEnded": 1, "Commits.TurnClosed": 1,
		"CacheKeeper.TurnClosed": 1, "CacheKeeper.SessionFree": 1, "CacheKeeper.ShimHoldChanged": 0,
		"Deps.TurnEnded": 1, "Deps.FellFree": 1, "Deps.TurnSpent": 1,
		"WithheldStandDowns.RetryWithheld": 0,
		"Answers.AnswerProse":              0, "Answers.TurnAnswered": 1, "Answers.TurnEnded": 1,
		"FeedSources.AnswerSettled": 1, "ResponseLinks.AddResponseLinks": 1,
		"RosterWrites.Result": 0, "RosterWrites.StatusChange": 0,
	}
	for edge := range told {
		before[edge] = d.Told.Count(edge, ws.ID)
	}

	// Act
	ws.Submit("first")
	ws.Answer("See https://example.com/result for the result.")

	// Assert
	for edge, want := range told {
		if got := d.Told.Count(edge, ws.ID) - before[edge]; got == 0 || (want != 0 && got != want) {
			t.Errorf("the turn told %s %d time(s), want %d (0 is at least once)", edge, got, want)
		}
	}
	if got := d.Told.Count("Submissions.CountPromptSubmitted", ""); got != 1 {
		t.Errorf("%d submission(s) were counted, want one", got)
	}
}

// TestAnAccountsUsageIsKept proves footer.WithAccountUsageSink.
func TestAnAccountsUsageIsKept(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")

	// Act
	ws.ServeUpdate(ratelimittest.Update(ratelimittest.Figured(
		ratelimittest.Allowed(ratelimittest.SevenDay()), 53, turnpathtest.Epoch.Add(24*time.Hour).UnixMilli())))

	// Assert
	if got := d.Told.Count("Deps.KeepAccountUsage", ""); got != 1 {
		t.Fatalf("the account's usage was kept %d time(s), want once", got)
	}
}

// TestAKeptAccountsUsageIsDrawnFromTheFirstView proves the usages New reads
// reach the footer (footer.WithAccountUsages).
func TestAKeptAccountsUsageIsDrawnFromTheFirstView(t *testing.T) {
	// Arrange: an earlier daemon kept the account's week.
	d := turnpathtest.NewWith(t, func(deps *turnpath.Deps) {
		if err := deps.State.SetAccountUsage(t.Context(), accountstate.AccountUsage{
			ConfigDir: turnpathtest.ConfigDir, ObservedAt: turnpathtest.Epoch,
			Weekly: &accountstate.AllowanceFigures{
				Utilization: 0.53, ResetsAtS: turnpathtest.Epoch.Add(24 * time.Hour).Unix(), Verdict: accountstate.VerdictAllowed,
			},
		}); err != nil {
			t.Fatal(err)
		}
	})

	// Act
	ws := d.OpenWorkspace("feature")

	// Assert
	usage := ws.Footer().GetStrip().GetStatus().GetIdle().GetActivity().GetUsage().GetFigures()
	if got := usage.GetWeekly().GetOverall().GetUtilization(); got != 0.53 {
		t.Fatalf("the footer draws %v of the week used, want the kept 0.53", got)
	}
}

// TestTheRostersVisibilityIsKeptAndCounted proves the roster's visibility sink
// and its telemetry.
func TestTheRostersVisibilityIsKeptAndCounted(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)

	// Act
	ws := d.OpenWorkspace("feature")

	// Assert
	if d.Told.Count("RosterWrites.Visibility", ws.ID) == 0 {
		t.Error("no visibility of the workspace was kept")
	}
	if d.Told.Count("VisibilityTelemetry.SetVisibilityCounts", "") == 0 {
		t.Error("no visibility was counted")
	}
}

// TestLookingAtAFinishedTurnIsKept proves the roster's viewed sink.
func TestLookingAtAFinishedTurnIsKept(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	ws.Submit("first")
	ws.Answer("one")

	// Act
	d.Do("interact with the workspace", func(context.Context) error {
		d.Path.Sidebar.SetInteracted(ws.ID, d.Clock.Now())
		return nil
	})

	// Assert
	if d.Told.Count("RosterWrites.Viewed", ws.ID) == 0 {
		t.Error("the look at the finished turn was not kept")
	}
}

// TestAMergesLabelInItsQueueIsKept proves the roster's queue label sink.
func TestAMergesLabelInItsQueueIsKept(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")

	// Act
	d.Do("have the queue test the merge", func(ctx context.Context) error {
		record, err := d.DB.Workspace(ctx, ws.ID)
		if err != nil {
			return err
		}
		d.Path.Sidebar.SetMerge(ws.ID, footer.MergeFacts{State: "queued", QueuedAt: d.Clock.Now(), Step: footer.StepEnqueued, QueuePlace: 1, QueueWaiting: 1})
		d.Path.Sidebar.SetMergeQueue(mergestate.RepoKey(record.Repo), sidebar.MergeQueue{
			Repository: record.Repo, Line: []sidebar.QueueEntry{{Workspace: ws.ID, Batch: sidebar.BatchRunning}},
		})
		return nil
	})

	// Assert
	kept := d.Told.Of("RosterWrites.QueueLabel", ws.ID)
	if len(kept) != 1 {
		t.Fatalf("%d labels were kept, want the one the queue gave the merge", len(kept))
	}
	if label, _ := kept[0].(*workspacestate.QueueLabel); label == nil || label.Word == "" || !label.Since.Equal(d.Clock.Now()) {
		t.Fatalf("the label kept is %+v, want the row's word from now", label)
	}
}

// TestAHeldPromptsVerdictIsTimed proves the queue's Verdicts and Stages: the
// one call of the judge a held prompt makes is told to both.
func TestAHeldPromptsVerdictIsTimed(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	d.Judge.Rules(classifier.Verdict{Route: classifier.RouteQueue, Reason: "it waits", Process: classifier.ProcessCold})
	ws := d.OpenWorkspace("feature")
	ws.Submit("first")

	// Act
	ws.Submit("second")

	// Assert
	if got := d.Told.Of("Verdicts.ObserveVerdict", ""); !slices.Equal(got, []any{classifier.ProcessCold}) {
		t.Errorf("the verdicts timed are of %v, want the one cold process", got)
	}
	if got := d.Told.Of("Stages.ObservePromptStage", ""); !slices.Contains(got, any(promptstage.Classify)) {
		t.Errorf("the stages timed are %v, want the classifier's among them", got)
	}
}

// ---- what the queue asks of the sessions ----

// TestASettingsPickStartsAShimAsAVisit proves the queue's Revive and
// SettingsStarted.
func TestASettingsPickStartsAShimAsAVisit(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.RegisterWorkspace("feature")

	// Act
	d.Do("pick a setting", func(ctx context.Context) error {
		return d.Path.Queue.ReviveForSettings(ctx, ws.ID)
	})

	// Assert
	for _, edge := range []string{"Sessions.Revive", "CacheKeeper.SettingsVisitStarted"} {
		if got := d.Told.Count(edge, ws.ID); got != 1 {
			t.Errorf("%s was told %d time(s), want once", edge, got)
		}
	}
}

// TestAServingSessionAccountsForTheResumptionOwed proves the queue's
// Resumptions.
func TestAServingSessionAccountsForTheResumptionOwed(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)

	// Act
	ws := d.OpenWorkspace("feature")

	// Assert
	want := promptqueue.ResumeReport{Kind: promptqueue.ResumeNotNow, Text: "nothing is owed"}
	if got := d.Told.Of("Observers.Resumptions", ws.ID); !slices.Contains(got, any(want)) {
		t.Fatalf("the resumptions were told %v, want %v among them", got, want)
	}
}

// TestABouncesEndRetriesTheStandDownItDeferred proves the queue's BounceEnded.
func TestABouncesEndRetriesTheStandDownItDeferred(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	before := d.Told.Count("WithheldStandDowns.RetryWithheld", ws.ID)
	ran := false

	// Act
	d.Do("bounce the workspace", func(ctx context.Context) error {
		_, err := d.Path.Queue.RequestBounce(ctx, ws.ID, bounce.Request{
			Reason: "a test", Run: func(context.Context, ids.WorkspaceID) error { ran = true; return nil },
		})
		return err
	})

	// Assert
	if got := d.Told.Count("WithheldStandDowns.RetryWithheld", ws.ID) - before; !ran || got != 1 {
		t.Fatalf("the bounce ran: %v, and retried the stand-down %d time(s); want it run and retried once", ran, got)
	}
}

// TestAShimsReplacementWaitsForARestartSlot proves the queue's RestartSlots.
func TestAShimsReplacementWaitsForARestartSlot(t *testing.T) {
	// Arrange: another workspace holds the only slot.
	slots := startslots.New(1)
	d := turnpathtest.NewWith(t, func(deps *turnpath.Deps) { deps.RestartSlots = slots })
	ws := d.OpenWorkspace("feature")
	release, ok := slots.TryAcquire("another")
	if !ok {
		t.Fatal("a new pool has no free slot")
	}
	ran := false

	// Act, Assert: the replacement waits.
	d.Do("replace the shim", func(ctx context.Context) error {
		_, err := d.Path.Queue.RequestBounce(ctx, ws.ID, bounce.Request{
			Reason: "a test", ReplacesShim: true, Run: func(context.Context, ids.WorkspaceID) error { ran = true; return nil },
		})
		return err
	})
	if ran {
		t.Fatal("the replacement ran with every restart slot held")
	}

	// Act, Assert: a slot frees.
	d.Do("free the slot", func(context.Context) error { release(); return nil })
	if !ran {
		t.Fatal("the replacement never ran once a restart slot freed")
	}
}

// TestAPromptADrainHoldsIsNotedAsARefusal proves the queue's DrainRefusals and
// that it reads the lease through Sessions.State.
func TestAPromptADrainHoldsIsNotedAsARefusal(t *testing.T) {
	// Arrange
	d := turnpathtest.New(t)
	ws := d.OpenWorkspace("feature")
	d.Do("drain the workspace", func(ctx context.Context) error {
		if err := d.DB.PutDrainSchedule(ctx, deploystate.DrainSchedule{
			Reason: "deploy", Deadline: turnpathtest.Epoch.Add(time.Hour), SetAt: turnpathtest.Epoch,
		}); err != nil {
			return err
		}
		_, err := d.DB.AcquireLease(ctx, ws.ID, sessionstate.HolderDrain, sessionstate.PolicyHold)
		return err
	})

	// Act
	ws.Submit("held")

	// Assert
	if got := d.Told.Count("DrainRefusals.NoteRefusal", ws.ID); got != 1 {
		t.Fatalf("%d refusal(s) were noted, want one", got)
	}
}

// TestAPromptIsRefusedAtTheColdGate proves the queue's ColdGate.
func TestAPromptIsRefusedAtTheColdGate(t *testing.T) {
	// Arrange
	var gated atomic.Bool
	gated.Store(true)
	d := atColdGate(t, &gated)
	ws := d.OpenWorkspace("feature")

	// Act
	var refused error
	d.Do("submit a prompt at the gate", func(ctx context.Context) error {
		_, refused = d.Path.Queue.Submit(ctx, promptqueue.Submission{
			WS: ws.ID, Turn: ids.NewTurnID(), Said: turnpathtest.Said("asks"),
			Origin: conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT,
		})
		return nil
	})

	// Assert: the refusal says what the gate says, and no turn starts.
	var gate *promptqueue.ColdGateRefusal
	if !errors.As(refused, &gate) || gate.Detail != "the cache is cold" || ws.Running() != "" {
		t.Fatalf("at a standing gate the prompt was answered %v and the shim runs %q; want the gate's own refusal and no turn", refused, ws.Running())
	}
}

// watched records every lock registered with it.
type watched struct {
	mu    sync.Mutex
	locks []string
}

func (w *watched) Watch(_ *lockwatch.Mutex, lock string, _ ids.WorkspaceID, _ dlog.Logger) func() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.locks = append(w.locks, lock)
	return func() {}
}

// TestEveryPartsHotLocksAreWatched proves Deps.Stalls reaches the view
// resolvers, the watchers and the queue.
func TestEveryPartsHotLocksAreWatched(t *testing.T) {
	// Arrange
	stalls := &watched{}
	d := turnpathtest.NewWith(t, func(deps *turnpath.Deps) { deps.Stalls = stalls })

	// Act
	d.OpenWorkspace("feature").Submit("first")

	// Assert
	stalls.mu.Lock()
	defer stalls.mu.Unlock()
	for _, part := range []string{"footer.", "topbar.", "sidebar.", "feed.", "sessionwatcher.", "promptqueue."} {
		if !slices.ContainsFunc(stalls.locks, func(lock string) bool { return strings.HasPrefix(lock, part) }) {
			t.Errorf("no lock of %s is watched: %q", part, stalls.locks)
		}
	}
}

// ---- the reads New makes of the state client ----

// failingReads is a state client whose boot reads fail with the error set.
type failingReads struct {
	wsm.DB
	usages, subscriptions error
}

func (f failingReads) AccountUsages(ctx context.Context) ([]accountstate.AccountUsage, error) {
	if f.usages != nil {
		return nil, f.usages
	}
	return f.DB.AccountUsages(ctx)
}

func (f failingReads) WorkspaceSubscriptions(ctx context.Context) ([]noticestate.WorkspaceSubscription, error) {
	if f.subscriptions != nil {
		return nil, f.subscriptions
	}
	return f.DB.WorkspaceSubscriptions(ctx)
}

func TestAFailedReadOfTheStateEndsTheComposition(t *testing.T) {
	refusal := errors.New("the state would not be read")
	tests := []struct {
		name  string
		state failingReads
		want  string
	}{
		{"the account usages", failingReads{usages: refusal}, "zettel: read the kept account usage: "},
		{"the workspace subscriptions", failingReads{subscriptions: refusal}, "zettel: read the stored workspace subscriptions: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			deps := turnpathtest.Deps(t)
			tt.state.DB = deps.State
			deps.State = tt.state

			// Act
			path, err := turnpath.New(deps)

			// Assert
			if path != nil || !errors.Is(err, refusal) || !strings.HasPrefix(err.Error(), tt.want) {
				t.Fatalf("New = %v, %v; want no path and %q wrapping the state's own error", path, err, tt.want)
			}
		})
	}
}
