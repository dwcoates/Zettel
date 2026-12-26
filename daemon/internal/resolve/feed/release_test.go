package feed

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/resolve/holds"
	"zettel/daemon/internal/sessionwatcher"
)

// state is stateOf for a test that has not released WS, which panics when it
// has: a test reads a state it knows is there.
func (r *resolver) state(ws ids.WorkspaceID) *wsState {
	s, ok := r.stateOf(ws)
	if !ok {
		panic("feed: the test asked for the state of a released workspace")
	}
	return s
}

// keptAfterRelease is the resolver's fields keyed by workspace that a release
// leaves holding it, each with why.
var keptAfterRelease = map[string]string{
	"released":    "the mark that it was released",
	"names":       "its display name, which other workspaces' rows are drawn with",
	"hostAsks":    "the ask that stood, which an Emacs still attached draws in its host view",
	"pullTargets": "the repository its references link into, which a late sent prompt's row is drawn with",
	"pullUnowned": "that its account has no owner for that repository, the other half of pullTargets",
}

// keyedOtherwise is the resolver's maps with another key than a workspace,
// each with how a release empties it of one.
var keyedOtherwise = map[string]string{
	"tokens":     "by token: each names its workspace, and the workspace's go",
	"deliveries": "by delivery id: each row names its workspace, and the workspace's rows go (releaseDeliveries)",
}

// resolverField answers field I of R, writable though it is unexported.
func resolverField(r *resolver, i int) reflect.Value {
	field := reflect.ValueOf(r).Elem().Field(i)
	return reflect.NewAt(field.Type(), field.Addr().UnsafePointer()).Elem()
}

// tablesHolding names every table of R that holds WS: the workspace-keyed
// fields by their key, the others by the workspace their values name. Called
// with nothing else using R.
func tablesHolding(r *resolver, ws ids.WorkspaceID) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	resolverType := reflect.TypeFor[resolver]()
	for i := range resolverType.NumField() {
		field, name := resolverField(r, i), resolverType.Field(i).Name
		holds := false
		if table, ok := field.Addr().Interface().(*sync.Map); ok {
			_, holds = table.Load(ws)
		} else if field.Kind() == reflect.Map && field.Type().Key() == reflect.TypeOf(ws) {
			holds = field.MapIndex(reflect.ValueOf(ws)).IsValid()
		}
		if holds && keptAfterRelease[name] == "" {
			out = append(out, name)
		}
	}
	for _, token := range r.tokens {
		if token.ws == ws {
			out = append(out, "tokens")
			break
		}
	}
	for _, d := range r.deliveries {
		if deliveryNames(d, ws) {
			out = append(out, "deliveries")
			break
		}
	}
	return out
}

// deliveryNames reports whether a row of WS is remembered against D.
func deliveryNames(d *peerDelivery, ws ids.WorkspaceID) bool {
	for _, refs := range []map[deliveryRowRef]bool{d.sends, d.peers} {
		for ref := range refs {
			if ref.ws == ws {
				return true
			}
		}
	}
	return false
}

// drawnWorkspace is twoWorkspaces whose test workspace has filled every table
// a session, a reader and the daemon's facts fill.
func drawnWorkspace(t *testing.T) *harness {
	t.Helper()
	h := twoWorkspaces(t)
	h.resolver.deps.ResponseLinks = &fakeResponseLinks{}
	h.resolver.SetPullTarget(testWorkspace, &pullrefs.Target{Owner: "acme", Repo: "webapp"})
	h.deliverPrompt("turn-1", "why?")
	h.openTwoQuestionAsk()
	h.send(settledResponse("unit-1", "see https://example.com/a"))
	h.resolver.SetHeldPrompts(testWorkspace, []promptstate.HeldPrompt{standingHold("turn-2", "next", 0)}, false)
	h.peerSend(testWorkspace, "send-1", "review-bot", "d-1")
	h.openPage(rootFeed(), "reader-1")
	return h
}

// assertNothingHeld fails when H's resolver holds anything for WS.
func (h *harness) assertNothingHeld(ws ids.WorkspaceID) {
	h.t.Helper()
	if left := tablesHolding(h.resolver, ws); len(left) != 0 {
		h.t.Fatalf("%v still hold %s after its release", left, ws)
	}
}

// drainingState answers the state WS's open tails keep after its release.
func (h *harness) drainingState(ws ids.WorkspaceID) *wsState {
	h.t.Helper()
	h.resolver.mu.Lock()
	defer h.resolver.mu.Unlock()
	mark, ok := h.resolver.releasedMark(ws)
	if !ok {
		h.t.Fatalf("%s was not released", ws)
	}
	return mark.draining
}

