package footer

import (
	"context"
	"errors"
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"

	"zettel/shared/ids"
	"zettel/shared/inflight"
)

// fakeRecords is the turn record's store, one row per workspace.
type fakeRecords struct {
	rows              map[ids.WorkspaceID]string
	readErr, writeErr error
	writes            int
}

func newFakeRecords() *fakeRecords { return &fakeRecords{rows: map[ids.WorkspaceID]string{}} }

func (f *fakeRecords) FooterTurnRecord(_ context.Context, ws ids.WorkspaceID) (string, error) {
	return f.rows[ws], f.readErr
}

func (f *fakeRecords) SetFooterTurnRecord(_ context.Context, ws ids.WorkspaceID, record string) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.writes++
	f.rows[ws] = record
	return nil
}

// fakeHistory is the conversation's record: each agent's book (the main
// agent's under ""), OLDEST first, served newest first perPage at a time.
type fakeHistory struct {
	books   map[string][]*conversationv1.HistoryEntryAt
	perPage int
	err     error
	// noPointer serves a page that says more remain but names no entry.
	noPointer bool
	// release, when set, holds every read until it closes.
	release chan struct{}
}

func newFakeHistory() *fakeHistory {
	return &fakeHistory{books: map[string][]*conversationv1.HistoryEntryAt{}, perPage: 100}
}

func (f *fakeHistory) ReadHistory(_ context.Context, _ ids.WorkspaceID, target *conversationv1.AgentId, after *conversationv1.HistoryPointer) (*conversationv1.HistoryPage, error) {
	if f.release != nil {
		<-f.release
	}
	if f.err != nil {
		return nil, f.err
	}
	book := f.books[target.GetValue()]
	end := len(book)
	if after != nil {
		for i, entry := range book {
			if entry.GetAt().GetValue() == after.GetValue() {
				end = i
			}
		}
	}
	page := &conversationv1.HistoryPage{Boundary: &conversationv1.HistoryPage_Floor{Floor: &conversationv1.HistoryFloor{}}}
	for i := end - 1; i >= 0 && len(page.Entries) < f.perPage; i-- {
		page.Entries = append(page.Entries, book[i])
	}
	if end > len(page.Entries) {
		page.Boundary = &conversationv1.HistoryPage_More{More: &conversationv1.HistoryMore{}}
		if f.noPointer {
			page.Entries[len(page.Entries)-1] = &conversationv1.HistoryEntryAt{}
		}
	}
	return page, nil
}

// file appends one activity to a book, placed afterMs after the turn's start,
// stamped with turn when it names one.
func (f *fakeHistory) file(book, turn string, afterMs int64, act *conversationv1.AgentActivity) {
	agent := mainAgent
	if book != "" {
		agent = &conversationv1.AgentId{Value: book}
	}
	entry := &conversationv1.HistoryEntryAt{
		At: &conversationv1.HistoryPointer{Value: "ptr-" + act.GetActivityId().GetValue()},
		Entry: &conversationv1.HistoryEntry{Entry: &conversationv1.HistoryEntry_AgentFrame{AgentFrame: &conversationv1.AgentFrame{
			AgentId: agent,
			Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{
				Update: &conversationv1.AgentUpdate_Activity{Activity: act},
			}},
		}}},
		Place: &conversationv1.HistoryEntryAt_RecordedPlace{RecordedPlace: &conversationv1.ConversationPlace{AtMs: instant.UnixMilli() + afterMs}},
	}
	if turn != "" {
		entry.Turn = &conversationv1.TurnId{Value: turn}
	}
	f.books[book] = append(f.books[book], entry)
}

// spend is one settled response of fresh input.
func spend(unit string, fresh uint64) *conversationv1.AgentActivity {
	return responseFrame(unit, "success", usage(0, fresh, 0, 0, 0))
}

var subagentID = &conversationv1.AgentId{Value: "agent-2"}

// successor is a daemon taking the running turn over, on the predecessor's
// records and the conversation's record.
func successor(t *testing.T, records *fakeRecords, history *fakeHistory, opts ...Option) *harness {
	t.Helper()
	all := []Option{WithTurnRecords(records)}
	if history != nil {
		all = append(all, WithTurnHistory(history))
	}
	h := newHarness(t, append(all, opts...)...)
	connected(h)
	return h
}

