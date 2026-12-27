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

// ---- which displaced writes are remembered ----

// TestADisplacedWriteIsRememberedUnlessItIsProgress writes a row twice in
// numbered batches. The first write is in no ledger while the row names it, and
// goes there when the second takes the row, unless it was progress.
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
		for _, arrival := range []struct {
			name  string
			write func(t *testing.T, d *DB)
		}{
			{"in two batches", func(t *testing.T, d *DB) {
				writeNumbered(t, d, "writer-1", 1, tc.writes[0])
				if ledgerHas(t, d, tc.writes[0].GetWriteId()) {
					t.Fatal("a write the row still names is in the ledger")
				}
				writeNumbered(t, d, "writer-1", 2, tc.writes[1])
			}},
			{"in one batch", func(t *testing.T, d *DB) {
				writeNumbered(t, d, "writer-1", 1, tc.writes...)
			}},
		} {
			t.Run(tc.name+" "+arrival.name, func(t *testing.T) {
				// Arrange
				d, _ := newStore(t)

				// Act
				arrival.write(t, d)

				// Assert
				displaced, standing := tc.writes[0].GetWriteId(), tc.writes[1].GetWriteId()
				if got := ledgerHas(t, d, displaced); got != tc.want {
					t.Fatalf("displaced write in the ledger = %t, want %t", got, tc.want)
				}
				if ledgerHas(t, d, standing) {
					t.Fatal("the write the row names is in the ledger too")
				}
			})
		}
	}
}

// TestProgressItsOwnBatchOvertakesIsRemembered: the build before this one judges
// a resent batch write by write, so progress that would take the row back from
// a newer write of the batch must be in the ledger.
func TestProgressItsOwnBatchOvertakesIsRemembered(t *testing.T) {
	otherRow := pageEntry("s-other", "activity:unit-2", "agent-1", frameItem(activityFrame("agent-1", "unit-2", bashOutput())))
	tests := []struct {
		name   string
		writes []*storev1.StoreEntry
		want   []string
	}{
		{"by output", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput())), []string{"s-1"}},
		{"by output, after more progress", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashBeat()), unitEntry("s-3", bashOutput())), []string{"s-1", "s-2"}},
		{"by output, with more progress after", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput()), unitEntry("s-3", bashBeat())), []string{"s-1", "s-2"}},
		{"by the file plane's progress", sameBatch(unitEntry("s-1", bashBeat()), onFilePlane(unitEntry("f-2", bashBeat()))), []string{"s-1", "f-2"}},
		{"by a line with no activity", sameBatch(unitEntry("s-1", bashBeat()), pageEntry("s-2", settledKey, "agent-1", promptItem("agent-1"))), []string{"s-1"}},
		{"by progress alone", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashBeat())), nil},
		{"by the conclusion", sameBatch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashSuccess())), nil},
		{"by another row's output", sameBatch(unitEntry("s-1", bashBeat()), otherRow), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)

			// Act
			writeNumbered(t, d, "writer-1", 1, tc.writes...)

			// Assert
			if rows := scalar[int](t, d, `SELECT COUNT(*) FROM write_ledger`); rows != len(tc.want) {
				t.Fatalf("ledger rows = %d, want %d", rows, len(tc.want))
			}
			for _, id := range tc.want {
				if !ledgerHas(t, d, id) {
					t.Fatalf("overtaken progress %q was forgotten", id)
				}
			}
			for i, write := range tc.writes {
				if got := scalar[int](t, d, `SELECT COUNT(*) FROM write_ledger WHERE write_id = ? AND write_seq <> ?`, write.GetWriteId(), i+1); got != 0 {
					t.Fatalf("%q is recorded under another write's ordinal", write.GetWriteId())
				}
			}
		})
	}
}

// TestProgressOfAnEarlierBatchIsNotRemembered: its batch was answered before
// the next was sent, so nothing sends it again.
func TestProgressOfAnEarlierBatchIsNotRemembered(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitEntry("s-1", bashBeat()))

	// Act
	writeNumbered(t, d, "writer-1", 2, unitEntry("s-2", bashOutput()))

	// Assert
	if ledgerHas(t, d, "s-1") {
		t.Fatal("progress of an answered batch is in the ledger")
	}
}

func TestOvertakenProgressThatCannotBeKeptFailsTheBatch(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	if _, err := d.sql.Exec(`CREATE TRIGGER refuse_ledger BEFORE INSERT ON write_ledger BEGIN SELECT RAISE(ABORT, 'refused'); END`); err != nil {
		t.Fatalf("creating the trigger: %v", err)
	}

	// Act
	_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 1), batch(unitEntry("s-1", bashBeat()), unitEntry("s-2", bashOutput())), nil)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("error = %v, want a storage failure", err)
	}
	if rows := scalar[int](t, d, `SELECT COUNT(*) FROM entry`); rows != 0 || highestBatch(t, d, "writer-1") != 0 {
		t.Fatalf("entry rows = %d and the writer is at %d, want nothing kept", rows, highestBatch(t, d, "writer-1"))
	}
	s.assertLogged(t, "error", "displaced from row")
}