func TestAReleaseWithNoTailDropsEverythingAtOnce(t *testing.T) {
	// Arrange.
	h := drawnWorkspace(t)
	filled := strings.Join(tablesHolding(h.resolver, testWorkspace), " ")
	for _, table := range []string{"workspaces", "primes", "loggers", "held", "pullKnown", "responseLinksSeen", "tokens", "deliveries"} {
		if !strings.Contains(filled, table) {
			t.Fatalf("tables filled = %s, want %s among them", filled, table)
		}
	}

	// Act.
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Assert.
	h.assertNothingHeld(testWorkspace)
	if h.drainingState(testWorkspace) != nil {
		t.Fatal("a workspace with no tail open kept its state")
	}
	if !h.hasRecord("info", opRelease) {
		t.Fatalf("records = %+v, want the release recorded", h.records())
	}
}

// TestAReleaseClearsEveryWorkspaceKeyedTable fails on a workspace-keyed map
// added to the resolver that the release does not clear: each is given an
// entry for the workspace by reflection, whatever fills it in production.
func TestAReleaseClearsEveryWorkspaceKeyedTable(t *testing.T) {
	// Arrange.
	h := drawnWorkspace(t)
	r := h.resolver
	workspace := reflect.ValueOf(testWorkspace)
	resolverType := reflect.TypeFor[resolver]()
	r.mu.Lock()
	for i := range resolverType.NumField() {
		field, name := resolverField(r, i), resolverType.Field(i).Name
		if table, ok := field.Addr().Interface().(*sync.Map); ok {
			if _, holds := table.Load(testWorkspace); !holds && keptAfterRelease[name] == "" {
				t.Errorf("the table %s holds nothing of the workspace; have drawnWorkspace fill it, so its release is proven", name)
			}
			continue
		}
		if field.Kind() != reflect.Map {
			continue
		}
		if field.Type().Key() != workspace.Type() {
			if keyedOtherwise[name] == "" {
				t.Errorf("the map %s is new and keyed by no workspace; say in keyedOtherwise how a release empties it of one", name)
			}
			continue
		}
		if field.IsNil() {
			field.Set(reflect.MakeMap(field.Type()))
		}
		if !field.MapIndex(workspace).IsValid() {
			field.SetMapIndex(workspace, reflect.Zero(field.Type().Elem()))
		}
	}
	r.mu.Unlock()

	// Act.
	r.ReleaseWorkspace(testWorkspace)

	// Assert.
	h.assertNothingHeld(testWorkspace)
}

func TestAWorkspaceNeverDrawnIsReleased(t *testing.T) {
	// Arrange.
	h := newHarness(t)

	// Act.
	h.resolver.ReleaseWorkspace(otherWorkspace)

	// Assert.
	h.assertNothingHeld(otherWorkspace)
	if !h.resolver.isReleased(otherWorkspace) {
		t.Fatal("the workspace was not marked released")
	}
}

func TestASecondReleaseHoldsNothingToDrop(t *testing.T) {
	// Arrange.
	h := drawnWorkspace(t)
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Assert.
	h.assertNothingHeld(testWorkspace)
	if !h.hasRecord("debug", opRelease) {
		t.Fatalf("records = %+v, want the second release recorded", h.records())
	}
}

func TestAReleaseLeavesTheDurableRowsRecorded(t *testing.T) {
	// Arrange.
	store := newFakeDurableRows()
	first, _ := daemonOver(t, store)
	first.UpsertDurable(testWorkspace, rootFeed(), mergeHeadRow("landed"))
	want := feedRows(first, rootFeed())

	// Act.
	first.ReleaseWorkspace(testWorkspace)

	// Assert: the serving daemon draws them from the record.
	second, _ := daemonOver(t, store)
	if got := feedRows(second, rootFeed()); len(store.cleared) != 0 || len(got) != 1 || !proto.Equal(got[0], want[0]) {
		t.Fatalf("cleared = %v, rows = %+v; want the record kept and %+v drawn", store.cleared, got, want)
	}
}

