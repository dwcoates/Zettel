package feed

import (
	"context"
	"errors"
	"strings"
	"testing"

	"zettel/daemon/internal/state/promptstate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	kinds "zettel/daemon/internal/detachedkindtest"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/storereader"
)

// loadThrough walks reader-1 from above its oldest held row (from the newest
// page when it holds none) to the prompt row of TURN, and answers the pages
// handed over, oldest-so-far last, with the outcome. Reader-1 then holds them.
func (h *harness) loadThrough(turn string) ([]*frontendv1.FeedPage, *frontendv1.FeedId, error) {
	h.t.Helper()
	var pages []*frontendv1.FeedPage
	reached, err := h.resolver.LoadThrough(context.Background(), testWorkspace, h.heldKey("reader-1"),
		&frontendv1.FeedId{Value: h.promptRowID(turn)},
		func(page *frontendv1.FeedPage) error {
			pages = append(pages, page)
			if h.held == nil {
				h.held = map[testReader]string{}
			}
			h.hold("reader-1", page)
			return nil
		})
	return pages, reached, err
}

// heldKey is READER's oldest held row's order key, nil when it holds none.
func (h *harness) heldKey(reader testReader) *string {
	key, ok := h.held[reader]
	if !ok {
		return nil
	}
	return &key
}

func TestLoadThroughATargetAlreadyLoadedHandsOverNoPage(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(3, promptsBook(5))
	h.openPage(rootFeed(), "reader-1")

	// Act.
	pages, reached, err := h.loadThrough("turn-3")

	// Assert.
	if err != nil || reached.GetValue() != h.promptRowID("turn-3") {
		t.Fatalf("LoadThrough = %v, %v; want reached", reached, err)
	}
	if len(pages) != 0 {
		t.Fatalf("pages = %d, want none for a target already loaded", len(pages))
	}
}

func TestLoadThroughHandsOverEveryPageDownToTheTarget(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(2, promptsBook(7))
	h.openPage(rootFeed(), "reader-1")

	// Act.
	pages, _, err := h.loadThrough("turn-1")

	// Assert: every page between, in walk order.
	if err != nil {
		t.Fatalf("LoadThrough: %v", err)
	}
	var got []string
	for _, page := range pages {
		got = append(got, strings.Join(rowIDs(pageRows(t, page)), ","))
	}
	want := []string{h.promptRowIDs("turn-3", "turn-4"), h.promptRowIDs("turn-1", "turn-2")}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("pages = %v, want %v", got, want)
	}
}

func TestANextAfterLoadThroughContinuesBelowItsOldestPage(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(2, promptsBook(7))
	h.openPage(rootFeed(), "reader-1")
	if _, _, err := h.loadThrough("turn-2"); err != nil {
		t.Fatalf("LoadThrough: %v", err)
	}

	// Act.
	page := h.nextPage("reader-1")

	// Assert.
	if got, want := strings.Join(rowIDs(pageRows(t, page)), ","), h.promptRowIDs("turn-0"); got != want {
		t.Fatalf("next page = %v, want %v", got, want)
	}
}

func TestLoadThroughATargetTheConversationNeverHadIsNotFound(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(2, promptsBook(5))
	h.openPage(rootFeed(), "reader-1")

	// Act.
	pages, _, err := h.loadThrough("turn-absent")

	// Assert: the walk reached the start, every page of it handed over.
	if !errors.Is(err, ErrTargetNotFound) {
		t.Fatalf("LoadThrough err = %v, want ErrTargetNotFound", err)
	}
	if len(pages) != 2 {
		t.Fatalf("pages = %d, want the two older pages walked", len(pages))
	}
}