// TestARestartedShimsRemintedWriteIsAbsorbed: a new writer counts from 1, so
// its batch's number says nothing about a write its predecessor made.
func TestARestartedShimsRemintedWriteIsAbsorbed(t *testing.T) {
	tests := []struct {
		name  string
		first []*storev1.StoreEntry
	}{
		{"a write a later one replaced", sameBatch(unitWrite("s-1", ""), unitWrite("s-2", "said"))},
		{"a write the row still names", sameBatch(unitWrite("s-1", "said"))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeNumbered(t, d, "writer-1", 1, tc.first...)
			seq := highestWriteSeq(t, d)

			// Act
			result := writeNumbered(t, d, "writer-2", 1, tc.first[0])

			// Assert
			if result.Absorbed != 1 || result.Written != 0 || len(result.Lines) != 0 || highestWriteSeq(t, d) != seq {
				t.Fatalf("re-minted write = %+v at write_seq %d, want it absorbed at %d", result, highestWriteSeq(t, d), seq)
			}
		})
	}
}

// ---- every way a row stops naming a write ----

func TestAWriteLandingAfterTheConclusionIsRemembered(t *testing.T) {
	tests := []struct {
		name string
		late *storev1.StoreEntry
	}{
		{"a late start", unitWrite("s-late", "")},
		{"a late fragment, which is progress", progressWrite("s-late", "a")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeNumbered(t, d, "writer-1", 1, unitWrite("s-end", "said"))

			// Act
			writeNumbered(t, d, "writer-1", 2, tc.late)

			// Assert: the row names the conclusion, so the late write is in the
			// ledger and the conclusion is not.
			if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-end" {
				t.Fatalf("the row names %q, want the conclusion", got)
			}
			if !ledgerHas(t, d, "s-late") || ledgerHas(t, d, "s-end") {
				t.Fatalf("ledger has the late write %t and the conclusion %t, want true and false", ledgerHas(t, d, "s-late"), ledgerHas(t, d, "s-end"))
			}
		})
	}
}

func TestALateWriteIsAbsorbedFromANewWriter(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-end", "said"))
	writeNumbered(t, d, "writer-1", 2, unitWrite("s-late", ""))

	// Act
	result := writeNumbered(t, d, "writer-2", 1, unitWrite("s-late", ""), unitWrite("s-end", "said"))

	// Assert
	if result.Absorbed != 2 || result.Written != 0 {
		t.Fatalf("result = %+v, want both absorbed", result)
	}
}

func TestARestampKeepsBothItsWritesInTheLedger(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	healBatch(t, d, 100, 1, sameBatch(filePageEntry("f-1", settledKey, "agent-1", promptItem("agent-1"), 1)))

	// Act
	result := healBatch(t, d, 200, 2, sameBatch(filePageEntry("f-2", settledKey, "agent-1", promptItem("agent-1"), 2)))

	// Assert
	if result.Restamped != 1 || !ledgerHas(t, d, "f-1") || !ledgerHas(t, d, "f-2") {
		t.Fatalf("restamped %d, ledger has f-1 %t and f-2 %t; want 1 and both", result.Restamped, ledgerHas(t, d, "f-1"), ledgerHas(t, d, "f-2"))
	}
}

func TestARetirementLeavesItsRowsWriteAbsorbed(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	healBatch(t, d, 100, 1, sameBatch(filePageEntry("f-1", "prompt:u1", "agent-1", promptItem("agent-1"), 1)))
	healBatch(t, d, 200, 2, nil, retirement("prompt:u1", 2))

	// Act
	again := healBatch(t, d, 300, 2, sameBatch(filePageEntry("f-1", "prompt:u1", "agent-1", promptItem("agent-1"), 1)))

	// Assert
	if again.Absorbed != 1 || kindOf(t, d, "prompt:u1") != kindRetired {
		t.Fatalf("replay = %+v, kind %q; want it absorbed and the row still retired", again, kindOf(t, d, "prompt:u1"))
	}
}

// TestAWriteTakingARetiredKeepaliveRowRemembersTheRowsWrite: the one retired row
// that can name a stream-plane write, since a re-derivation retires file-plane
// rows alone.
func TestAWriteTakingARetiredKeepaliveRowRemembersTheRowsWrite(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	seedRetiredKeepaliveRow(t, d, settledKey)

	// Act
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))

	// Assert
	if !ledgerHas(t, d, "w-legacy-keepalive") {
		t.Fatal("the write the retired row named was forgotten")
	}
}

func TestTheHookSweepLeavesARowNamingItsWrite(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	legacyHookLine(t, d, "h1", succeededHook())

	// Act
	sweepHooks(t, d)

	// Assert
	if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = 'activity:h1'`); got != "w-h1" {
		t.Fatalf("the swept row names %q, want its write", got)
	}
}

// ---- the planes ----

func TestAStreamWriteTheFilePlaneDisplacesIsRememberedWithNoSource(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", ""))

	// Act
	healBatch(t, d, 100, 1, sameBatch(onFilePlane(unitWrite("f-1", "said"))))

	// Assert: the batch's file is not where the displaced write came from.
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM write_ledger WHERE write_id = 's-1' AND source_file_id IS NULL AND source_offset IS NULL`); got != 1 {
		t.Fatalf("rows for the displaced write with no source = %d, want 1", got)
	}
}