// attach stands the running turn on h and waits for what is read back.
func attach(t *testing.T, h *harness) {
	t.Helper()
	at := instant
	h.r.OnTurnRunningAtAttach(testWS, testTurnID, &at, nil)
	awaitReadBack(t)
}

func awaitReadBack(t *testing.T) {
	t.Helper()
	if err := inflight.Default.AwaitIdleFor(context.Background(), []string{string(testWS)}); err != nil {
		t.Fatalf("await the read back: %v", err)
	}
}

func cellContext(t *testing.T, h *harness) string {
	t.Helper()
	return h.view(t).GetStrip().GetTokens().GetContext().GetText()
}

// predecessor is a daemon watching a turn that opened on 300k of context, spent
// 700k on the main agent and 300k on a detached subagent it spawned before
// this turn and 40k the subagent spent in it.
func predecessor(t *testing.T, records *fakeRecords, history *fakeHistory, opts ...Option) *harness {
	t.Helper()
	h := newHarness(t, append([]Option{WithTurnRecords(records)}, opts...)...)
	connected(h)
	h.r.SetTurn(testWS, &TurnStarted{ID: "turn-0", At: instant})
	h.r.OnDetachedWork(testWS, mainAgent, detachedSubagentWork("work-1", "agent-2", "Explore"))
	h.r.OnActivity(testWS, subagentID, spend("sub-old", 300_000))
	history.file("agent-2", "turn-0", -60_000, spend("sub-old", 300_000))
	readContext(h, 300_000)
	h.r.SetTurn(testWS, &TurnStarted{ID: testTurnID, At: instant})
	h.r.OnActivity(testWS, mainAgent, spend("main-1", 700_000))
	history.file("", string(testTurnID), 1_000, spend("main-1", 700_000))
	h.r.OnActivity(testWS, subagentID, spend("sub-1", 40_000))
	history.file("agent-2", string(testTurnID), 2_000, spend("sub-1", 40_000))
	return h
}

func TestATurnTakenOverMidwayKeepsItsWholeAccounting(t *testing.T) {
	tests := []struct {
		name string
		// before is what the predecessor watched after the turn's spend.
		before []int64
		// gap is the context the successor reads before it attaches.
		gap []int64
		// live redelivers the units on the successor's watches, as a
		// handover's catch-up does; a restart opens them tail-only.
		live        bool
		after       []int64
		wantContext string
	}{
		{name: "a handover before any compaction", before: []int64{400_000}, gap: []int64{400_000}, live: true, after: []int64{420_000}, wantContext: "+120k context"},
		{name: "a restart before any compaction", before: []int64{400_000}, after: []int64{420_000}, wantContext: "+120k context"},
		{name: "a handover after a compaction", before: []int64{400_000, 50_000}, gap: []int64{50_000}, live: true, after: []int64{82_000}, wantContext: "+32k context"},
		{name: "a restart after a compaction", before: []int64{400_000, 50_000}, after: []int64{82_000}, wantContext: "+32k context"},
		{name: "a compaction no daemon watched", before: []int64{400_000}, gap: []int64{50_000}, after: []int64{82_000}, wantContext: "+32k context"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			records, history := newFakeRecords(), newFakeHistory()
			readContext(predecessor(t, records, history), tt.before...)
			// spent after the predecessor stopped watching
			history.file("", string(testTurnID), 3_000, spend("main-2", 10_000))
			history.file("agent-2", "", 4_000, spend("sub-2", 5_000))
			h := successor(t, records, history)
			h.r.OnDetachedWork(testWS, mainAgent, detachedSubagentWork("work-1", "agent-2", "Explore"))
			readContext(h, tt.gap...)

			// Act
			attach(t, h)
			if tt.live {
				h.r.OnActivity(testWS, mainAgent, spend("main-1", 700_000))
				h.r.OnActivity(testWS, subagentID, spend("sub-1", 40_000))
				h.r.OnActivity(testWS, subagentID, spend("sub-old", 300_000))
			}
			readContext(h, tt.after...)

			// Assert
			if got := cellText(t, h); got != "710k new input" {
				t.Fatalf("cell input = %q, want the main agent's whole turn once", got)
			}
			if got := h.r.stateLocked(testWS).tok.sum().misses; got != 1_055_000 {
				t.Fatalf("spend = %d, want 1055000: every agent, each unit once", got)
			}
			if got := cellContext(t, h); got != tt.wantContext {
				t.Fatalf("cell context = %q, want %q", got, tt.wantContext)
			}
		})
	}
}