func TestAReleaseStopsTheStallWindowsAndClosesNoFault(t *testing.T) {
	// Arrange: one fold went silent and raised its fault, and another is open.
	h := newHarness(t)
	h.deliverPrompt("turn-1", "why?")
	h.streamProse("unit-1", "Because")
	h.clock.Advance(DefaultAnswerStall)
	h.streamProse("unit-2", "And")
	if len(h.faults.standing()) != 1 || len(h.clock.Armed()) == 0 {
		t.Fatalf("faults = %+v, window = %v; want one standing and one armed", h.faults.standing(), h.clock.Armed())
	}

	// Act.
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Assert.
	if len(h.clock.Armed()) != 0 {
		t.Fatal("a stall window is still armed after the release")
	}
	if len(h.faults.standing()) != 1 {
		t.Fatalf("faults = %+v, want the standing fault left to the serving daemon", h.faults.standing())
	}
}

// openTail opens the root feed's page and a tail pinned to it, answering its
// rows and the tail's end.
func (h *harness) openTail(reader testReader) (<-chan *frontendv1.FeedRow, context.CancelFunc) {
	h.t.Helper()
	_, token := h.openPage(rootFeed(), reader)
	ctx, cancel := context.WithCancel(context.Background())
	h.t.Cleanup(cancel)
	tail, err := h.resolver.Tail(ctx, testWorkspace, rootFeed(), token)
	if err != nil {
		h.t.Fatalf("Tail: %v", err)
	}
	return tailRows(ctx, tail), cancel
}

// endTail ends a tail and answers what it still streamed, once it is over.
func endTail(rows <-chan *frontendv1.FeedRow, cancel context.CancelFunc) []*frontendv1.FeedRow {
	cancel()
	var out []*frontendv1.FeedRow
	for row := range rows {
		out = append(out, row)
	}
	return out
}

func TestAReleasedWorkspacesStateGoesWithItsLastTail(t *testing.T) {
	// Arrange.
	h := drawnWorkspace(t)
	first, endFirst := h.openTail("reader-1")
	second, endSecond := h.openTail("reader-2")

	// Act.
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Assert: only the state the tails follow is left, and it goes with the
	// second of them, neither having been sent a thing.
	h.assertNothingHeld(testWorkspace)
	if h.drainingState(testWorkspace) == nil {
		t.Fatal("the state went while two tails followed it")
	}
	if sent := endTail(first, endFirst); len(sent) != 0 {
		t.Fatalf("the first tail was sent %+v, want nothing", sent)
	}
	if h.drainingState(testWorkspace) == nil {
		t.Fatal("the state went while a tail still followed it")
	}
	if sent := endTail(second, endSecond); len(sent) != 0 {
		t.Fatalf("the second tail was sent %+v, want nothing", sent)
	}
	if h.drainingState(testWorkspace) != nil {
		t.Fatal("the state outlived its last tail")
	}
}

func TestAReleasedWorkspacesTailIsHandedWhatTheQuietGateHeld(t *testing.T) {
	// Arrange: a row is held back from the tail when the release comes.
	h := newHarness(t)
	gate := h.quietGate()
	rows, _ := h.openTail("reader-1")
	gate.Set(true)
	h.deliverPrompt("turn-1", "while the lid is closed")
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	gate.Set(false)

	// Assert.
	if got := (<-rows).GetId().GetValue(); got != h.promptRowID("turn-1") {
		t.Fatalf("row = %q, want the held prompt's", got)
	}
}

// lateCall is one call made for a workspace after its release.
type lateCall struct {
	name string
	call func(r *resolver, ws ids.WorkspaceID)
}

// assertLateCalls makes each of CALLS after a release and asserts one record
// at LEVEL naming the call, and nothing rebuilt.
func assertLateCalls(t *testing.T, level string, calls []lateCall) {
	t.Helper()
	for _, tt := range calls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := drawnWorkspace(t)
			h.resolver.ReleaseWorkspace(testWorkspace)
			before := len(h.records())

			// Act.
			tt.call(h.resolver, testWorkspace)

			// Assert.
			var refused []dlog.Record
			for _, record := range h.records()[before:] {
				if record.Operation == opRelease {
					refused = append(refused, record)
				}
			}
			if len(refused) != 1 || refused[0].Level != level {
				t.Fatalf("records = %+v, want one refusal at %s", refused, level)
			}
			if call, _ := refused[0].Context["call"].(string); call == "" || call == "unknown" {
				t.Fatalf("refusal = %+v, want the call named", refused[0])
			}
			h.assertNothingHeld(testWorkspace)
		})
	}
}