func TestLoadThroughWhoseReadFailsMidWalkKeepsWhatItHandedOver(t *testing.T) {
	// Arrange: the second older read fails.
	h := newHarness(t)
	store := h.mainBook(2, promptsBook(7))
	h.openPage(rootFeed(), "reader-1")
	store.failFrom = 3

	// Act.
	pages, _, err := h.loadThrough("turn-0")

	// Assert.
	if !errors.Is(err, ErrHistoryUnavailable) {
		t.Fatalf("LoadThrough err = %v, want ErrHistoryUnavailable", err)
	}
	if len(pages) != 1 {
		t.Fatalf("pages = %d, want the one page read before the failure", len(pages))
	}
	if got, want := strings.Join(rowIDs(pageRows(t, h.nextPageAfterRecovery(store))), ","), h.promptRowIDs("turn-1", "turn-2"); got != want {
		t.Fatalf("next page after recovery = %v, want %v: the walk stays where the handed-over page left it", got, want)
	}
}

// nextPageAfterRecovery heals the store and asks reader-1's next page.
func (h *harness) nextPageAfterRecovery(store *fakeHistory) *frontendv1.FeedPage {
	h.t.Helper()
	store.mu.Lock()
	store.failFrom = 0
	store.mu.Unlock()
	return h.nextPage("reader-1")
}

func TestLoadThroughWithNoWalkStandingBeginsAtTheNewestPage(t *testing.T) {
	// Arrange: a reader that never opened.
	h := newHarness(t)
	h.mainBook(3, promptsBook(5))

	// Act.
	pages, _, err := h.loadThrough("turn-3")

	// Assert.
	if err != nil {
		t.Fatalf("LoadThrough: %v", err)
	}
	if len(pages) != 1 || strings.Join(rowIDs(pageRows(t, pages[0])), ",") != h.promptRowIDs("turn-2", "turn-3", "turn-4") {
		t.Fatalf("pages = %v, want the newest page alone", pages)
	}
}

func TestLoadThroughWhosePageCannotBeHandedOverFails(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(2, promptsBook(5))
	h.openPage(rootFeed(), "reader-1")
	gone := errors.New("the reader went away")

	// Act.
	_, err := h.resolver.LoadThrough(context.Background(), testWorkspace, h.heldKey("reader-1"),
		&frontendv1.FeedId{Value: h.promptRowID("turn-0")},
		func(*frontendv1.FeedPage) error { return gone })

	// Assert.
	if !errors.Is(err, gone) {
		t.Fatalf("LoadThrough err = %v, want the hand-over's own error", err)
	}
}

// ---- LoadOlder: a feature reading past the oldest loaded row ----

func TestLoadOlderPushesTheOlderPagesRows(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(3, promptsBook(5))
	rows := h.follow(rootFeed(), "reader-1")

	// Act.
	if _, err := h.resolver.LoadOlder(context.Background(), testWorkspace); err != nil {
		t.Fatalf("LoadOlder: %v", err)
	}
	sentinel := h.sendSentinel()

	// Assert.
	if got, want := strings.Join(pushedBefore(t, rows, sentinel), ","), h.promptRowIDs("turn-0", "turn-1"); got != want {
		t.Fatalf("pushed %v, want %v", got, want)
	}
}

func TestLoadOlderAtTheConversationsStartLoadsNothing(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	store := h.mainBook(3, promptsBook(2))
	h.openPage(rootFeed(), "reader-1")

	// Act.
	loaded, err := h.resolver.LoadOlder(context.Background(), testWorkspace)

	// Assert.
	if err != nil || loaded {
		t.Fatalf("LoadOlder = %v, %v; want nothing loaded", loaded, err)
	}
	if got := store.readCount(); got != 1 {
		t.Fatalf("reads = %d, want no read past the start", got)
	}
}

func TestLoadThroughWithNoSourceIsHistoryUnavailableNotNotFound(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	h.mainBook(2, promptsBook(4)).noSource = true
	h.openPage(rootFeed(), "reader-1")

	// Act.
	_, _, err := h.loadThrough("turn-0")

	// Assert: no shim to read from says nothing about where the target is.
	if !errors.Is(err, ErrHistoryUnavailable) || !errors.Is(err, ErrNoHistorySource) {
		t.Fatalf("LoadThrough err = %v, want ErrHistoryUnavailable wrapping ErrNoHistorySource", err)
	}
}

