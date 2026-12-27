package db

import (
	"database/sql"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
)

// The ARM IS THE ISOLATION, so the column holds the arm's name. A new arm that
// nobody teaches this function about must land as NULL rather than as a wrong
// name, which is the one answer a reader can tell apart from a real value.
func TestIsolationKindNamesTheSetArm(t *testing.T) {
	tests := []struct {
		name   string
		prompt *conversationv1.AgentSubagentPrompt
		want   sql.NullString
	}{
		{
			name:   "no prompt at all",
			prompt: nil,
			want:   sql.NullString{},
		},
		{
			name:   "a prompt that sets no isolation arm",
			prompt: &conversationv1.AgentSubagentPrompt{},
			want:   sql.NullString{},
		},
		{
			name: "the none arm",
			prompt: &conversationv1.AgentSubagentPrompt{
				Isolation: &conversationv1.AgentSubagentPrompt_None{None: &conversationv1.AgentSubagentIsolationNone{}},
			},
			want: sql.NullString{String: "none", Valid: true},
		},
		{
			name: "the worktree arm",
			prompt: &conversationv1.AgentSubagentPrompt{
				Isolation: &conversationv1.AgentSubagentPrompt_Worktree{Worktree: &conversationv1.AgentSubagentIsolationWorktree{}},
			},
			want: sql.NullString{String: "worktree", Valid: true},
		},
		{
			name: "the remote arm",
			prompt: &conversationv1.AgentSubagentPrompt{
				Isolation: &conversationv1.AgentSubagentPrompt_Remote{Remote: &conversationv1.AgentSubagentIsolationRemote{}},
			},
			want: sql.NullString{String: "remote", Valid: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := isolationKind(test.prompt)

			// Assert
			if got != test.want {
				t.Fatalf("isolationKind = %+v, want %+v", got, test.want)
			}
		})
	}
}

// An ABSENT optional string is NULL; a PRESENT but empty one is the empty
// string. Collapsing the two would erase a producer's explicit "".
func TestOptionalStringKeepsPresenceApartFromEmptiness(t *testing.T) {
	empty := ""
	value := "nightly"
	tests := []struct {
		name  string
		value *string
		want  sql.NullString
	}{
		{name: "absent", value: nil, want: sql.NullString{}},
		{name: "present and empty", value: &empty, want: sql.NullString{String: "", Valid: true}},
		{name: "present and set", value: &value, want: sql.NullString{String: "nightly", Valid: true}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := optionalString(test.value)

			// Assert
			if got != test.want {
				t.Fatalf("optionalString = %+v, want %+v", got, test.want)
			}
		})
	}
}

// nullableString has no presence to read, so an empty value IS the absence.
func TestNullableStringTreatsEmptyAsNull(t *testing.T) {
	tests := []struct {
		name  string
		value string
		want  sql.NullString
	}{
		{name: "empty", value: "", want: sql.NullString{}},
		{name: "set", value: "do the thing", want: sql.NullString{String: "do the thing", Valid: true}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := nullableString(test.value)

			// Assert
			if got != test.want {
				t.Fatalf("nullableString = %+v, want %+v", got, test.want)
			}
		})
	}
}

