package server

import (
	"cmp"
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/promptapi"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/workspaceapi"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/chat"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/publish"
)

// heldFor names what the server holds for WS that a release drops, read off
// its maps: the proof of a release is that nothing is left in them.
func heldFor(s *server, ws ids.WorkspaceID) []string {
	var held []string
	note := func(name string, holds bool) {
		if holds {
			held = append(held, name)
		}
	}
	s.mu.Lock()
	_, awaited := s.hostIdentityAwaited[ws]
	note("an awaited host identity", awaited)
	note("a planned rollback", slices.ContainsFunc(slices.Collect(maps.Values(s.rollbackPlans)), func(plan rollbackPlan) bool { return plan.ws == ws }))
	note("the host notice topic", s.hostNoticeTopics[ws] != nil)
	note("the host events", s.hostEvents[ws] != nil)
	note("the host state topic", s.hostStateTopics[ws] != nil)
	note("the web events", s.webEvents[ws] != nil)
	note("the web notice topic", s.webTopics[ws] != nil)
	note("the web state topic", s.webStateTopics[ws] != nil)
	note("the selection topic", s.selectionTopics[ws] != nil)
	note("the image overlay topic", s.imageOverlayTopics[ws] != nil)
	note("the highlight topic", s.responseHighlightTopics[ws] != nil)
	note("the question topic", s.responseQuestionTopics[ws] != nil)
	note("the composer entry topic", s.composerEntryTopics[ws] != nil)
	s.mu.Unlock()

	s.selectionMu.Lock()
	note("the selection", s.selections[ws] != nil)
	s.selectionMu.Unlock()
	s.highlights.mu.Lock()
	_, highlighted := s.highlights.held[ws]
	note("the highlight", highlighted)
	s.highlights.mu.Unlock()
	s.questions.mu.Lock()
	note("the question", s.questions.held[ws] != nil)
	s.questions.mu.Unlock()
	s.composerMu.Lock()
	_, reported := s.composerReports[ws]
	note("the composer's report", reported)
	_, unanswered := s.composerUnanswered[ws]
	note("the unanswered labels", unanswered)
	s.composerMu.Unlock()
	s.nextPrompts.mu.Lock()
	note("the next prompt", s.nextPrompts.held[ws] != nil)
	s.nextPrompts.mu.Unlock()
	s.webRevealsMu.Lock()
	note("the reveals", s.webReveals[ws] != nil)
	s.webRevealsMu.Unlock()
	return held
}

// everythingHeld is what heldFor names after holdEverything.
var everythingHeld = []string{
	"an awaited host identity", "a planned rollback", "the host notice topic", "the host events", "the host state topic",
	"the web events", "the web notice topic", "the web state topic", "the selection topic", "the image overlay topic",
	"the highlight topic", "the question topic", "the composer entry topic", "the selection", "the highlight",
	"the question", "the composer's report", "the unanswered labels", "the next prompt", "the reveals",
}

// holdEverything leaves the server holding one of each thing it can for WS.
func holdEverything(h *harness, ws ids.WorkspaceID) {
	s := h.Server.(*server)
	row := &frontendv1.FeedId{Value: "row-1"}
	s.mu.Lock()
	s.hostIdentityAwaited[ws] = time.Unix(1, 0)
	s.mu.Unlock()
	s.mintRollbackToken(rollbackPlan{ws: ws, said: said("the prompt to roll back")})
	s.hostNoticeTopic(ws)
	s.hostEventStream(ws)
	s.hostStateTopic(ws)
	s.webEventStream(ws)
	s.webTopic(ws)
	s.webStateTopic(ws)
	s.selectionTopic(ws)
	s.imageOverlayTopic(ws)
	s.responseQuestionTopic(ws)
	s.composerEntryTopic(ws)
	s.selectionMu.Lock()
	s.selections[ws] = &selectionState{markdown: "the selected row's own text"}
	s.selectionMu.Unlock()
	s.setResponseHighlight(ws, &responseHighlight{row: row, words: "the answer"})
	s.questions.toggle(ws, row)
	s.composerMu.Lock()
	s.composerReports[ws] = composerReport{labels: []string{"1.1"}}
	s.composerUnanswered[ws] = []string{"1.1"}
	s.composerMu.Unlock()
	s.revealRow(h.Deps.Log.Global(), ws, row)
}

