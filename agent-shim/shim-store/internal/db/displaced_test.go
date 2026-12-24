package db

import (
	"errors"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// proseGrowing is a response still being written: progress.
func proseGrowing(markdown string) *conversationv1.AgentResponse {
	return &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{Update: &conversationv1.AgentResponseUpdate{NewMarkdown: markdown}}}
}

// thinkingOn is a thinking block still being written: progress.
func thinkingOn() *conversationv1.AgentThinking {
	return &conversationv1.AgentThinking{Result: &conversationv1.AgentThinking_Update{Update: &conversationv1.AgentThinkingUpdate{
		Reasoning: &conversationv1.AgentThinkingUpdate_Withheld{Withheld: &conversationv1.AgentThinkingWithheld{}},
	}}}
}

// subagentGoing is a subagent's report of a run still going: progress.
func subagentGoing(createdAgentID string) *conversationv1.AgentSubagent {
	start := subagentStart(createdAgentID).GetStart()
	return &conversationv1.AgentSubagent{Result: &conversationv1.AgentSubagent_Update{Update: &conversationv1.AgentSubagentUpdate{
		Prompt: start.GetPrompt(), CreatedAgentId: start.GetCreatedAgentId(),
	}}}
}

// bashBeat is the vendor saying a shell call is still alive: progress.
func bashBeat() *conversationv1.AgentBash {
	return &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Progress{Progress: &conversationv1.AgentToolCallProgress{LastProgressAtMs: 1}}}
}

// bashOutput is a detached run's latest output, which is not progress.
func bashOutput() *conversationv1.AgentBash {
	return &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Tail{Tail: &conversationv1.AgentBashTail{Text: "ok"}}}
}

// unitEntry is one write of the unit under settledKey, with ITEM as its content.
func unitEntry(writeID string, item any) *storev1.StoreEntry {
	return pageEntry(writeID, settledKey, "agent-1", frameItem(activityFrame("agent-1", "unit-1", item)))
}

// progressWrite is one streamed fragment of the response under settledKey.
func progressWrite(writeID, markdown string) *storev1.StoreEntry {
	return unitEntry(writeID, proseGrowing(markdown))
}

func sameBatch(entries ...*storev1.StoreEntry) []*storev1.StoreEntry { return entries }

// forgotten lands WRITES and takes their ledger rows out again: what a later
// build of this store leaves for a write its row still names.
func forgotten(t *testing.T, d *DB, writes ...*storev1.StoreEntry) {
	t.Helper()
	writeOK(t, d, writes...)
	for _, write := range writes {
		if _, err := d.sql.Exec(`DELETE FROM write_ledger WHERE write_id = ?`, write.GetWriteId()); err != nil {
			t.Fatalf("taking %q out of the ledger: %v", write.GetWriteId(), err)
		}
	}
}

// ---- which displaced writes are remembered ----

// TestADisplacedWriteIsRememberedUnlessItIsProgress takes a row from a write the
// ledger does not hold.
func TestADisplacedWriteIsRememberedUnlessItIsProgress(t *testing.T) {
	tests := []struct {
		name   string
		writes []*storev1.StoreEntry
		want   bool
	}{
		{"a response fragment", sameBatch(progressWrite("s-1", "a"), progressWrite("s-2", "b")), false},
		{"a thinking fragment", sameBatch(unitEntry("s-1", thinkingOn()), unitEntry("s-2", thinkingOn())), false},
		{"a subagent's report", sameBatch(unitEntry("s-1", subagentGoing("agent-2")), unitEntry("s-2", subagentGoing("agent-2"))), false},
		{"a shell call's beat", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashSuccess())), false},

		{"a response's start", sameBatch(unitWrite("s-1", ""), progressWrite("s-2", "a")), true},
		{"a response's conclusion", sameBatch(unitWrite("s-1", "said"), unitWrite("s-2", "said better")), true},
		{"a subagent's start", sameBatch(unitEntry("s-1", subagentStart("agent-2")), unitEntry("s-2", subagentGoing("agent-2"))), true},
		{"a shell call's start", sameBatch(unitEntry("s-1", bashStart()), unitEntry("s-2", bashSuccess())), true},
		{"a shell call's output", sameBatch(unitEntry("s-1", bashOutput()), unitEntry("s-2", bashSuccess())), true},
		{"a permission gate", sameBatch(permissionLine("p1", "agent-1", true), permissionLine("p1", "agent-1", false)), true},
		{"a question", sameBatch(questionLine("q1", "agent-1", true), questionLine("q1", "agent-1", false)), true},
		{"a prompt", sameBatch(
			pageEntry("s-1", "prompt:turn-1", "agent-1", promptItem("agent-1")),
			pageEntry("s-2", "prompt:turn-1", "agent-1", promptItem("agent-1"))), true},
		{"an agent's ending", sameBatch(
			pageEntry("s-1", "terminal:turn-1", "agent-1", frameItem(successFrame("agent-1"))),
			pageEntry("s-2", "terminal:turn-1", "agent-1", frameItem(failureFrame("agent-1")))), true},
		{"a detached announcement", sameBatch(
			pageEntry("s-1", "detached:work-1", "agent-1", frameItem(detachedFrame("agent-1", createdWork("work-1", bashWork())))),
			pageEntry("s-2", "detached:work-1", "agent-1", frameItem(detachedFrame("agent-1", createdWork("work-1", bashWork()))))), true},
		{"a detached run's row", sameBatch(bashEntry("s-1", "bash:run-1", "run-1", bashStart()), bashEntry("s-2", "bash:run-1", "run-1", bashSuccess())), true},
		{"a detached run's output row", sameBatch(bashEntry("s-1", "bash:run-1", "run-1", bashOutput()), bashEntry("s-2", "bash:run-1", "run-1", bashSuccess())), true},
		{"a session fact", sameBatch(sessionUpdateEntry("s-1", "session:1"), sessionUpdateEntry("s-2", "session:1")), true},
		{"a hook line", sameBatch(hookEntry("s-1", "h1", startedHook()), hookEntry("s-2", "h1", failedHook())), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			forgotten(t, d, tc.writes[0])

			// Act
			writeOK(t, d, tc.writes[1])

			// Assert
			if got := ledgerHas(t, d, tc.writes[0].GetWriteId()); got != tc.want {
				t.Fatalf("displaced write in the ledger = %t, want %t", got, tc.want)
			}
			if !ledgerHas(t, d, tc.writes[1].GetWriteId()) {
				t.Fatal("the write that took the row is not in the ledger")
			}
		})
	}
}