// A spawn depth of ZERO is a real depth, and must not read back as "unstated".
func TestOptionalUint32KeepsAPresentZeroApartFromAbsence(t *testing.T) {
	zero := uint32(0)
	three := uint32(3)
	tests := []struct {
		name  string
		value *uint32
		want  sql.NullInt64
	}{
		{name: "absent", value: nil, want: sql.NullInt64{}},
		{name: "present zero", value: &zero, want: sql.NullInt64{Int64: 0, Valid: true}},
		{name: "present three", value: &three, want: sql.NullInt64{Int64: 3, Valid: true}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := optionalUint32(test.value)

			// Assert
			if got != test.want {
				t.Fatalf("optionalUint32 = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestRequestedModelIsNullWhenNoModelWasAskedFor(t *testing.T) {
	tests := []struct {
		name   string
		prompt *conversationv1.AgentSubagentPrompt
		want   sql.NullString
	}{
		{name: "no prompt at all", prompt: nil, want: sql.NullString{}},
		{name: "a prompt that names no model", prompt: &conversationv1.AgentSubagentPrompt{}, want: sql.NullString{}},
		{
			name: "a prompt that names one",
			prompt: &conversationv1.AgentSubagentPrompt{
				RequestedModel: &conversationv1.AgentModel{Name: "opus"},
			},
			want: sql.NullString{String: "opus", Valid: true},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Act
			got := requestedModel(test.prompt)

			// Assert
			if got != test.want {
				t.Fatalf("requestedModel = %+v, want %+v", got, test.want)
			}
		})
	}
}

// ---- lineage from a SETTLED spawn ----
//
// A file-plane delivery of a synchronous spawn is only ever its conclusion, so
// the success is the one frame that names the spawner.

// subagentSuccess is the settled spawn unit naming the agent it created.
func subagentSuccess(createdAgentID string) *conversationv1.AgentSubagent {
	success := &conversationv1.AgentSubagentSuccess{}
	if createdAgentID != "" {
		success.CreatedAgentId = &conversationv1.AgentId{Value: createdAgentID}
	}
	return &conversationv1.AgentSubagent{Result: &conversationv1.AgentSubagent_Success{Success: success}}
}

func TestASettledSpawnRecordsTheSpawnerOfAnAgentItCreated(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	writeOK(t, d, pageEntry("w1", "u1", "agent-main", frameItem(activityFrame("agent-main", "toolu_sub", subagentSuccess("toolu_sub")))))

	// Assert
	if got := scalar[string](t, d, `SELECT spawned_by_agent FROM agent WHERE agent_id = 'toolu_sub'`); got != "agent-main" {
		t.Fatalf("spawned_by_agent = %q, want the agent whose book holds the spawn", got)
	}
}

func TestASettledSpawnCompletesTheLineageOfAnAgentFirstSeenWithoutOne(t *testing.T) {
	// Arrange: the subagent's own transcript was copied before its spawner's
	// result, so its row exists with no spawner.
	d, _ := newStore(t)
	writeOK(t, d, pageEntry("w1", "u1", "toolu_sub", frameItem(activityFrame("toolu_sub", "act-1", prose()))))

	// Act
	writeOK(t, d, pageEntry("w2", "u2", "agent-main", frameItem(activityFrame("agent-main", "toolu_sub", subagentSuccess("toolu_sub")))))

	// Assert
	if got := scalar[string](t, d, `SELECT spawned_by_agent FROM agent WHERE agent_id = 'toolu_sub'`); got != "agent-main" {
		t.Fatalf("spawned_by_agent = %q, want the spawner the settled spawn named", got)
	}
}

func TestASettledSpawnKeepsTheMetadataItsStartRecorded(t *testing.T) {
	// Arrange: the stream plane's start recorded the prompt's isolation.
	d, _ := newStore(t)
	writeOK(t, d, pageEntry("w1", "u1", "agent-main", frameItem(activityFrame("agent-main", "toolu_sub", subagentStart("toolu_sub")))))

	// Act
	writeOK(t, d, pageEntry("w2", "u1", "agent-main", frameItem(activityFrame("agent-main", "toolu_sub", subagentSuccess("toolu_sub")))))

	// Assert: lineage and nothing else — the conclusion erases no start column.
	if got := scalar[string](t, d, `SELECT isolation FROM agent WHERE agent_id = 'toolu_sub'`); got != "worktree" {
		t.Fatalf("isolation = %q, want the start's worktree kept", got)
	}
}

func TestASettledSpawnNamingNoCreatedAgentRecordsNoLineage(t *testing.T) {
	// Arrange
	d, _ := newStore(t)

	// Act
	writeOK(t, d, pageEntry("w1", "u1", "agent-main", frameItem(activityFrame("agent-main", "toolu_sub", subagentSuccess("")))))

	// Assert
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM agent WHERE spawned_by_agent IS NOT NULL`); got != 0 {
		t.Fatalf("agents with a spawner = %d, want 0 — an unnamed created agent is never invented", got)
	}
}

// Agent B spawned C, and C then sends to B: the run's success is in C's book, which
// spawned nothing. Taking C for B's spawner would leave neither reachable from main.
func TestASettledResumedRunLeavesTheSpawnerOfItsAgentAlone(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	writeOK(t, d, pageEntry("w1", "activity:toolu_b", "agent-main", frameItem(activityFrame("agent-main", "toolu_b", subagentStart("toolu_b")))))
	writeOK(t, d, pageEntry("w2", "activity:toolu_c", "toolu_b", frameItem(activityFrame("toolu_b", "toolu_c", subagentStart("toolu_c")))))

	// Act
	writeOK(t, d, pageEntry("w3", "resumed-run:toolu_send", "toolu_c", frameItem(activityFrame("toolu_c", "toolu_send", subagentSuccess("toolu_b")))))

	// Assert
	if got := scalar[string](t, d, `SELECT spawned_by_agent FROM agent WHERE agent_id = 'toolu_b'`); got != "agent-main" {
		t.Fatalf("spawned_by_agent = %q, want the spawner its spawn recorded", got)
	}
}

func TestASettledSpawnWhoseLineageCannotBeWrittenFailsTheBatchLoudly(t *testing.T) {
	// Arrange: the agent table refuses the lineage write.
	d, s := newStore(t)
	if _, err := d.sql.ExecContext(ctx(), `CREATE TRIGGER refuse_lineage BEFORE INSERT ON agent
	  WHEN NEW.spawned_by_agent IS NOT NULL BEGIN SELECT RAISE(ABORT, 'lineage refused'); END`); err != nil {
		t.Fatalf("seed trigger: %v", err)
	}

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive,
		batch(pageEntry("w1", "u1", "agent-main", frameItem(activityFrame("agent-main", "toolu_sub", subagentSuccess("toolu_sub"))))), nil)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("error = %v, want ErrStorage", err)
	}
	s.assertLogged(t, "error", "recording the spawner of settled spawn")
}

// ---- the commission columns read back (commissionRow.commission) ----

// everyPromptField is a commission stating every field AgentSubagentPrompt has,
// with the isolation the columns can carry whole.
func everyPromptField() *conversationv1.AgentSubagentPrompt {
	description, subagentType, name := "fix the shim", "opus-medium", "fixer"
	return &conversationv1.AgentSubagentPrompt{
		Description:      &description,
		Text:             "go",
		SubagentType:     &subagentType,
		RequestedName:    &name,
		RequestedModel:   &conversationv1.AgentModel{Name: "opus"},
		ForkedFromCaller: true,
		Isolation:        &conversationv1.AgentSubagentPrompt_Worktree{Worktree: &conversationv1.AgentSubagentIsolationWorktree{}},
	}
}

// spawnWith records a spawn of AGENT commissioned with PROMPT, as a start frame
// in the main agent's book.
func spawnWith(t *testing.T, d *DB, agent string, prompt *conversationv1.AgentSubagentPrompt) {
	t.Helper()
	start := subagentStart(agent)
	start.GetStart().Prompt = prompt
	writeOK(t, d, pageEntry("spawn-"+agent, "activity:"+agent, "agent-main", frameItem(activityFrame("agent-main", agent, start))))
}

func TestTheCommissionRoundTripsEveryRecordedPromptField(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	spawnWith(t, d, "toolu_spawn", everyPromptField())

	// Act
	commission, found, err := d.AgentCommission(ctx(), "toolu_spawn")

	// Assert
	if err != nil || !found || !proto.Equal(commission, everyPromptField()) {
		t.Fatalf("commission = %v (found %t, err %v), want the spawn's own prompt %v", commission, found, err, everyPromptField())
	}
}

// THE MAPPING HAS NO COMPILER: a field AgentSubagentPrompt gains that the round
// trip above does not set fails here, so it is mapped (or ruled out) rather than
// silently dropped.
func TestTheRoundTripFixtureSetsEveryPromptField(t *testing.T) {
	// Arrange
	fixture := everyPromptField().ProtoReflect()
	fields := fixture.Descriptor().Fields()

	// Act
	var unset []string
	for i := 0; i < fields.Len(); i++ {
		field := fields.Get(i)
		if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
			if fixture.WhichOneof(oneof) == nil {
				unset = append(unset, string(oneof.Name()))
			}
			continue
		}
		if !fixture.Has(field) {
			unset = append(unset, string(field.Name()))
		}
	}

	// Assert
	if len(unset) != 0 {
		t.Fatalf("the round-trip fixture leaves %v unset; every AgentSubagentPrompt field must be mapped to an agent column or ruled out", unset)
	}
}

func TestARemoteIsolationIsAnsweredWithItsHandlesUnset(t *testing.T) {
	// Arrange
	d, _ := newStore(t)
	url, task := "https://remote/s", "rt-1"
	prompt := everyPromptField()
	prompt.Isolation = &conversationv1.AgentSubagentPrompt_Remote{Remote: &conversationv1.AgentSubagentIsolationRemote{SessionUrl: &url, RemoteTaskId: &task}}
	spawnWith(t, d, "toolu_spawn", prompt)

	// Act
	commission, _, err := d.AgentCommission(ctx(), "toolu_spawn")

	// Assert
	remote := commission.GetRemote()
	if err != nil || remote == nil || remote.SessionUrl != nil || remote.RemoteTaskId != nil {
		t.Fatalf("isolation = %v (err %v), want the remote arm with no handles", commission.GetIsolation(), err)
	}
}

func TestAnUnknownRecordedIsolationIsAStorageFailure(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	spawnWith(t, d, "toolu_spawn", everyPromptField())
	if _, err := d.sql.Exec(`UPDATE agent SET isolation = 'teleport' WHERE agent_id = 'toolu_spawn'`); err != nil {
		t.Fatalf("corrupt the isolation column: %v", err)
	}

	// Act
	_, _, err := d.AgentCommission(ctx(), "toolu_spawn")

	// Assert
	if !errors.Is(err, ErrStorage) || !errors.Is(err, errUnknownIsolation) {
		t.Fatalf("err = %v, want a storage failure naming the unknown isolation", err)
	}
	s.assertLogged(t, "error", err.Error())
}

// subagentShellAnnouncedByMain is the incident's announcement: a shell the
// subagent `sub-1` ran, announced in the MAIN agent's book (the vendor's task
// stream is session-wide), detached from the unit `act-shell`.
func subagentShellAnnouncedByMain(declaredOwner string) *storev1.StoreEntry {
	work := detachedWork("act-shell", "act-shell", causeRequestedArm(), bashKind())
	if declaredOwner != "" {
		work.Owner = &conversationv1.AgentId{Value: declaredOwner}
	}
	return pageEntry("w-announce", "detached:act-shell", "agent-main", frameItem(detachedFrame("agent-main", work)))
}

// shellUnitIn is the shell call's own unit row, in BOOK.
func shellUnitIn(book string) *storev1.StoreEntry {
	return pageEntry("w-unit-"+book, activityUpsertKeyPrefix+"act-shell", book, frameItem(activityFrame(book, "act-shell", bashStart())))
}

// shellRunFrame is the shell run's own frame, which knows only the run
// identity and lands in no book: the sidecar's read of the run's spool.
func shellRunFrame() *storev1.StoreEntry {
	return bashEntry("w-run", "bash:act-shell:tail", "act-shell", bashStart())
}

func TestADetachedRunIsOwnedByTheBookThatHoldsItsCallsRow(t *testing.T) {
	tests := []struct {
		name     string
		writes   []*storev1.StoreEntry
		declared string
		want     string
	}{
		{
			name:   "the call's unit row landed first, so its book owns the run whoever announced it",
			writes: []*storev1.StoreEntry{shellUnitIn("sub-1"), subagentShellAnnouncedByMain("")},
			want:   "sub-1",
		},
		{
			name:   "the call's unit row outranks a declared owner",
			writes: []*storev1.StoreEntry{shellUnitIn("sub-1"), subagentShellAnnouncedByMain("sub-other")},
			want:   "sub-1",
		},
		{
			name:   "with no unit row, the declared owner owns the run rather than the announcer",
			writes: []*storev1.StoreEntry{subagentShellAnnouncedByMain("sub-1")},
			want:   "sub-1",
		},
		{
			name:   "with no unit row and no declared owner, the announcer owns the run",
			writes: []*storev1.StoreEntry{subagentShellAnnouncedByMain("")},
			want:   "agent-main",
		},
		{
			name:   "a unit row landing after the announcement claims the run for its book",
			writes: []*storev1.StoreEntry{subagentShellAnnouncedByMain(""), shellUnitIn("sub-1")},
			want:   "sub-1",
		},
		{
			name:   "a run frame landing after the call's unit row files the run under that row's book",
			writes: []*storev1.StoreEntry{shellUnitIn("sub-1"), shellRunFrame()},
			want:   "sub-1",
		},
		{
			name:   "a unit row landing after the run frame claims the run for its book",
			writes: []*storev1.StoreEntry{shellRunFrame(), shellUnitIn("sub-1")},
			want:   "sub-1",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)

			// Act
			for _, entry := range test.writes {
				writeOK(t, d, entry)
			}

			// Assert
			if got := scalar[string](t, d, `SELECT owner_agent FROM detached_work WHERE work_id = 'act-shell'`); got != test.want {
				t.Fatalf("owner_agent = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAUnitRowClaimingAnAnnouncedRunLogsTheNewOwner(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	writeOK(t, d, subagentShellAnnouncedByMain(""))

	// Act
	writeOK(t, d, shellUnitIn("sub-1"))

	// Assert
	s.assertLogged(t, "info", `is now owned by "sub-1"`)
}

func TestAUnitRowOfAnAlreadyRightlyOwnedRunLogsNoClaim(t *testing.T) {
	// Arrange
	d, s := newStore(t)
	writeOK(t, d, shellUnitIn("sub-1"), subagentShellAnnouncedByMain(""))

	// Act: a later write of the same unit.
	writeOK(t, d, pageEntry("w-unit-again", activityUpsertKeyPrefix+"act-shell", "sub-1", frameItem(activityFrame("sub-1", "act-shell", bashFailure()))))

	// Assert
	for _, message := range recordsAtLevel(t, s, "info") {
		if strings.Contains(message, "is now owned by") {
			t.Fatalf("info record %q, want no claim for a run its unit's book already owns", message)
		}
	}
}

func TestAUnitRowWhoseClaimFailsIsRefusedAndLogged(t *testing.T) {
	// Arrange: the claim is the one statement that updates owner_agent.
	d, s := newStore(t)
	writeOK(t, d, subagentShellAnnouncedByMain(""))
	if _, err := d.sql.ExecContext(ctx(), `CREATE TRIGGER refuse_owner BEFORE UPDATE OF owner_agent ON detached_work
	  BEGIN SELECT RAISE(ABORT, 'owner updates refused'); END`); err != nil {
		t.Fatalf("install the trigger: %v", err)
	}

	// Act
	_, err := d.WriteBatch(ctx(), "test-producer", WriteInteractive, batch(shellUnitIn("sub-1")), nil)

	// Assert
	if !errors.Is(err, ErrStorage) || !strings.Contains(err.Error(), `filing the detached work of unit "act-shell"`) {
		t.Fatalf("err = %v, want a storage failure naming the unit whose claim failed", err)
	}
	s.assertLogged(t, "error", "refused")
	if got := scalar[string](t, d, `SELECT owner_agent FROM detached_work WHERE work_id = 'act-shell'`); got != "agent-main" {
		t.Fatalf("owner_agent = %q, want the refused batch to leave the announcer in place", got)
	}
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM entry WHERE upsert_key = ?`, activityUpsertKeyPrefix+"act-shell"); got != 0 {
		t.Fatalf("unit rows = %d, want the refused batch to store nothing", got)
	}
}

func TestUnitRowKeyIsTheActivityRowsUpsertKey(t *testing.T) {
	// Act
	got := unitRowKey("act-shell")

	// Assert
	if !got.Valid || got.String != activityUpsertKeyPrefix+"act-shell" {
		t.Fatalf("unitRowKey = %+v, want the valid key %q", got, activityUpsertKeyPrefix+"act-shell")
	}
}

func TestAnAnnouncementAndARunFrameNameTheSameUnitRow(t *testing.T) {
	// Arrange: the two writers of a run's owner read the same unit row.
	work := detachedWork("act-shell", "act-shell", causeRequestedArm(), bashKind())

	// Act
	fromAnnouncement := spawningUnitKey(work, sql.NullString{String: "act-shell", Valid: true})

	// Assert
	if fromAnnouncement != unitRowKey("act-shell") {
		t.Fatalf("announcement's unit key = %+v, want the run frame's %+v", fromAnnouncement, unitRowKey("act-shell"))
	}
}

// ---- an activity's settle and an ending already on record ----

func TestASettleReplacesOnlyALostEnding(t *testing.T) {
	const firstAt, secondAt = 100, 200
	announced := pageEntry("w-announce", "detached:r", "main",
		frameItem(detachedFrame("main", detachedWork("task-r", "r", causeRequestedArm(), subagentKind("agent-2")))))
	settledAs := func(writeID string) *storev1.StoreEntry {
		return pageEntry(writeID, "activity:r", "main", frameItem(activityFrame("main", "r", subagentSuccess("r"))))
	}
	// The stream plane states a LOST the file plane's guard never sees.
	streamLost := func(writeID string) *storev1.StoreEntry {
		entry := fileSubagentLost(writeID, "r")
		entry.Plane = streamPlane()
		// Only a file entry states the conversion that produced it.
		entry.ConversionVersion = nil
		return entry
	}
	tests := []struct {
		name          string
		first, second *storev1.StoreEntry
		wantEnding    RunEnding
		wantAt        int64
	}{
		{name: "a LOST subagent that then settled", first: fileSubagentLost("w1", "r"), second: settledAs("w2"), wantEnding: RunEndingOnEvidence, wantAt: secondAt},
		{name: "a subagent that settled twice", first: settledAs("w1"), second: settledAs("w2"), wantEnding: RunEndingOnEvidence, wantAt: firstAt},
		{name: "a settled subagent then stated LOST", first: settledAs("w1"), second: streamLost("w2"), wantEnding: RunEndingOnEvidence, wantAt: firstAt},
		{name: "a LOST subagent stated LOST again", first: fileSubagentLost("w1", "r"), second: streamLost("w2"), wantEnding: RunEndingLost, wantAt: firstAt},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			now := int64(firstAt)
			d := newStoreWithClock(t, func() int64 { return now })
			writeOK(t, d, announced)
			writeOK(t, d, test.first)

			// Act
			now = secondAt
			writeOK(t, d, test.second)

			// Assert
			settled, err := d.RunSettlements(ctx(), []string{"r"})
			if err != nil || len(settled) != 1 || settled[0].Ending != test.wantEnding || settled[0].EndedAtMs != test.wantAt {
				t.Fatalf("settled = %+v err = %v, want ending %d at %d", settled, err, test.wantEnding, test.wantAt)
			}
		})
	}
}