func TestADisplacedFilePlaneWriteIsNotAddedBackOnceSwept(t *testing.T) {
	// Arrange: the sweep removed the write's ledger row.
	d, _ := newStore(t)
	healBatch(t, d, 100, 1, sameBatch(onFilePlane(unitWrite("f-1", ""))))
	if _, err := d.sql.Exec(`DELETE FROM write_ledger WHERE write_id = 'f-1'`); err != nil {
		t.Fatalf("sweeping the ledger row: %v", err)
	}

	// Act
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))

	// Assert
	if ledgerHas(t, d, "f-1") {
		t.Fatal("a swept file-plane write came back with no source, so nothing would ever sweep it")
	}
}

func TestAFilePlaneWriteOfANumberedBatchIsRecordedAsItLands(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	writeNumbered(t, d, "writer-1", 1, onFilePlane(unitWrite("f-1", "said")))

	// Assert
	if !ledgerHas(t, d, "f-1") {
		t.Fatal("a file-plane write is in no ledger row, and its entry row is not asked for it")
	}
}

// ---- a batch nobody numbered, and the rows of a store before this one ----

func TestAnUnnumberedBatchRecordsEveryWriteAsItLands(t *testing.T) {
	tests := []struct {
		name   string
		writes []*storev1.StoreEntry
	}{
		{"progress", sameBatch(progressWrite("s-1", "a"), progressWrite("s-2", "b"))},
		{"a start and its conclusion", sameBatch(unitWrite("s-1", ""), unitWrite("s-2", "said"))},
		{"a late start", sameBatch(unitWrite("s-1", "said"), unitWrite("s-2", ""))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)

			// Act
			for _, write := range tc.writes {
				writeOK(t, d, write)
			}

			// Assert
			if got := scalar[int](t, d, `SELECT COUNT(*) FROM write_ledger`); got != 2 || !ledgerHas(t, d, "s-1") || !ledgerHas(t, d, "s-2") {
				t.Fatalf("ledger rows = %d, want both writes", got)
			}
			if rows := scalar[int](t, d, `SELECT COUNT(*) FROM batch_writer`); rows != 0 {
				t.Fatalf("batch_writer rows = %d, want none", rows)
			}
		})
	}
}

// TestAnUnnumberedBatchCarryingAWriteTheRowNamesIsAbsorbed: a shim that numbers
// nothing mints an id a numbered batch landed. No ledger row holds it, so only
// the entry row can answer.
func TestAnUnnumberedBatchCarryingAWriteTheRowNamesIsAbsorbed(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))

	// Act
	result := writeOK(t, d, unitWrite("s-1", "said"))

	// Assert
	if result.Absorbed != 1 || result.Written != 0 {
		t.Fatalf("result = %+v, want it absorbed", result)
	}
}

// TestAWriteRecordedBeforeBatchesWereNumberedIsAbsorbed: an older store recorded
// every write, replaced or not, progress or not. A numbered batch that
// displaces one leaves its ledger row as it is, and carrying one is absorbed.
func TestAWriteRecordedBeforeBatchesWereNumberedIsAbsorbed(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, progressWrite("s-1", "a"))
	writeOK(t, d, unitWrite("s-2", "said"))
	before := scalar[int64](t, d, `SELECT write_seq FROM write_ledger WHERE write_id = 's-2'`)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-3", "said better"))

	// Act
	result := writeNumbered(t, d, "writer-1", 2, progressWrite("s-1", "a"), unitWrite("s-2", "said"))

	// Assert
	if result.Absorbed != 2 || result.Written != 0 {
		t.Fatalf("result = %+v, want both absorbed", result)
	}
	if after := scalar[int64](t, d, `SELECT write_seq FROM write_ledger WHERE write_id = 's-2'`); after != before {
		t.Fatalf("the ledger row moved from write_seq %d to %d", before, after)
	}
}

// ---- failures ----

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

func TestADisplacedWriteThatCannotBeKeptFailsTheBatch(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	writeNumbered(t, d, "writer-1", 1, unitWrite("s-1", "said"))
	if _, err := d.sql.Exec(`CREATE TRIGGER refuse_ledger BEFORE INSERT ON write_ledger BEGIN SELECT RAISE(ABORT, 'ledger refused'); END`); err != nil {
		t.Fatalf("arranging the failure: %v", err)
	}

	// Act
	_, err := d.WriteNumberedBatch(ctx(), "test-producer", writerNamed("writer-1", 2), batch(unitWrite("s-2", "again")), nil)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("WriteNumberedBatch = %v, want a storage failure", err)
	}
	if got := scalar[string](t, d, `SELECT write_id FROM entry WHERE upsert_key = ?`, settledKey); got != "s-1" {
		t.Fatalf("the row names %q, want it untouched", got)
	}
	if got := highestBatch(t, d, "writer-1"); got != 1 {
		t.Fatalf("the writer is at batch %d, want it left at 1", got)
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
