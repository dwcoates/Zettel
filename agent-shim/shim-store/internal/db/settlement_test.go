package db

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// ---- which runs the record holds as ended ----

func TestRunSettlementsAnswersAnEndedRunWithItsEndInstant(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, bashEntry("w-start", "bash:r:start", "r", bashStart()))
	writeOK(t, d, bashEntry("w-end", "bash:r:terminal", "r", terminalBash()))

	// Act
	settled, err := d.RunSettlements(ctx(), []string{"r"})

	// Assert
	if err != nil {
		t.Fatalf("RunSettlements: %v", err)
	}
	if len(settled) != 1 || settled[0].RunID != "r" || settled[0].EndedAtMs != testNow {
		t.Fatalf("settled = %+v, want r ended at %d", settled, testNow)
	}
}

func TestRunSettlementsLeavesOutALiveRun(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, bashEntry("w-start", "bash:r:start", "r", bashStart()))

	// Act
	settled, err := d.RunSettlements(ctx(), []string{"r"})

	// Assert
	if err != nil || len(settled) != 0 {
		t.Fatalf("settled = %+v err = %v, want nothing: a live row is not settled", settled, err)
	}
}

func TestRunSettlementsLeavesOutARunWithNoRow(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	settled, err := d.RunSettlements(ctx(), []string{"never-seen"})

	// Assert
	if err != nil || len(settled) != 0 {
		t.Fatalf("settled = %+v err = %v, want nothing: no row is not settled", settled, err)
	}
}

func TestRunSettlementsLeavesOutARunOneOfWhoseRowsIsLive(t *testing.T) {
	// Arrange: two rows sharing one origin unit, which resolveDetachedRowKey
	// never mints, written straight to the table.
	d, _ := newStore(t)
	if _, err := d.sql.Exec(`INSERT INTO detached_work (work_id, kind, origin_unit, announced_at_ms, ended_at_ms) VALUES
	  ('w1', 'bash', 'r', 1, 5), ('w2', 'bash', 'r', 1, NULL)`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Act
	settled, err := d.RunSettlements(ctx(), []string{"r"})

	// Assert
	if err != nil || len(settled) != 0 {
		t.Fatalf("settled = %+v err = %v, want nothing while any row of the run is live", settled, err)
	}
}

func TestRunSettlementsAnswersOnlyTheAskedRuns(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	for _, run := range []string{"a", "b"} {
		writeOK(t, d, bashEntry("w-end-"+run, "bash:"+run+":terminal", run, terminalBash()))
	}

	// Act
	settled, err := d.RunSettlements(ctx(), []string{"b", "c"})

	// Assert
	if err != nil || len(settled) != 1 || settled[0].RunID != "b" {
		t.Fatalf("settled = %+v err = %v, want only b", settled, err)
	}
}

func TestRunSettlementsRefusesAMalformedRequest(t *testing.T) {
	tests := []struct {
		name  string
		ids   []string
		field string
	}{
		{name: "no ids", ids: nil, field: "run_ids"},
		{name: "an empty id", ids: []string{"r", ""}, field: "run_ids[1]"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)

			// Act
			_, err := d.RunSettlements(ctx(), test.ids)

			// Assert
			if !errors.Is(err, ErrInvalid) || RefusalField(err) != test.field {
				t.Fatalf("err = %v (field %q), want ErrInvalid naming %s", err, RefusalField(err), test.field)
			}
		})
	}
}

// ---- what a recorded ending rests on ----

func TestRunSettlementsSaysWhatEachEndingRestsOn(t *testing.T) {
	subagentDone := &conversationv1.AgentSubagent{Result: &conversationv1.AgentSubagent_Success{Success: &conversationv1.AgentSubagentSuccess{}}}
	announced := func(run string) *storev1.StoreEntry {
		return pageEntry("w-announce", "detached:"+run, "main", frameItem(detachedFrame("main", detachedWork("task-"+run, run, causeRequestedArm(), subagentKind("agent-2")))))
	}
	tests := []struct {
		name    string
		entries []*storev1.StoreEntry
		want    RunEnding
	}{
		{name: "a shell's own terminator", entries: []*storev1.StoreEntry{
			onFilePlane(bashEntry("w1", "bash:r:terminal", "r", bashSuccess())),
		}, want: RunEndingOnEvidence},
		{name: "a shell that could not be run", entries: []*storev1.StoreEntry{
			onFilePlane(bashEntry("w1", "bash:r:terminal", "r", bashFailure())),
		}, want: RunEndingOnEvidence},
		{name: "a shell concluded LOST", entries: []*storev1.StoreEntry{
			fileBashLost("w1", "r"),
		}, want: RunEndingLost},
		{name: "a LOST shell whose ending arrived later", entries: []*storev1.StoreEntry{
			fileBashLost("w1", "r"),
			onFilePlane(bashEntry("w2", "bash:r:terminal", "r", bashSuccess())),
		}, want: RunEndingOnEvidence},
		{name: "a run its spawning call's settle closed", entries: []*storev1.StoreEntry{
			announced("r"),
			pageEntry("w1", "activity:r", "main", frameItem(activityFrame("main", "r", subagentDone))),
		}, want: RunEndingOnEvidence},
		{name: "a subagent concluded LOST", entries: []*storev1.StoreEntry{
			announced("r"),
			fileSubagentLost("w1", "r"),
		}, want: RunEndingLost},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			for _, entry := range test.entries {
				writeOK(t, d, entry)
			}

			// Act
			settled, err := d.RunSettlements(ctx(), []string{"r"})

			// Assert
			if err != nil || len(settled) != 1 || settled[0].Ending != test.want {
				t.Fatalf("settled = %+v err = %v, want r with ending %d", settled, err, test.want)
			}
		})
	}
}