func TestWhichBashCallsSettleEndsItsRun(t *testing.T) {
	const announcedAt, settledAt, endedAt = 100, 200, 300
	byUser := &conversationv1.AgentBashInterrupted_ByUser{ByUser: &conversationv1.AgentBashInterruptedByUser{}}
	announced := pageEntry("w-announce", "detached:r", "main",
		frameItem(detachedFrame("main", detachedWork("r", "r", causeRequestedArm(), bashKind()))))
	tests := []struct {
		name string
		// lost is whether the run was already concluded LOST when the call settled.
		lost   bool
		settle *conversationv1.AgentBash
		// wantAt is the row's end once the call settled, unset for a live row.
		wantAt     sql.NullInt64
		wantEnding RunEnding
	}{
		{name: "a cut call leaves a live run live", settle: bashInterrupted(&conversationv1.AgentBashInterrupted{Cause: byUser})},
		{name: "a cut call leaves a LOST run LOST", lost: true, settle: bashInterrupted(&conversationv1.AgentBashInterrupted{Cause: byUser}),
			wantAt: sql.NullInt64{Int64: announcedAt, Valid: true}, wantEnding: RunEndingLost},
		{name: "a result ends a live run", settle: bashSuccess(),
			wantAt: sql.NullInt64{Int64: settledAt, Valid: true}, wantEnding: RunEndingOnEvidence},
		{name: "a result ends a LOST run", lost: true, settle: bashSuccess(),
			wantAt: sql.NullInt64{Int64: settledAt, Valid: true}, wantEnding: RunEndingOnEvidence},
		{name: "a result that says the command was interrupted ends the run", settle: bashInterrupted(&conversationv1.AgentBashInterrupted{
			Cause: byUser, Output: &conversationv1.AgentBashOutput{}}),
			wantAt: sql.NullInt64{Int64: settledAt, Valid: true}, wantEnding: RunEndingOnEvidence},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			now := int64(announcedAt)
			d := newStoreWithClock(t, func() int64 { return now })
			writeOK(t, d, announced)
			if test.lost {
				writeOK(t, d, fileBashLost("w-lost", "r"))
			}

			// Act
			now = settledAt
			writeOK(t, d, pageEntry("w-settle", "activity:r", "main", frameItem(activityFrame("main", "r", test.settle))))

			// Assert
			if got := scalar[sql.NullInt64](t, d, `SELECT ended_at_ms FROM detached_work WHERE origin_unit = 'r'`); got != test.wantAt {
				t.Fatalf("ended_at_ms = %+v, want %+v", got, test.wantAt)
			}
			settled, err := d.RunSettlements(ctx(), []string{"r"})
			if err != nil {
				t.Fatalf("RunSettlements = %v", err)
			}
			if test.wantAt.Valid && (len(settled) != 1 || settled[0].Ending != test.wantEnding) {
				t.Fatalf("settled = %+v, want ending %d", settled, test.wantEnding)
			}

			// The run's own terminal has the last word in every case.
			now = endedAt
			writeOK(t, d, onFilePlane(bashEntry("w-own", "bash:r:terminal", "r", bashSuccess())))
			settled, err = d.RunSettlements(ctx(), []string{"r"})
			if err != nil || len(settled) != 1 || settled[0].Ending != RunEndingOnEvidence || settled[0].EndedAtMs != endedAt {
				t.Fatalf("settled = %+v err = %v, want the run's own ending at %d", settled, err, endedAt)
			}
		})
	}
}