func TestALateSessionFrameIsAnErrorAndDrawsNothing(t *testing.T) {
	agent := mainAgent()
	assertLateCalls(t, "error", []lateCall{
		{"OnTurnOpened", func(r *resolver, ws ids.WorkspaceID) { r.OnTurnOpened(ws, "turn-9") }},
		{"OnPrompt", func(r *resolver, ws ids.WorkspaceID) { r.OnPrompt(ws, agent, &conversationv1.AgentPrompt{}, nil) }},
		{"OnPeerMessage", func(r *resolver, ws ids.WorkspaceID) { r.OnPeerMessage(ws, &conversationv1.PeerMessage{}, nil, nil) }},
		{"OnPromptRetired", func(r *resolver, ws ids.WorkspaceID) { r.OnPromptRetired(ws, &conversationv1.AgentPrompt{}) }},
		{"OnPeerMessageRetired", func(r *resolver, ws ids.WorkspaceID) { r.OnPeerMessageRetired(ws, &conversationv1.PeerMessage{}) }},
		{"OnApiErrorRetired", func(r *resolver, ws ids.WorkspaceID) {
			r.OnApiErrorRetired(ws, agent, &conversationv1.ApiRequestFailed{}, nil)
		}},
		{"OnActivity", func(r *resolver, ws ids.WorkspaceID) {
			r.OnActivity(ws, agent, settledResponse("unit-9", "late"), nil, nil)
		}},
		{"OnQuestion", func(r *resolver, ws ids.WorkspaceID) {
			r.OnQuestion(ws, agent, &conversationv1.AgentQuestion{}, nil, nil)
		}},
		{"OnPermission", func(r *resolver, ws ids.WorkspaceID) {
			r.OnPermission(ws, agent, &conversationv1.AgentPermission{}, nil, nil)
		}},
		{"OnContextCut", func(r *resolver, ws ids.WorkspaceID) {
			r.OnContextCut(ws, agent, &conversationv1.ContextCut{}, nil, nil, nil)
		}},
		{"OnApiError", func(r *resolver, ws ids.WorkspaceID) {
			r.OnApiError(ws, agent, &conversationv1.ApiRequestFailed{}, nil, nil)
		}},
		{"OnResponseRevision", func(r *resolver, ws ids.WorkspaceID) {
			r.OnResponseRevision(ws, agent, &conversationv1.AgentResponseRevision{})
		}},
		{"OnAgentTerminal", func(r *resolver, ws ids.WorkspaceID) { r.OnAgentTerminal(ws, agent, nil, nil, nil, nil) }},
		{"OnDetachedWork", func(r *resolver, ws ids.WorkspaceID) {
			r.OnDetachedWork(ws, agent, &conversationv1.AgentDetachedWork{}, nil, nil)
		}},
		{"OnStandingWork", func(r *resolver, ws ids.WorkspaceID) { r.OnStandingWork(ws, &conversationv1.AgentDetachedWork{}) }},
		{"OnBash", func(r *resolver, ws ids.WorkspaceID) { r.OnBash(ws, nil, &conversationv1.AgentBash{}) }},
		{"OnLiveWorkChanged", func(r *resolver, ws ids.WorkspaceID) { r.OnLiveWorkChanged(ws, sessionwatcher.LiveWorkSet{}) }},
		{"OnSessionUpdate", func(r *resolver, ws ids.WorkspaceID) { r.OnSessionUpdate(ws, &conversationv1.SessionUpdate{}) }},
		{"OnSessionStarted", func(r *resolver, ws ids.WorkspaceID) { r.OnSessionStarted(ws, &conversationv1.SessionStarted{}) }},
		{"OnHistoryPage", func(r *resolver, ws ids.WorkspaceID) { r.OnHistoryPage(ws, agent, &conversationv1.HistoryPage{}) }},
	})
}