func TestFindRowLoadsOlderPagesUntilTheRowsTextReads(t *testing.T) {
	// Arrange: only the newest page is loaded, or none is.
	tests := []struct {
		name   string
		opened bool
	}{
		{name: "from below the page a reader drew", opened: true},
		{name: "in a feed no reader drew"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			h.mainBook(2, promptsBook(7))
			if tc.opened {
				h.openPage(rootFeed(), "reader-1")
			}
			row := &frontendv1.FeedId{Value: h.promptRowID("turn-1")}

			// Act.
			err := h.resolver.FindRow(context.Background(), testWorkspace, row)

			// Assert.
			if err != nil {
				t.Fatalf("FindRow: %v", err)
			}
			if _, ok := h.resolver.BubbleText(testWorkspace, row); !ok {
				t.Fatal("the row's text does not read once the row was found")
			}
		})
	}
}

// mergeTabPromptRow is the row of TURN's prompt in the merge tab of LEASE.
func mergeTabPromptRow(lease ids.LeaseID, turn string) *frontendv1.FeedId {
	return testEncode(feedid.Ref{WS: testWorkspace, Feed: feedid.Feed{Merge: &lease}, Row: feedid.RowKey{Kind: feedid.KindPrompt, ID: turn}})
}

func TestFindRowFindsAMergeTabsRowOnTheRootsPages(t *testing.T) {
	// Arrange: a merge tab is no agent's book, and its turn is on an old page
	// of the main agent's.
	h := newHarness(t)
	h.mainBook(2, promptsBook(7))
	lease := ids.LeaseID("lease-7")
	h.addresses = map[ids.TurnID]*promptstate.OutputAddress{"turn-1": recordedTabAddress(lease)}
	row := mergeTabPromptRow(lease, "turn-1")

	// Act.
	err := h.resolver.FindRow(context.Background(), testWorkspace, row)

	// Assert.
	if err != nil {
		t.Fatalf("FindRow: %v", err)
	}
	if _, ok := h.resolver.CardText(testWorkspace, row); !ok {
		t.Fatal("the row's text does not read once the row was found")
	}
}

// activityEntry is one activity on AGENT's book.
func activityEntry(agent *conversationv1.AgentId, activity *conversationv1.AgentActivity) bookEntry {
	return bookEntry{entry: frameEntry(agent, &conversationv1.AgentUpdate{Update: &conversationv1.AgentUpdate_Activity{Activity: activity}})}
}

// nestedShell arranges a detached shell with output, started by a subagent of a
// subagent, with no page of any book loaded. It answers the books and the
// shell's output row.
func nestedShell(h *harness) (*fakeHistory, *frontendv1.FeedId) {
	sub, nested := &conversationv1.AgentId{Value: "agent-sub"}, &conversationv1.AgentId{Value: "agent-nested"}
	store := h.mainBook(2, append([]bookEntry{activityEntry(mainAgent(), spawnCall("toolu_spawn", sub))}, promptsBook(4)...))
	store.books["agent-sub"] = newestFirst([]bookEntry{activityEntry(sub, spawnCall("toolu_spawn_nested", nested))})
	store.books["agent-nested"] = newestFirst([]bookEntry{activityEntry(nested, bashCall("toolu_bash", "npm test"))})
	h.bashUnplaced("toolu_bash", tailOf("compiling"))
	h.announceDetachment(mainAgent(), nil, "toolu_bash", "toolu_bash", kinds.Bash())
	return store, testEncode(feedid.Ref{WS: testWorkspace, Feed: shellSubFeed("toolu_bash"), Row: feedid.RowKey{Kind: feedid.KindDetachedShell, ID: "toolu_bash"}})
}

func TestFindRowFindsAShellsOutputOnThePagesOfTheAgentThatStartedIt(t *testing.T) {
	// Arrange
	h := newHarness(t)
	_, row := nestedShell(h)
	if _, ok := h.resolver.CardText(testWorkspace, row); ok {
		t.Fatal("arrange: the shell's output already reads")
	}

	// Act
	err := h.resolver.FindRow(context.Background(), testWorkspace, row)

	// Assert
	if err != nil {
		t.Fatalf("FindRow: %v", err)
	}
	if _, ok := h.resolver.CardText(testWorkspace, row); !ok {
		t.Fatal("the shell's output does not read once its row was found")
	}
}