// sentMessage is a send that reached a dormant subagent and resumed it.
func sentMessage() *conversationv1.AgentSendMessage {
	return &conversationv1.AgentSendMessage{Result: &conversationv1.AgentSendMessage_Success{Success: &conversationv1.AgentSendMessageSuccess{
		AddressedTo: "agent-2",
		Recipient:   &conversationv1.AgentSendMessageSuccess_RecipientAgentId{RecipientAgentId: &conversationv1.AgentId{Value: "agent-2"}},
		Delivery:    &conversationv1.AgentSendMessageSuccess_ResumedRecipient{ResumedRecipient: &conversationv1.AgentSendMessageResumedRecipient{}},
	}}}
}

// refusedMessage is a send that could not be delivered.
func refusedMessage() *conversationv1.AgentSendMessage {
	return &conversationv1.AgentSendMessage{Result: &conversationv1.AgentSendMessage_Failure{Failure: &conversationv1.AgentSendMessageFailure{AddressedTo: "agent-2"}}}
}

// announcedResumedRun is the shim's announcement of the subagent run a send resumed:
// the send's call id is the run's handle and its origin unit.
func announcedResumedRun() *storev1.StoreEntry {
	return pageEntry("w-announce", "detached:send", "main",
		frameItem(detachedFrame("main", detachedWork("send", "send", causeRequestedArm(), subagentKind("agent-2")))))
}