func TestALateDaemonCallIsIgnored(t *testing.T) {
	turns := []ids.TurnID{"turn-1"}
	row := func() *frontendv1.FeedRow { return mergeHeadRow("late") }
	assertLateCalls(t, "debug", []lateCall{
		{"SetAccount", func(r *resolver, ws ids.WorkspaceID) { r.SetAccount(ws, "someone") }},
		{"SetHeldPrompts", func(r *resolver, ws ids.WorkspaceID) { r.SetHeldPrompts(ws, nil, false) }},
		{"FoldHeldPrompts", func(r *resolver, ws ids.WorkspaceID) { r.FoldHeldPrompts(ws, nil, false, holds.Fold{}) }},
		{"SetEditing", func(r *resolver, ws ids.WorkspaceID) { r.SetEditing(ws, "turn-1") }},
		{"SetShimLoading", func(r *resolver, ws ids.WorkspaceID) { r.SetShimLoading(ws, true) }},
		{"SetRelaunching", func(r *resolver, ws ids.WorkspaceID) { r.SetRelaunching(ws, true) }},
		{"SetIngressPending", func(r *resolver, ws ids.WorkspaceID) { r.SetIngressPending(ws, nil) }},
		{"ClaimIngress", func(r *resolver, ws ids.WorkspaceID) { r.ClaimIngress(ws, "key", "turn-1") }},
		{"DropIngress", func(r *resolver, ws ids.WorkspaceID) { r.DropIngress(ws, "key") }},
		{"SetOutputAddress", func(r *resolver, ws ids.WorkspaceID) { r.SetOutputAddress(ws, nil) }},
		{"AddressTurn", func(r *resolver, ws ids.WorkspaceID) { r.AddressTurn(ws, "turn-1", nil) }},
		{"SenderTurn", func(r *resolver, ws ids.WorkspaceID) { r.SenderTurn(ws, "turn-1", nil) }},
		{"HandTurn", func(r *resolver, ws ids.WorkspaceID) { r.HandTurn(promptstate.Turn{ID: "turn-1", Workspace: ws}) }},
		{"DrawAcceptedPrompt", func(r *resolver, ws ids.WorkspaceID) {
			r.DrawAcceptedPrompt(ws, "turn-1", conversationv1.PromptOrigin_PROMPT_ORIGIN_USER_SENT, &conversationv1.UserSaid{})
		}},
		{"DrawLinks", func(r *resolver, ws ids.WorkspaceID) { r.DrawLinks(ws, &frontendv1.ParsedProse{}) }},
		{"ResetWorkspace", func(r *resolver, ws ids.WorkspaceID) { r.ResetWorkspace(ws, "a bind") }},
		{"SourceUp", func(r *resolver, ws ids.WorkspaceID) { r.SourceUp(ws) }},
		{"NoteFreshBook", func(r *resolver, ws ids.WorkspaceID) { r.NoteFreshBook(ws) }},
		{"NoteLineage", func(r *resolver, ws ids.WorkspaceID) { r.NoteLineage(ws, nil) }},
		{"OnMainAgent", func(r *resolver, ws ids.WorkspaceID) { r.OnMainAgent(ws, mainAgent()) }},
		{"OnClearReceived", func(r *resolver, ws ids.WorkspaceID) { r.OnClearReceived(ws, "turn-1") }},
		{"OnCompactReceived", func(r *resolver, ws ids.WorkspaceID) { r.OnCompactReceived(ws, "turn-1") }},
		{"OnContextCutAborted", func(r *resolver, ws ids.WorkspaceID) { r.OnContextCutAborted(ws, "turn-1") }},
		{"OnTurnClosed", func(r *resolver, ws ids.WorkspaceID) { r.OnTurnClosed(ws, "turn-1", promptstate.RecordedClose{}) }},
		{"UpsertSynthesized", func(r *resolver, ws ids.WorkspaceID) { r.UpsertSynthesized(ws, rootFeed(), row()) }},
		{"UpsertAtTurnAddress", func(r *resolver, ws ids.WorkspaceID) {
			r.UpsertAtTurnAddress(ws, "turn-1", feedid.RowKey{Kind: feedid.KindPrompt, ID: "turn-1"}, row())
		}},
		{"UpsertCommandPanel", func(r *resolver, ws ids.WorkspaceID) { r.UpsertCommandPanel(ws, &frontendv1.FeedCommandPanel{}) }},
		{"UpsertCommandRefused", func(r *resolver, ws ids.WorkspaceID) { r.UpsertCommandRefused(ws, "/x", "no", false) }},
		{"RetireRow", func(r *resolver, ws ids.WorkspaceID) { r.RetireRow(ws, rootFeed(), row().GetId()) }},
		{"MintSubFeedHead", func(r *resolver, ws ids.WorkspaceID) {
			r.MintSubFeedHead(ws, row().GetId(), rootFeed(), rootFeed(), "sub")
		}},
		{"ReleaseQuestionDelivery", func(r *resolver, ws ids.WorkspaceID) { r.ReleaseQuestionDelivery(ws, "ask-1") }},
		{"HoldTurns", func(r *resolver, ws ids.WorkspaceID) { r.HoldTurns(ws, turns) }},
		{"ReleaseTurns", func(r *resolver, ws ids.WorkspaceID) { r.ReleaseTurns(ws, turns) }},
		{"WithholdDrawnTurns", func(r *resolver, ws ids.WorkspaceID) { r.WithholdDrawnTurns(ws, turns) }},
		{"NetworkFaultOpened", func(r *resolver, ws ids.WorkspaceID) { r.NetworkFaultOpened(ws, "f-1") }},
		{"NetworkFaultClosed", func(r *resolver, ws ids.WorkspaceID) { r.NetworkFaultClosed(ws, "f-1") }},
		{"a vendor task's late answer", func(r *resolver, ws ids.WorkspaceID) {
			r.answerVendorTask(ws, "task-1", VendorTaskAgent{}, nil)
		}},
	})
}