// releasedServer is a harness whose workspace held everything and was
// released, on a daemon whose ownership still answers it OWNED: a call that
// resolved the workspace before its transfer reads that answer.
func releasedServer(t *testing.T) (*harness, *recordingLogger) {
	t.Helper()
	h, log := newLoggedHarness(t)
	holdEverything(h, testWorkspaceID)
	h.Server.ReleaseWorkspace(testWorkspaceID)
	return h, log
}

// recordOf answers LOG's one record of OP whose message is MESSAGE at LEVEL,
// failing the test when there is not exactly one.
func recordOf(t *testing.T, log *recordingLogger, level, op, message string) logRecord {
	t.Helper()
	var found []logRecord
	for _, rec := range log.at(level) {
		if rec.Operation == op && rec.Message == message {
			found = append(found, rec)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%s records of %s saying %q = %d, want one; records = %+v", level, op, message, len(found), log.records())
	}
	return found[0]
}

func TestReleaseWorkspaceDropsWhatTheServerHolds(t *testing.T) {
	const other = ids.WorkspaceID("ws-other")
	cases := []struct {
		name string
		ws   ids.WorkspaceID
		want []string
	}{
		{name: "the released workspace", ws: testWorkspaceID, want: nil},
		{name: "another workspace", ws: other, want: everythingHeld},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h, log := newLoggedHarness(t)
			s := h.Server.(*server)
			holdEverything(h, testWorkspaceID)
			holdEverything(h, other)
			if before := heldFor(s, tc.ws); !slices.Equal(before, everythingHeld) {
				t.Fatalf("held before the release = %q, want everything a release drops", before)
			}

			// Act.
			h.Server.ReleaseWorkspace(testWorkspaceID)

			// Assert.
			if got := heldFor(s, tc.ws); !slices.Equal(got, tc.want) {
				t.Fatalf("held after the release = %q, want %q", got, tc.want)
			}
			rec := recordOf(t, log, "INFO", "daemon.server.release_workspace", "released a workspace another daemon serves for good")
			if rec.Context[dlog.KeyWorkspaceID] != string(testWorkspaceID) {
				t.Fatalf("record = %+v, want the workspace named", rec.Context)
			}
		})
	}
}