func TestACarriedAgentsSpendStillLeavesWhenItRetiresAfterATakeover(t *testing.T) {
	// Arrange
	records, history := newFakeRecords(), newFakeHistory()
	predecessor(t, records, history)
	h := successor(t, records, history)
	h.r.OnDetachedWork(testWS, mainAgent, detachedSubagentWork("work-1", "agent-2", "Explore"))
	attach(t, h)

	// Act
	h.r.OnAgentTerminal(testWS, subagentID, nil, completed(), nil)

	// Assert
	if got := h.r.stateLocked(testWS).tok.sum().misses; got != 740_000 {
		t.Fatalf("spend = %d, want 740000: the carried 300k leaves, the turn's own stays", got)
	}
}

func TestASubagentSpawnedWhileNoDaemonWatchedIsReadBack(t *testing.T) {
	// Arrange
	records, history := newFakeRecords(), newFakeHistory()
	history.file("", string(testTurnID), 1_000, &conversationv1.AgentActivity{
		ActivityId: &conversationv1.AgentActivityId{Value: "spawn-1"},
		Item: &conversationv1.AgentActivity_Subagent{Subagent: &conversationv1.AgentSubagent{
			Result: &conversationv1.AgentSubagent_Start{Start: &conversationv1.AgentSubagentStart{
				CreatedAgentId: &conversationv1.AgentId{Value: "agent-9"},
			}},
		}},
	})
	history.file("agent-9", "", 2_000, spend("sub-9", 7_000))
	h := successor(t, records, history)

	// Act
	attach(t, h)

	// Assert
	if got := h.r.stateLocked(testWS).tok.sum().misses; got != 7_000 {
		t.Fatalf("spend = %d, want the spawned agent's 7000", got)
	}
}

func TestTheReadBackPagesToTheTurnsStart(t *testing.T) {
	// Arrange
	records, history := newFakeRecords(), newFakeHistory()
	history.perPage = 1
	history.file("", "turn-0", -10_000, spend("old", 999_000))
	history.file("", string(testTurnID), 1_000, spend("main-1", 1_000))
	history.file("", string(testTurnID), 2_000, spend("main-2", 2_000))
	h := successor(t, records, history)

	// Act
	attach(t, h)

	// Assert
	if got := cellText(t, h); got != "3k new input" {
		t.Fatalf("cell input = %q, want both pages of this turn and nothing of the last", got)
	}
}

func TestTheAlarmSurvivesATakeover(t *testing.T) {
	// Arrange: no history, so only the record states the alarm.
	records, history := newFakeRecords(), newFakeHistory()
	predecessor(t, records, history, WithTokenAlarmThreshold(500_000))
	h := successor(t, records, nil, WithTokenAlarmThreshold(500_000))

	// Act
	attach(t, h)

	// Assert
	if h.view(t).GetStrip().GetTokens().GetAlarm() == nil {
		t.Fatal("the alarm glyph is gone")
	}
	if got := h.view(t).GetExpanded().GetTokens().GetAlarm().GetText(); !strings.HasPrefix(got, "expensive turn") {
		t.Fatalf("alarm sentence = %q, want the predecessor's", got)
	}
}

func TestAnIdleFooterRestoresNothingFromTheRecord(t *testing.T) {
	// Arrange
	records, history := newFakeRecords(), newFakeHistory()
	predecessor(t, records, history)

	// Act: the successor finds no turn running.
	h := successor(t, records, history)

	// Assert
	if got := cellText(t, h); got != idleFigure {
		t.Fatalf("cell input = %q, want the idle figure", got)
	}
	if h.view(t).GetStrip().GetTokens().GetContext() != nil {
		t.Fatalf("cell context = %q, want none", cellContext(t, h))
	}
}