func TestALateReadThatAnswersAnErrorAnswersErrReleased(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		read func(h *harness) error
	}{
		{"OpenPage", func(h *harness) error {
			_, _, _, err := h.resolver.OpenPage(ctx, testWorkspace, rootFeed())
			return err
		}},
		{"OlderPage", func(h *harness) error {
			_, err := h.resolver.OlderPage(ctx, testWorkspace, rootFeed(), "L.1")
			return err
		}},
		{"LoadThrough", func(h *harness) error {
			_, err := h.resolver.LoadThrough(ctx, testWorkspace, nil, &frontendv1.FeedId{}, func(*frontendv1.FeedPage) error { return nil })
			return err
		}},
		{"LoadOlder", func(h *harness) error {
			_, err := h.resolver.LoadOlder(ctx, testWorkspace)
			return err
		}},
		{"ReadNewest", func(h *harness) error { return h.resolver.ReadNewest(ctx, testWorkspace) }},
		{"EditQuestionDraft", func(h *harness) error {
			_, err := h.resolver.EditQuestionDraft(testWorkspace, "ask-1", pickAuth("OAuth"))
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := drawnWorkspace(t)
			h.resolver.ReleaseWorkspace(testWorkspace)

			// Act.
			err := tt.read(h)

			// Assert.
			if !errors.Is(err, ErrReleased) {
				t.Fatalf("err = %v, want ErrReleased", err)
			}
			h.assertNothingHeld(testWorkspace)
		})
	}
}

func TestALateTailOfATokenMintedBeforeTheReleaseAnswersErrReleased(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	_, token := h.openPage(rootFeed(), "reader-1")
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	_, err := h.resolver.Tail(context.Background(), testWorkspace, rootFeed(), token)

	// Assert.
	if !errors.Is(err, ErrReleased) {
		t.Fatalf("err = %v, want ErrReleased", err)
	}
	h.assertNothingHeld(testWorkspace)
}

func TestALateReadThatAnswersNoErrorAnswersAsForAWorkspaceThatHoldsNothing(t *testing.T) {
	const agentSent = conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT
	tests := []struct {
		name string
		read func(r *resolver, ws ids.WorkspaceID) any
	}{
		{"AsksStanding", func(r *resolver, ws ids.WorkspaceID) any { return len(r.AsksStanding(ws)) }},
		{"StandingAsk", func(r *resolver, ws ids.WorkspaceID) any { _, ok := r.StandingAsk(ws, nil); return ok }},
		{"StandingFor", func(r *resolver, ws ids.WorkspaceID) any { _, ok := r.StandingFor(ws, nil); return ok }},
		{"ServedPermission", func(r *resolver, ws ids.WorkspaceID) any { _, _, ok := r.ServedPermission(ws, "ask-1"); return ok }},
		{"ServedQuestion", func(r *resolver, ws ids.WorkspaceID) any { _, _, ok := r.ServedQuestion(ws, "ask-1"); return ok }},
		{"FinalResponses", func(r *resolver, ws ids.WorkspaceID) any { return len(r.FinalResponses(ws)) }},
		{"RollbackPrompts", func(r *resolver, ws ids.WorkspaceID) any { return len(r.RollbackPrompts(ws)) }},
		{"TurnBoundaries", func(r *resolver, ws ids.WorkspaceID) any { return len(r.TurnBoundaries(ws)) }},
		{"AnsweredSince", func(r *resolver, ws ids.WorkspaceID) any { return r.AnsweredSince(ws, time.UnixMilli(1)) }},
		{"RecentCodeSpans", func(r *resolver, ws ids.WorkspaceID) any { return len(r.RecentCodeSpans(ws)) }},
		{"OutputAddress", func(r *resolver, ws ids.WorkspaceID) any { return r.OutputAddress(ws) == nil }},
		{"OnSignedIn", func(r *resolver, ws ids.WorkspaceID) any { return r.OnSignedIn(ws) }},
		{"PromptHeader of a user's prompt", func(r *resolver, ws ids.WorkspaceID) any {
			return r.PromptHeader(ws, "turn-1", conversationv1.PromptOrigin_PROMPT_ORIGIN_UNSPECIFIED) == nil
		}},
		{"PromptHeader of an agent's prompt", func(r *resolver, ws ids.WorkspaceID) any {
			return r.PromptHeader(ws, "turn-1", agentSent).String()
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			h := drawnWorkspace(t)
			want := tt.read(newHarness(t).resolver, "ws-empty")
			h.resolver.ReleaseWorkspace(testWorkspace)

			// Act.
			got := tt.read(h.resolver, testWorkspace)

			// Assert.
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("answer = %v, want %v, as for a workspace that holds nothing", got, want)
			}
			h.assertNothingHeld(testWorkspace)
		})
	}
}