// resumedRunFrame is a frame of the run itself: a subagent arm under the send's
// activity id, in a row apart from the send's card.
func resumedRunFrame(writeID string, run *conversationv1.AgentSubagent) *storev1.StoreEntry {
	return pageEntry(writeID, "resumed-run:send", "main", frameItem(activityFrame("main", "send", run)))
}

// subagentFailed is a subagent's run that ended without a report.
func subagentFailed(failure *conversationv1.AgentSubagentFailure) *conversationv1.AgentSubagent {
	return &conversationv1.AgentSubagent{Result: &conversationv1.AgentSubagent_Failure{Failure: failure}}
}

// liveDetachedOf answers the handles the session's live set lists.
func liveDetachedOf(t *testing.T, d *DB) []string {
	t.Helper()
	live, err := d.LiveWork(ctx(), "main")
	if err != nil {
		t.Fatalf("LiveWork = %v", err)
	}
	var ids []string
	for _, work := range live.GetLiveDetachedRuns() {
		ids = append(ids, work.GetWork().GetValue())
	}
	return ids
}

func TestASettledSendLeavesTheRunItResumedLive(t *testing.T) {
	tests := []struct {
		name   string
		settle *conversationv1.AgentSendMessage
	}{
		{name: "the message was delivered", settle: sentMessage()},
		{name: "the message was refused", settle: refusedMessage()},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			d, _ := newStore(t)
			writeOK(t, d, announcedResumedRun())

			// Act
			writeOK(t, d, pageEntry("w-settle", "activity:send", "main", frameItem(activityFrame("main", "send", test.settle))))

			// Assert
			if got := liveDetachedOf(t, d); len(got) != 1 || got[0] != "send" {
				t.Fatalf("live detached = %v, want the resumed run", got)
			}
		})
	}
}