// TestAHeldTopicGoesWithItsLastSubscriber pins that a page still attached
// keeps its topic, and what is published on it, until it leaves.
func TestAHeldTopicGoesWithItsLastSubscriber(t *testing.T) {
	// Arrange.
	h, _ := newLoggedHarness(t)
	s := h.Server.(*server)
	holdEverything(h, testWorkspaceID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	views := s.imageOverlayTopic(testWorkspaceID).Subscribe(ctx)
	reveals, _, _ := s.subscribeReveals(ctx, testWorkspaceID)
	overlay := &frontendv1.FeedImageOverlay{}

	// Act.
	h.Server.ReleaseWorkspace(testWorkspaceID)
	attached := heldFor(s, testWorkspaceID)
	s.imageOverlayTopic(testWorkspaceID).Publish(overlay)
	pushed := <-views
	cancel()
	for range views {
	}
	for range reveals {
	}

	// Assert.
	if want := []string{"the image overlay topic", "the reveals"}; !slices.Equal(attached, want) {
		t.Fatalf("held with a page attached = %q, want only what it reads: %q", attached, want)
	}
	if pushed != overlay {
		t.Fatalf("pushed = %v, want what was published after the release", pushed)
	}
	if left := heldFor(s, testWorkspaceID); left != nil {
		t.Fatalf("held once the page left = %q, want nothing", left)
	}
}

// TestALateStreamOfAReleasedWorkspaceIsRefused pins that a stream which
// resolved its workspace before the transfer and subscribes after the release
// is refused as one opened after the transfer is.
func TestALateStreamOfAReleasedWorkspaceIsRefused(t *testing.T) {
	cases := []struct {
		rpc  string
		open func(h *harness, ctx context.Context) error
	}{
		{"WatchFooter", func(h *harness, ctx context.Context) error {
			return firstStreamErr(h.Client.WatchFooter(ctx, connect.NewRequest(&zettelv1.WatchFooterRequest{Workspace: ref()})))
		}},
		{"WatchTopbar", func(h *harness, ctx context.Context) error {
			return firstStreamErr(h.Client.WatchTopbar(ctx, connect.NewRequest(&zettelv1.WatchTopbarRequest{Workspace: ref()})))
		}},
		{"WatchHostWorkspace", func(h *harness, ctx context.Context) error {
			return firstStreamErr(h.Client.WatchHostWorkspace(ctx, connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()})))
		}},
		{"WatchWebWorkspace", func(h *harness, ctx context.Context) error {
			return firstStreamErr(h.Client.WatchWebWorkspace(ctx, connect.NewRequest(&zettelv1.WatchWebWorkspaceRequest{Workspace: ref(), WebappBuild: "webapp-test"})))
		}},
		{"WatchFeed", func(h *harness, ctx context.Context) error {
			// A page that opened its feed as the transfer landed watches it
			// after: its token was minted here, so its watch comes here.
			h.Server.(*server).rememberToken("ft-late", tokenTarget{WS: testWorkspaceID})
			h.Feed.tail = &fakeTail{token: &zettelv1.FeedWatchToken{Value: "ft-late", Instance: string(testInstance)}}
			return firstStreamErr(h.Client.WatchFeed(ctx, connect.NewRequest(&zettelv1.WatchFeedRequest{
				Watch: &zettelv1.FeedWatchToken{Value: "ft-late", Instance: string(testInstance)},
			})))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.rpc, func(t *testing.T) {
			// Arrange.
			h, log := releasedServer(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			// Act.
			err := tc.open(h, ctx)

			// Assert.
			if code := connectCode(t, err); code != connect.CodeFailedPrecondition {
				t.Fatalf("code = %v (%v), want FailedPrecondition", code, err)
			}
			if want := tc.rpc + " closed the stream: " + workspaceapi.ArmTransferringAway; !strings.Contains(err.Error(), want) {
				t.Fatalf("error = %v, want %q", err, want)
			}
			for _, rec := range log.at("WARN") {
				t.Fatalf("a refused stream was warned: %+v", rec)
			}
		})
	}
}

// TestAFeedReadTheResolverReleasedIsRefusedAsTransferred pins the reads that
// reach the feed resolver as it lets the workspace go: each is refused with
// the successor's address, never as a failure.
func TestAFeedReadTheResolverReleasedIsRefusedAsTransferred(t *testing.T) {
	t.Run("WatchFeed", func(t *testing.T) {
		// Arrange.
		h := newHarness(t)
		h.Server.(*server).rememberToken("ft-1", tokenTarget{WS: testWorkspaceID})
		h.Feed.tailErr = viewapi.ErrReleased

		// Act.
		stream, err := h.Client.WatchFeed(context.Background(), connect.NewRequest(&zettelv1.WatchFeedRequest{
			Watch: &zettelv1.FeedWatchToken{Value: "ft-1", Instance: string(testInstance)},
		}))
		err = firstStreamErr(stream, err)

		// Assert.
		if err == nil || !strings.Contains(err.Error(), "WatchFeed closed the stream: "+workspaceapi.ArmTransferringAway) {
			t.Fatalf("error = %v, want the transferring_away cause", err)
		}
	})
	t.Run("LoadFeedThrough", func(t *testing.T) {
		// Arrange.
		h := newHarness(t)
		h.Feed.throughErr = viewapi.ErrReleased

		// Act.
		frames := h.loadThrough(t, feedIDFor(testWorkspaceID))

		// Assert.
		if len(frames) != 1 || frames[0].GetError().GetTransferringAway() == nil {
			t.Fatalf("frames = %v, want the one transferring_away refusal", frames)
		}
	})
}

// TestALateChatStreamIsRefusedAsTransferred pins both ways a released thread's
// stream is refused: the chat service had let go of the thread when the stream
// opened it, or did so after.
func TestALateChatStreamIsRefusedAsTransferred(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(h *harness)
	}{
		{name: "released before the thread was opened", arrange: func(h *harness) { h.Chat.openErr = chat.ErrReleased }},
		{name: "released after the thread was opened", arrange: func(h *harness) { h.Server.ReleaseWorkspace(testThreadID) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			thread := withThread(h)
			tc.arrange(h)

			// Act.
			stream, err := h.Client.WatchChat(context.Background(), connect.NewRequest(&zettelv1.WatchChatRequest{Thread: thread}))
			err = firstStreamErr(stream, err)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), "WatchChat closed the stream: "+workspaceapi.ArmTransferringAway) {
				t.Fatalf("error = %v, want the transferring_away cause", err)
			}
		})
	}
}