func TestAPageReadInFlightAcrossAReleaseAnswersErrReleased(t *testing.T) {
	// Arrange: the release comes while the store is read for the page.
	h := newHarness(t)
	store := h.mainBook(3, promptsBook(2))
	store.inRead = func(int) { h.resolver.ReleaseWorkspace(testWorkspace) }

	// Act.
	_, _, _, err := h.resolver.OpenPage(context.Background(), testWorkspace, rootFeed())

	// Assert.
	if !errors.Is(err, ErrReleased) {
		t.Fatalf("err = %v, want ErrReleased", err)
	}
	h.assertNothingHeld(testWorkspace)
}

func TestAWaitingReadersLoadOvertakenByAReleaseIsNoError(t *testing.T) {
	// Arrange: a reader waits for a source, and the load its coming up starts
	// is kept behind another load of the workspace until the release is done.
	h := newHarness(t)
	store := h.mainBook(3, promptsBook(2))
	store.noSource = true
	h.openPage(rootFeed(), "reader-1")
	loads, ok := h.resolver.loadMu(testWorkspace)
	if !ok {
		t.Fatal("the workspace has no load mutex")
	}
	loads.Lock()
	h.resolver.SourceUp(testWorkspace)
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	loads.Unlock()

	// Assert.
	ctx, cancel := context.WithTimeout(context.Background(), historyKickBound)
	defer cancel()
	if _, err := h.log.Await(ctx, dlog.RecordQuery{Level: "debug", Operation: opRelease}); err != nil {
		t.Fatalf("the overtaken load was never refused: %v", err)
	}
	if h.hasRecord("error", "daemon.feed.history_kick_failed") {
		t.Fatal("a load a release overtook was recorded as a failure")
	}
	h.assertNothingHeld(testWorkspace)
}

func TestAPrimeRunningAcrossAReleaseLeavesNoEntry(t *testing.T) {
	// Arrange: a prime is held in its last read, the workspace's name.
	h := newHarness(t)
	entered, proceed, primed := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var first sync.Once
	h.resolver.deps.WorkspaceName = func(ids.WorkspaceID) (string, error) {
		first.Do(func() {
			close(entered)
			<-proceed
		})
		return "review-bot", nil
	}
	h.resolver.names.Delete(otherWorkspace)
	go func() {
		defer close(primed)
		h.resolver.prime(otherWorkspace)
	}()
	<-entered
	h.resolver.releaseUnderLock(otherWorkspace)

	// Act.
	close(proceed)
	<-primed

	// Assert.
	h.assertNothingHeld(otherWorkspace)
}

// releaseUnderLock releases WS under the mutex alone, as ReleaseWorkspace's settle
// does, for a test whose own prime would wait on the one it holds.
func (r *resolver) releaseUnderLock(ws ids.WorkspaceID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.release(ws)
}

func TestAPrimedEntryStoredAfterAReleaseIsTakenBack(t *testing.T) {
	// Arrange: a prime that looked before the release stores its entry after.
	h := newHarness(t)
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	_, ok := h.resolver.primedEntry(testWorkspace)

	// Assert.
	if ok {
		t.Fatal("a released workspace was given a primed entry")
	}
	h.assertNothingHeld(testWorkspace)
}