func TestADisplacedWriteAlreadyInTheLedgerKeepsItsRow(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, unitWrite("s-1", ""))
	before := scalar[int64](t, d, `SELECT write_seq FROM write_ledger WHERE write_id = 's-1'`)

	// Act
	writeOK(t, d, unitWrite("s-2", "said"))

	// Assert
	if after := scalar[int64](t, d, `SELECT write_seq FROM write_ledger WHERE write_id = 's-1'`); after != before {
		t.Fatalf("the ledger row moved from write_seq %d to %d", before, after)
	}
}

func TestADisplacedFilePlaneWriteIsNotAddedBackOnceSwept(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	forgotten(t, d, onFilePlane(unitWrite("f-1", "")))

	// Act
	writeOK(t, d, unitWrite("s-1", "said"))

	// Assert
	if ledgerHas(t, d, "f-1") {
		t.Fatal("a swept file-plane write came back with no source, so nothing would ever sweep it")
	}
}

func TestAConclusionSaidAgainIsNotDisplaced(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	forgotten(t, d, unitWrite("s-end", "said"))

	// Act
	writeOK(t, d, unitWrite("s-late", ""))

	// Assert: the row names the conclusion, so only the late write needs a row.
	if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-end" {
		t.Fatalf("the row names %q, want the conclusion", got)
	}
	if !ledgerHas(t, d, "s-late") || ledgerHas(t, d, "s-end") {
		t.Fatalf("ledger has the late write %t and the conclusion %t, want true and false", ledgerHas(t, d, "s-late"), ledgerHas(t, d, "s-end"))
	}
}

// ---- a write only the entry row can answer for ----

func TestAWriteTheLedgerDoesNotHoldIsAbsorbed(t *testing.T) {
	tests := []struct {
		name  string
		after []*storev1.StoreEntry
	}{
		{"while its row names it", nil},
		{"once another write took its row", sameBatch(unitWrite("s-2", "said"))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			forgotten(t, d, unitWrite("s-1", ""))
			for _, write := range tc.after {
				writeOK(t, d, write)
			}

			// Act
			result := writeOK(t, d, unitWrite("s-1", ""))

			// Assert
			if result.Absorbed != 1 || result.Written != 0 || len(result.Lines) != 0 {
				t.Fatalf("result = %+v, want it absorbed", result)
			}
		})
	}
}

// ---- failures ----

func TestADisplacedWriteThatCannotBeKeptFailsTheBatch(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	forgotten(t, d, unitWrite("s-1", "said"))
	if _, err := d.sql.Exec(`CREATE TRIGGER refuse_ledger BEFORE INSERT ON write_ledger BEGIN SELECT RAISE(ABORT, 'ledger refused'); END`); err != nil {
		t.Fatalf("arranging the failure: %v", err)
	}

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(unitWrite("s-2", "again")), nil)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("WriteBatch = %v, want a storage failure", err)
	}
	if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-1" {
		t.Fatalf("the row names %q, want it untouched", got)
	}
	s.assertLogged(t, "error", "displaced from row")
}

func TestAStoredFrameThatCannotBeReadIsAStorageFailure(t *testing.T) {
	// Arrange
	unreadable := &storedRow{kind: kindPageLine, frame: []byte{0xff}}

	// Act
	_, err := storedProgress(settledKey, unreadable)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("storedProgress = %v, want a storage failure", err)
	}
}