// TestALateChangeRebuildsNothingForAReleasedWorkspace drives every write this
// server keeps per workspace after the release, as a call that was under way
// when the transfer became final makes it.
func TestALateChangeRebuildsNothingForAReleasedWorkspace(t *testing.T) {
	const notKept = "the workspace is another daemon's for good; the change was not kept"
	row := &frontendv1.FeedId{Value: "row-1"}
	cases := []struct {
		name   string
		change func(t *testing.T, h *harness, s *server)
		// op is the operation of the record the change leaves, empty for one
		// whose absence is answered elsewhere, and level its level, DEBUG when
		// empty.
		op      string
		level   string
		message string
	}{
		{
			name: "a selected row",
			change: func(_ *testing.T, _ *harness, s *server) {
				s.selectionMu.Lock()
				defer s.selectionMu.Unlock()
				s.setSelection(testWorkspaceID, &selectionState{selection: selectionOf(selectionResponse, row, centerRow())})
			},
			op: opSelectFeedRow, message: notKept,
		},
		{
			name: "a highlight",
			change: func(_ *testing.T, _ *harness, s *server) {
				s.setResponseHighlight(testWorkspaceID, &responseHighlight{row: row, words: "the answer"})
			},
			op: "daemon.server.response_highlight", message: notKept,
		},
		{
			name: "the composer's entries, restated",
			change: func(_ *testing.T, _ *harness, s *server) {
				s.restateComposerEntries(context.Background(), testWorkspaceID)
			},
			op: opComposerEntries, message: notKept,
		},
		{
			name: "the host view",
			change: func(_ *testing.T, _ *harness, s *server) {
				s.PublishHostWorkspace(context.Background(), testWorkspaceID)
			},
			op:      "daemon.server.publish_host_workspace",
			message: "the workspace is another daemon's for good and no stream of it is left here; nothing was published",
		},
		{
			name:   "a row to reveal",
			change: func(_ *testing.T, h *harness, s *server) { s.revealRow(h.Deps.Log.Global(), testWorkspaceID, row) },
			op:     "daemon.server.reveal_row", level: "INFO",
			message: "the workspace is another daemon's for good and no page of it is left here; the row is not revealed",
		},
		{
			name:   "a request to load the editor's page",
			change: func(_ *testing.T, _ *harness, s *server) { s.pushLoadPageRequested(testWorkspaceID) },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h, log := releasedServer(t)
			s := h.Server.(*server)

			// Act.
			tc.change(t, h, s)

			// Assert.
			if held := heldFor(s, testWorkspaceID); held != nil {
				t.Fatalf("held after the late change = %q, want nothing", held)
			}
			if tc.op != "" {
				recordOf(t, log, cmp.Or(tc.level, "DEBUG"), tc.op, tc.message)
			}
		})
	}
}