func TestRunSettlementsReadsTheEndingOfTheRowThatEndedLast(t *testing.T) {
	type row struct {
		work     string
		endedAt  int64
		terminal *conversationv1.AgentBash
	}
	later, earlier := row{"w-later", 9, bashLost()}, row{"w-earlier", 5, bashSuccess()}
	tests := []struct {
		name string
		rows []row
	}{
		{name: "written first", rows: []row{later, earlier}},
		{name: "written last", rows: []row{earlier, later}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange: two rows sharing one origin unit, which
			// resolveDetachedRowKey never mints, written straight to the table.
			d, _ := newStore(t)
			for _, row := range test.rows {
				terminal, err := proto.Marshal(row.terminal)
				if err != nil {
					t.Fatalf("marshal: %v", err)
				}
				if _, err := d.sql.Exec(`INSERT INTO detached_work (work_id, kind, origin_unit, announced_at_ms, ended_at_ms, terminal)
				  VALUES (?, 'bash', 'r', 1, ?, ?)`, row.work, row.endedAt, terminal); err != nil {
					t.Fatalf("seed: %v", err)
				}
			}

			// Act
			settled, err := d.RunSettlements(ctx(), []string{"r"})

			// Assert
			if err != nil || len(settled) != 1 || settled[0].EndedAtMs != 9 || settled[0].Ending != RunEndingLost {
				t.Fatalf("settled = %+v err = %v, want the later row's LOST at 9", settled, err)
			}
		})
	}
}

func TestRunSettlementsLeavesAnUnreadableEndingUnstatedAndAnswersTheRest(t *testing.T) {
	marshal := func(message proto.Message) []byte {
		terminal, err := proto.Marshal(message)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		return terminal
	}
	tests := []struct {
		name     string
		terminal []byte
		cause    string
	}{
		{name: "no terminal", terminal: nil, cause: "holds no terminal"},
		{name: "bytes that are no message", terminal: []byte{0x1a, 0x7f, 0x01}, cause: "no serialized message"},
		{name: "a broken shell frame", terminal: []byte{0x1a, 0x01, 0xff}, cause: "no shell frame"},
		{name: "a broken agent frame", terminal: []byte{0x0a, 0x01, 0xff}, cause: "no agent frame"},
		{name: "a shell frame on no arm it knows", terminal: []byte{0x78, 0x01}, cause: "ends no run"},
		{name: "an activity that has not settled", terminal: marshal(activityFrame("main", "bad", bashStart())), cause: "settles no activity"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, s := newStore(t)
			writeOK(t, d, fileBashLost("w-good", "good"))
			if _, err := d.sql.Exec(`INSERT INTO detached_work (work_id, kind, origin_unit, announced_at_ms, ended_at_ms, terminal)
			  VALUES ('bad', 'bash', 'bad', 1, 5, ?)`, test.terminal); err != nil {
				t.Fatalf("seed: %v", err)
			}

			// Act
			settled, err := d.RunSettlements(ctx(), []string{"bad", "good"})

			// Assert
			if err != nil || len(settled) != 2 {
				t.Fatalf("settled = %+v err = %v, want both runs answered", settled, err)
			}
			if settled[0].RunID != "bad" || settled[0].EndedAtMs != 5 || settled[0].Ending != RunEndingUnread {
				t.Errorf("bad = %+v, want it ended at 5 with its ending unstated", settled[0])
			}
			if settled[1].Ending != RunEndingLost {
				t.Errorf("good = %+v, want its own LOST", settled[1])
			}
			s.assertLogged(t, "error", test.cause)
			s.assertContext(t, "activity_id", "bad")
		})
	}
}

// TestNoTerminalShellFrameUsesTheFieldThatMarksAnAgentFrame pins what
// recordedEnding tells the terminal column's two messages apart by.
func TestNoTerminalShellFrameUsesTheFieldThatMarksAnAgentFrame(t *testing.T) {
	// Arrange
	fields := (&conversationv1.AgentBash{}).ProtoReflect().Descriptor().Fields()

	// Act
	marked := fields.ByNumber(agentFrameUpdate)

	// Assert
	if marked != nil && terminalArmNames[string(marked.Name())] {
		t.Fatalf("AgentBash.%s ends a run on field %d, which marks a terminal as an AgentFrame", marked.Name(), agentFrameUpdate)
	}
}

func TestTheSettlementLookupBuildsNoAutomaticIndex(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	plan := queryPlan(t, d, fmt.Sprintf(runSettlementsSQL, "?"), "r")

	// Assert
	assertNoAutomaticIndex(t, "the settlement lookup", plan)
}

func TestRunSettlementsReportsAStorageFailureOnAClosedDatabase(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	if err := d.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	// Act
	_, err := d.RunSettlements(ctx(), []string{"r"})

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("error = %v, want ErrStorage", err)
	}
	s.assertLogged(t, "error", "reading the settlements of 1 run(s)")
}