func TestAResumedRunsOwnTerminalEndsItsRow(t *testing.T) {
	const announcedAt, sentAt, endedAt = 100, 200, 300
	tests := []struct {
		name       string
		terminal   *conversationv1.AgentSubagent
		wantEnding RunEnding
	}{
		{name: "it succeeded", terminal: subagentSuccess("agent-2"), wantEnding: RunEndingOnEvidence},
		{name: "it failed", terminal: subagentFailed(&conversationv1.AgentSubagentFailure{}), wantEnding: RunEndingOnEvidence},
		{name: "the process that ran it was replaced", terminal: subagentFailed(&conversationv1.AgentSubagentFailure{Cause: &conversationv1.AgentSubagentFailure_Lost{Lost: lostArm()}}), wantEnding: RunEndingLost},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange
			now := int64(announcedAt)
			d := newStoreWithClock(t, func() int64 { return now })
			writeOK(t, d, announcedResumedRun())
			now = sentAt
			writeOK(t, d, pageEntry("w-settle", "activity:send", "main", frameItem(activityFrame("main", "send", sentMessage()))))

			// Act
			now = endedAt
			writeOK(t, d, resumedRunFrame("w-end", test.terminal))

			// Assert
			settled, err := d.RunSettlements(ctx(), []string{"send"})
			if err != nil || len(settled) != 1 || settled[0].Ending != test.wantEnding || settled[0].EndedAtMs != endedAt {
				t.Fatalf("settled = %+v err = %v, want ending %d at %d", settled, err, test.wantEnding, endedAt)
			}
			if got := liveDetachedOf(t, d); len(got) != 0 {
				t.Fatalf("live detached = %v, want none", got)
			}
		})
	}
}