func TestFindRowTellsAShellThatIsGoneFromOneItCouldNotLookFor(t *testing.T) {
	absent := testEncode(feedid.Ref{WS: testWorkspace, Feed: shellSubFeed("toolu_absent"), Row: feedid.RowKey{Kind: feedid.KindDetachedShell, ID: "toolu_absent"}})
	tests := []struct {
		name string
		// failFrom is the first read that fails, 0 for none. The main agent's
		// five entries are read in three pages.
		failFrom int
		failWith error
		want     error
	}{
		{name: "every agent's pages were read", want: ErrTargetNotFound},
		{name: "a subagent's pages could not be", failFrom: 4, want: ErrHistoryUnavailable},
		{name: "the store holds nothing for a subagent", failFrom: 4, failWith: &storereader.Refusal{Arm: storereader.ArmUnknownAgent}, want: ErrTargetNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			store, _ := nestedShell(h)
			store.failFrom, store.failWith = tc.failFrom, tc.failWith

			// Act
			err := h.resolver.FindRow(context.Background(), testWorkspace, absent)

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("FindRow = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFindRowTellsASubagentsRowThatIsGoneFromOneItCouldNotLookFor(t *testing.T) {
	sub := feedid.Feed{Agent: &conversationv1.AgentId{Value: "agent-sub"}}
	absent := testEncode(feedid.Ref{WS: testWorkspace, Feed: sub, Row: feedid.RowKey{Kind: feedid.KindDetachedShell, ID: "toolu_absent"}})
	tests := []struct {
		name     string
		failWith error
		want     error
	}{
		{name: "the store holds nothing for the subagent", failWith: &storereader.Refusal{Arm: storereader.ArmUnknownAgent}, want: ErrTargetNotFound},
		{name: "the subagent's pages could not be read", want: ErrHistoryUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			h := newHarness(t)
			store := h.mainBook(2, promptsBook(4))
			store.failFrom, store.failWith = 1, tc.failWith

			// Act
			err := h.resolver.FindRow(context.Background(), testWorkspace, absent)

			// Assert
			if !errors.Is(err, tc.want) {
				t.Fatalf("FindRow = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestFindRowTellsARowThatIsGoneFromOneItCouldNotLookFor(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(h *harness)
		ws      ids.WorkspaceID
		row     func(h *harness) string
		want    error
	}{
		{name: "a row the conversation never had", ws: testWorkspace, want: ErrTargetNotFound,
			row: func(h *harness) string { return h.promptRowID("turn-absent") }},
		{name: "a merge tab's row the conversation never had", ws: testWorkspace, want: ErrTargetNotFound,
			row: func(*harness) string { return mergeTabPromptRow("lease-7", "turn-absent").GetValue() }},
		{name: "a row that does not decode", ws: testWorkspace, want: ErrTargetNotFound,
			row: func(*harness) string { return "not a row" }},
		{name: "another workspace's row", ws: "ws-other", want: ErrTargetNotFound,
			row: func(h *harness) string { return h.promptRowID("turn-1") }},
		{name: "no source to read from", ws: testWorkspace, want: ErrHistoryUnavailable, arrange: func(h *harness) {
			h.mainBook(2, promptsBook(4)).noSource = true
		}, row: func(h *harness) string { return h.promptRowID("turn-0") }},
		{name: "a merge tab's row with no source to read from", ws: testWorkspace, want: ErrHistoryUnavailable, arrange: func(h *harness) {
			h.mainBook(2, promptsBook(4)).noSource = true
		}, row: func(*harness) string { return mergeTabPromptRow("lease-7", "turn-0").GetValue() }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t)
			h.mainBook(2, promptsBook(4))
			if tc.arrange != nil {
				tc.arrange(h)
			}

			// Act.
			err := h.resolver.FindRow(context.Background(), tc.ws, &frontendv1.FeedId{Value: tc.row(h)})

			// Assert.
			if !errors.Is(err, tc.want) {
				t.Fatalf("FindRow = %v, want %v", err, tc.want)
			}
		})
	}
}