func TestAChangeThatMovesNothingWritesNoRecord(t *testing.T) {
	// Arrange
	records, history := newFakeRecords(), newFakeHistory()
	h := predecessor(t, records, history)
	written := records.writes

	// Act
	h.r.OnActivity(testWS, mainAgent, spend("main-1", 700_000))

	// Assert
	if records.writes != written {
		t.Fatalf("writes = %d, want %d: a repeated frame moves nothing the record holds", records.writes, written)
	}
}

func TestAnUnusableRecordLeavesTheTurnReadFromItsConversation(t *testing.T) {
	tests := []struct {
		name    string
		record  string
		readErr error
		wantOp  string
		wantLvl string
	}{
		{name: "none was kept", wantOp: "daemon.footer.turn_record_absent", wantLvl: "info"},
		{name: "it cannot be read", readErr: errors.New("disk"), wantOp: "daemon.footer.turn_record_load", wantLvl: "error"},
		{name: "it is not a record", record: "{", wantOp: "daemon.footer.turn_record_load", wantLvl: "error"},
		{name: "it is an earlier turn's", record: `{"turn":"turn-0","context":{"baseline":1}}`, wantOp: "daemon.footer.turn_record_of_another_turn", wantLvl: "info"},
		{name: "a carried unit cannot be read", record: `{"turn":"turn-1","context":{},"carried":[{"unit":"u","agent":"a","usage":7}]}`, wantOp: "daemon.footer.turn_record_load", wantLvl: "error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			records, history := newFakeRecords(), newFakeHistory()
			records.readErr = tt.readErr
			if tt.record != "" {
				records.rows[testWS] = tt.record
			}
			history.file("", string(testTurnID), 1_000, spend("main-1", 5_000))
			h := successor(t, records, history)

			// Act
			attach(t, h)

			// Assert
			if !hasLevel(h.log.Records(), tt.wantLvl, tt.wantOp) {
				t.Fatalf("no %s %s record; got %+v", tt.wantLvl, tt.wantOp, h.log.Records())
			}
			if got := cellText(t, h); got != "5k new input" {
				t.Fatalf("cell input = %q, want the conversation's 5k", got)
			}
		})
	}
}

func TestAnUnreadableBookIsRecorded(t *testing.T) {
	tests := []struct {
		name string
		fail func(*fakeHistory)
	}{
		{name: "the read fails", fail: func(f *fakeHistory) { f.err = errors.New("shim gone") }},
		{name: "a page names no older entry", fail: func(f *fakeHistory) { f.perPage, f.noPointer = 1, true }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			records, history := newFakeRecords(), newFakeHistory()
			history.file("", string(testTurnID), 1_000, spend("main-1", 1_000))
			history.file("", string(testTurnID), 2_000, spend("main-2", 2_000))
			tt.fail(history)
			h := successor(t, records, history)

			// Act
			attach(t, h)

			// Assert
			if !hasLevel(h.log.Records(), "error", "daemon.footer.turn_backfill") {
				t.Fatalf("no ERROR record; got %+v", h.log.Records())
			}
		})
	}
}

func TestAFailedRecordWriteIsRecorded(t *testing.T) {
	// Arrange
	records := newFakeRecords()
	records.writeErr = errors.New("disk full")
	h := successor(t, records, nil)

	// Act
	h.r.SetTurn(testWS, &TurnStarted{ID: testTurnID, At: instant})

	// Assert
	if !hasLevel(h.log.Records(), "error", "daemon.footer.turn_record_persist") {
		t.Fatalf("no ERROR record; got %+v", h.log.Records())
	}
}

func TestAReadBackThatLandsAfterTheNextTurnIsDropped(t *testing.T) {
	// Arrange
	records, history := newFakeRecords(), newFakeHistory()
	history.release = make(chan struct{})
	history.file("", string(testTurnID), 1_000, spend("main-1", 5_000))
	h := successor(t, records, history)
	at := instant
	h.r.OnTurnRunningAtAttach(testWS, testTurnID, &at, nil)

	// Act
	h.r.SetTurn(testWS, &TurnStarted{ID: "turn-2", At: instant})
	close(history.release)
	awaitReadBack(t)

	// Assert
	if got := h.r.stateLocked(testWS).tok.sum().misses; got != 0 {
		t.Fatalf("spend = %d, want the next turn's nothing", got)
	}
}