func TestASendThatResumedNoRunSettlesWithNoRow(t *testing.T) {
	// Arrange: the recipient was still running, so nothing was announced.
	d, _ := newStore(t)

	// Act
	writeOK(t, d, pageEntry("w-settle", "activity:send", "main", frameItem(activityFrame("main", "send", sentMessage()))))

	// Assert
	if got := scalar[int](t, d, `SELECT COUNT(*) FROM detached_work`); got != 0 {
		t.Fatalf("detached rows = %d, want none", got)
	}
}

func TestASettleLeavesAnEndingItCannotReadAsItIs(t *testing.T) {
	// Arrange: an ended row whose terminal is no message.
	d, s := newStore(t)
	if _, err := d.sql.Exec(`INSERT INTO detached_work (work_id, kind, origin_unit, announced_at_ms, ended_at_ms, terminal)
	  VALUES ('task-r', 'subagent', 'r', 1, 5, x'1a7f01')`); err != nil {
		t.Fatalf("seed: %v", err)
	}

	// Act
	writeOK(t, d, pageEntry("w1", "activity:r", "main", frameItem(activityFrame("main", "r", subagentSuccess("r")))))

	// Assert
	if got := scalar[int64](t, d, `SELECT ended_at_ms FROM detached_work WHERE origin_unit = 'r'`); got != 5 {
		t.Errorf("ended_at_ms = %d, want the recorded 5", got)
	}
	s.assertLogged(t, "error", "no serialized message")
	s.assertContext(t, "activity_id", "r")
	s.assertContext(t, "task_id", "task-r")
}

func TestCloseDetachedByOriginReportsAStorageFailure(t *testing.T) {
	// Arrange: a transaction already ended fails the lookup.
	d, s := newStore(t)
	tx, err := d.sql.Begin()
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatalf("rollback: %v", err)
	}

	// Act
	err = d.closeDetachedByOrigin(ctx(), tx, "r", []byte{1}, false, testNow)

	// Assert
	if !errors.Is(err, ErrStorage) {
		t.Fatalf("err = %v, want ErrStorage", err)
	}
	s.assertLogged(t, "error", "reading the detached work of origin unit")
	s.assertContext(t, "activity_id", "r")
}