func TestAReleaseLeavesTheOtherEndOfAMessageAsItWas(t *testing.T) {
	// Arrange: d-1 has a row in each workspace, d-2 in the released one alone.
	h := twoWorkspaces(t)
	h.peerSend(testWorkspace, "send-1", "review-bot", "d-1")
	h.peerReceived(otherWorkspace, "peer-1", "asserted", "d-1")
	h.peerSend(testWorkspace, "send-2", "review-bot", "d-2")
	before := proto.Clone(h.onlyRootRowOf(otherWorkspace)).(*frontendv1.FeedRow)

	// Act: released, and the message drawn again.
	h.resolver.ReleaseWorkspace(testWorkspace)
	h.peerReceived(otherWorkspace, "peer-1", "asserted", "d-1")

	// Assert.
	if after := h.onlyRootRowOf(otherWorkspace); !proto.Equal(after, before) {
		t.Fatalf("the other workspace's row became %+v, want %+v", after, before)
	}
	if _, kept := h.resolver.deliveries["d-1"]; !kept {
		t.Fatal("the message the other workspace drew was forgotten")
	}
	if _, kept := h.resolver.deliveries["d-2"]; kept {
		t.Fatal("a message only the released workspace drew was kept")
	}
	h.assertNothingHeld(testWorkspace)
}

func TestAReleasedWorkspaceIsStillNamedByItsSession(t *testing.T) {
	// Arrange: the other workspace draws a message whose sender's row was
	// never drawn here, and the store answers after the release.
	h := twoWorkspaces(t)
	h.peerSource.ends = map[string]PeerDeliveryEnds{"d-1": {Sender: mainAgent().GetValue(), Recipient: otherMainAgent().GetValue()}}
	h.peerReceived(otherWorkspace, "peer-1", "asserted", "d-1")
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	h.runSpawned()

	// Assert.
	from := h.onlyRootRowOf(otherWorkspace).GetPeerMessage().GetFrom()
	if from.GetName().GetText() != "fix-flaky" || from.GetWorkspace() == nil {
		t.Fatalf("sender = %+v, want the released workspace by its name", from)
	}
}

func TestAStoreAnswerForAMessageOnlyAReleasedWorkspaceDrewIsDropped(t *testing.T) {
	// Arrange.
	h := twoWorkspaces(t)
	h.peerSend(testWorkspace, "send-1", "review-bot", "d-1")
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	h.runSpawned()

	// Assert.
	if len(h.resolver.deliveries) != 0 {
		t.Fatalf("deliveries = %+v, want none rebuilt by the answer", h.resolver.deliveries)
	}
	if !h.hasRecord("debug", "daemon.feed.peer_delivery_answer_unwanted") {
		t.Fatalf("records = %+v, want the dropped answer recorded", h.records())
	}
}

func TestARenameOfAReleasedWorkspaceReachesOtherWorkspacesRows(t *testing.T) {
	// Arrange.
	h := twoWorkspaces(t)
	h.resolver.ReleaseWorkspace(testWorkspace)

	// Act.
	h.resolver.SetWorkspaceName(testWorkspace, "renamed")

	// Assert.
	if name, err := h.resolver.knownName(testWorkspace); err != nil || name != "renamed" {
		t.Fatalf("name = %q, %v; want the rename kept", name, err)
	}
	h.assertNothingHeld(testWorkspace)
}

func TestAReleasedWorkspacesHostAskStandsAsItStood(t *testing.T) {
	// Arrange.
	h := drawnWorkspace(t)
	h.resolver.deps.DurableRows = newFakeDurableRows()
	stood := h.resolver.HostAsk(testWorkspace)
	if stood == nil {
		t.Fatal("no ask stood before the release")
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	moves, _ := h.resolver.WatchHostAsks(ctx)

	// Act: release, write late, and then have the other workspace's ask move.
	h.resolver.ReleaseWorkspace(testWorkspace)
	push(h.resolver, stateAbandoned)
	h.resolver.OnPermission(otherWorkspace, otherMainAgent(), &conversationv1.AgentPermission{
		Id: &conversationv1.AgentPermissionId{Value: "perm-1"},
		Result: &conversationv1.AgentPermission_Start{Start: &conversationv1.AgentPermissionStart{
			Prompt: &conversationv1.AgentPermissionPrompt{Title: "Claude wants to run ls"},
		}},
	}, nil, nil)

	// Assert: the first move announced is the other workspace's.
	if ws := <-moves; ws != otherWorkspace {
		t.Fatalf("the move announced names %q, want %q alone", ws, otherWorkspace)
	}
	if got := h.resolver.HostAsk(testWorkspace); !proto.Equal(got, stood) {
		t.Fatalf("HostAsk = %+v, want the ask that stood, %+v", got, stood)
	}
}