// TestAViewCallThatMeetsTheReleaseIsTheSuccessors pins each call on a
// workspace's view that resolved it before its transfer and ran after the
// release: it is refused with the successor's address, whatever it found, and
// leaves nothing behind.
func TestAViewCallThatMeetsTheReleaseIsTheSuccessors(t *testing.T) {
	ctx := context.Background()
	row := &frontendv1.FeedId{Value: "row-1"}
	selectRow := func(h *harness, req *zettelv1.SelectFeedRowRequest) (any, error) {
		req.Workspace = ref()
		resp, err := h.Client.SelectFeedRow(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetError().GetTransferringAway(), nil
	}
	selectText := func(h *harness, state *zettelv1.SelectResponseTextSelection) (any, error) {
		resp, err := h.Client.SelectResponseText(ctx, connect.NewRequest(&zettelv1.SelectResponseTextRequest{Workspace: ref(), Selection: state}))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetError().GetTransferringAway(), nil
	}
	highlighted := &zettelv1.SelectResponseTextSelection{State: &zettelv1.SelectResponseTextSelection_Highlighted{
		Highlighted: &zettelv1.SelectResponseTextHighlighted{Row: row, Words: "the answer"},
	}}
	ask := func(h *harness) (any, error) {
		resp, err := h.Client.AskAboutResponse(ctx, connect.NewRequest(&zettelv1.AskAboutResponseRequest{Workspace: ref(), Row: row}))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetError().GetTransferringAway(), nil
	}
	planRollback := func(h *harness, req *zettelv1.PlanRollbackRequest) (any, error) {
		resp, err := h.Client.PlanRollback(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetError().GetTransferringAway(), nil
	}
	submit := func(h *harness, req *zettelv1.SubmitPromptRequest) (any, error) {
		resp, err := h.Client.SubmitPrompt(ctx, connect.NewRequest(req))
		if err != nil {
			return nil, err
		}
		return resp.Msg.GetError().GetTransferringAway(), nil
	}
	cases := []struct {
		name string
		call func(h *harness) (any, error)
	}{
		{"a step older whose page the feed no longer reads", func(h *harness) (any, error) {
			h.Feed.loadOlderErr = viewapi.ErrReleased
			return selectRow(h, boundaryStep(older))
		}},
		{"a click on a row the feed let go", func(h *harness) (any, error) {
			return selectRow(h, &zettelv1.SelectFeedRowRequest{Move: &zettelv1.SelectFeedRowRequest_Bubble{Bubble: &zettelv1.SelectFeedRowBubble{Row: row}}})
		}},
		{"a cleared selection", func(h *harness) (any, error) {
			return selectRow(h, &zettelv1.SelectFeedRowRequest{Move: &zettelv1.SelectFeedRowRequest_Clear{Clear: &zettelv1.SelectFeedRowClear{}}})
		}},
		{"a highlight of a response the feed still answered", func(h *harness) (any, error) {
			withRevisable(h)
			return selectText(h, highlighted)
		}},
		{"a highlight of a response the feed let go", func(h *harness) (any, error) { return selectText(h, highlighted) }},
		{"a cleared highlight", func(h *harness) (any, error) {
			return selectText(h, &zettelv1.SelectResponseTextSelection{State: &zettelv1.SelectResponseTextSelection_Cleared{Cleared: &zettelv1.SelectResponseTextCleared{}}})
		}},
		{"a question about a card the feed still answered", func(h *harness) (any, error) {
			h.Feed.cards = map[string]viewapi.CardText{"row-1": {}}
			return ask(h)
		}},
		{"a question about a card the feed let go", ask},
		{"the composer's entries", func(h *harness) (any, error) {
			resp, err := h.Client.ReportComposerEntries(ctx, connect.NewRequest(composerReportRequest("1.1", "1.1")))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"an entry's neighbor", func(h *harness) (any, error) {
			resp, err := h.Client.FindEntryNeighbor(ctx, connect.NewRequest(neighborRequest("1.1", wayNext)))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"an image opened over the feed", func(h *harness) (any, error) {
			resp, err := h.Client.OpenFeedImage(ctx, connect.NewRequest(drawnOpen("/feed-images/drawn")))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"the image over the feed closed", func(h *harness) (any, error) {
			resp, err := h.Client.CloseFeedImage(ctx, connect.NewRequest(&zettelv1.CloseFeedImageRequest{Workspace: ref()}))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"the prompts a rollback reaches", func(h *harness) (any, error) {
			h.Topbar.contextWindow = 200_000
			resp, err := h.Client.ListRollbackPrompts(ctx, connect.NewRequest(&zettelv1.ListRollbackPromptsRequest{Workspace: ref()}))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"a rollback planned over prompts the feed still answered", func(h *harness) (any, error) {
			seedPlannable(h)
			return planRollback(h, keepFilesPlan())
		}},
		{"a rollback planned with no prompt left", func(h *harness) (any, error) { return planRollback(h, keepFilesPlan()) }},
		{"a rollback to a named prompt the feed let go", func(h *harness) (any, error) { return planRollback(h, namedPlan("p1")) }},
		{"a rollback whose plan went with the release", func(h *harness) (any, error) {
			resp, err := h.Client.RollBack(ctx, connect.NewRequest(rollBackRequest("planned-before")))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"a prompt updating a response the feed let go", func(h *harness) (any, error) { return submit(h, updateRequest("1.1 - say more")) }},
		{"a prompt revising a response the feed let go meanwhile", func(h *harness) (any, error) {
			withUpdatable(h, "1 🔧 One")
			h.Revisions.err = promptapi.ErrNotRevisable
			return submit(h, updateRequest("1.1 - say more"))
		}},
		{"a load button's click with no editor left", func(h *harness) (any, error) {
			resp, err := h.Client.LoadPageInEditor(ctx, connect.NewRequest(&zettelv1.LoadPageInEditorRequest{Workspace: ref()}))
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"a fold of a merge bubble the store holds", func(h *harness) (any, error) {
			h.Feed.mergeHeads = map[string]bool{"row-1": true}
			resp, err := foldMerge(t, h, "row-1", true)
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
		{"a fold of a row the store does not hold", func(h *harness) (any, error) {
			resp, err := foldMerge(t, h, "row-1", true)
			if err != nil {
				return nil, err
			}
			return resp.Msg.GetError().GetTransferringAway(), nil
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h, log := releasedServer(t)

			// Act.
			arm, err := tc.call(h)

			// Assert.
			if err != nil {
				t.Fatalf("the call failed: %v, want it refused", err)
			}
			if arm == nil || reflect.ValueOf(arm).IsNil() {
				t.Fatal("the call was not refused transferring_away")
			}
			if held := heldFor(h.Server.(*server), testWorkspaceID); held != nil {
				t.Fatalf("held after the call = %q, want nothing", held)
			}
			if failed := append(log.at("ERROR"), log.at("WARN")...); len(failed) != 0 {
				t.Fatalf("errors and warnings = %+v, want none: the call is the successor's", failed)
			}
		})
	}
}

// TestAPromptTheReleaseOvertakesIsTheSuccessors pins a prompt whose workspace
// is released as the row it refers to is read: it is refused with the
// successor's address, never for the row, and is delivered nowhere.
func TestAPromptTheReleaseOvertakesIsTheSuccessors(t *testing.T) {
	row := &frontendv1.FeedId{Value: "row-1"}
	cases := []struct {
		name    string
		arrange func(h *harness, s *server)
	}{
		{"a question about a card, for an intake workspace", func(_ *harness, s *server) { s.questions.toggle(testWorkspaceID, row) }},
		{"a question a standing workspace answers itself", func(h *harness, s *server) {
			directQuestionCases[0].arrange(h)
			s.questions.toggle(testWorkspaceID, row)
		}},
		{"a reply to the selected bubble", func(_ *harness, s *server) {
			s.selectionMu.Lock()
			defer s.selectionMu.Unlock()
			s.setSelection(testWorkspaceID, &selectionState{selection: selectionOf(selectionResponse, row, centerRow())})
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h, log := newLoggedHarness(t)
			s := h.Server.(*server)
			tc.arrange(h, s)
			h.Feed.onTextRead = func() { h.Server.ReleaseWorkspace(testWorkspaceID) }

			// Act.
			resp, err := h.Client.SubmitPrompt(context.Background(), connect.NewRequest(submitRequest()))

			// Assert.
			if err != nil || resp.Msg.GetError().GetTransferringAway() == nil {
				t.Fatalf("SubmitPrompt = (%v, %v), want transferring_away", resp, err)
			}
			if h.Prompts.submits != 0 || len(h.Verbs.intakeQuestions) != 0 {
				t.Fatalf("submits = %d, intake questions = %+v, want no delivery", h.Prompts.submits, h.Verbs.intakeQuestions)
			}
			recordOf(t, log, "INFO", opSubmit, "answered a typed refusal")
			if held := heldFor(s, testWorkspaceID); held != nil {
				t.Fatalf("held after the prompt = %q, want nothing", held)
			}
		})
	}
}

// TestARollbackTheReleaseOvertakesRollsNothingBack pins a confirmed rollback
// whose workspace is released while its plan is checked again: nothing is
// rolled back, and the rollback is the successor's.
func TestARollbackTheReleaseOvertakesRollsNothingBack(t *testing.T) {
	// Arrange.
	h, log := newLoggedHarness(t)
	seedPlannable(h)
	token := planToken(t, h, keepFilesPlan())
	h.Feed.onRollbackTarget = func() { h.Server.ReleaseWorkspace(testWorkspaceID) }

	// Act.
	resp, err := h.Client.RollBack(context.Background(), connect.NewRequest(rollBackRequest(token)))

	// Assert.
	if err != nil || resp.Msg.GetError().GetTransferringAway() == nil {
		t.Fatalf("RollBack = (%v, %v), want transferring_away", resp, err)
	}
	if len(h.Verbs.rollBackReq) != 0 {
		t.Fatalf("rollbacks performed = %+v, want none", h.Verbs.rollBackReq)
	}
	if held := heldFor(h.Server.(*server), testWorkspaceID); held != nil {
		t.Fatalf("held after the rollback = %q, want nothing", held)
	}
	if failed := log.at("ERROR"); len(failed) != 0 {
		t.Fatalf("errors = %+v, want none", failed)
	}
}

// TestAStepOfATransferAfterTheReleaseIsRecorded pins that a transfer's notice
// or its withdrawal, neither of which can follow the release, changes nothing
// and says so at ERROR.
func TestAStepOfATransferAfterTheReleaseIsRecorded(t *testing.T) {
	cases := []struct {
		name string
		step func(s Server)
		op   string
	}{
		{name: "the notice", step: func(s Server) { s.PushTransferred(testWorkspaceID, "127.0.0.1:4242") }, op: "daemon.server.transferred"},
		{name: "its withdrawal", step: func(s Server) { s.RetractTransferred(testWorkspaceID) }, op: "daemon.server.transfer_retracted"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h, log := releasedServer(t)

			// Act.
			tc.step(h.Server)

			// Assert.
			rec := recordOf(t, log, "ERROR", tc.op, "a step of a workspace's transfer came after the workspace was released; it changed nothing")
			if rec.Context[dlog.KeyWorkspaceID] != string(testWorkspaceID) || rec.Context["invariant_violation"] == nil {
				t.Fatalf("record = %+v, want the workspace and the invariant it breaks", rec.Context)
			}
			if held := heldFor(h.Server.(*server), testWorkspaceID); held != nil {
				t.Fatalf("held after the step = %q, want nothing", held)
			}
		})
	}
}

// TestAnAttachedEditorKeepsItsHostView pins that a host view recomposed for an
// editor still on a released workspace states what it did before, and that the
// labels it states go with the editor's stream.
func TestAnAttachedEditorKeepsItsHostView(t *testing.T) {
	// Arrange.
	h, _ := newLoggedHarness(t)
	s := h.Server.(*server)
	holdEverything(h, testWorkspaceID)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	views := s.hostStateTopic(testWorkspaceID).Subscribe(ctx)
	h.Server.ReleaseWorkspace(testWorkspaceID)

	// Act.
	s.PublishHostWorkspace(context.Background(), testWorkspaceID)
	view := <-views
	cancel()
	for range views {
	}

	// Assert.
	if got := view.GetComposerEntries().GetUnanswered(); !slices.Equal(got, []string{"1.1"}) {
		t.Fatalf("unanswered labels = %q, want those stated before the release", got)
	}
	if left := heldFor(s, testWorkspaceID); left != nil {
		t.Fatalf("held once the editor left = %q, want nothing", left)
	}
}

func TestReleasingAWorkspaceTwiceInTheServerIsRecorded(t *testing.T) {
	// Arrange.
	h, log := releasedServer(t)

	// Act.
	h.Server.ReleaseWorkspace(testWorkspaceID)

	// Assert.
	recordOf(t, log, "ERROR", "daemon.server.release_workspace", "a workspace was released twice; the second release changed nothing")
}

// TestPerWorkspaceKeepsNothingForAReleasedWorkspace pins the lazy accessor's
// answer after a release: a retired entry the server does not hold.
func TestPerWorkspaceKeepsNothingForAReleasedWorkspace(t *testing.T) {
	// Arrange.
	h, _ := releasedServer(t)
	s := h.Server.(*server)
	m := map[ids.WorkspaceID]*publish.Topic[string]{}

	// Act.
	got := perWorkspace(s, m, testWorkspaceID)

	// Assert.
	if got == nil || !got.Retired() || len(m) != 0 {
		t.Fatalf("perWorkspace = %v with %d entries kept, want a retired entry and none kept", got, len(m))
	}
}
