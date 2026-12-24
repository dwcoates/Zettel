package wsm

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

func TestOpenFaultMintsAnIdentity(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	id, err := s.OpenFault(context.Background(), Fault{Kind: "store_unreachable", Detail: "dial refused", OpenedAt: instant})

	// Assert
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	if len(id) != IDLength {
		t.Fatalf("fault id = %q, want %d characters", id, IDLength)
	}
}

func TestOpenFaultRefusesAnEmptyKind(t *testing.T) {
	// Arrange
	s, log := testStore(t)

	// Act
	_, err := s.OpenFault(context.Background(), Fault{Detail: "no kind", OpenedAt: instant})

	// Assert
	if err == nil {
		t.Fatalf("OpenFault with no kind succeeded")
	}
	if !loggedOperation(log, "daemon.wsm.open_fault", "error") {
		t.Fatalf("the refusal was not logged at error: %v", log.Records())
	}
}

func TestOpenFaultsScopesByWorkspace(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if _, err := s.OpenFault(context.Background(), Fault{Workspace: &ws.ID, Kind: "keepalive_failed", OpenedAt: instant}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	if _, err := s.OpenFault(context.Background(), Fault{Kind: "keepalive_failed", OpenedAt: instant}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}

	// Act
	got, err := s.OpenFaults(context.Background(), FaultScope{Workspace: &ws.ID})

	// Assert
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(got) != 1 || got[0].Workspace == nil || *got[0].Workspace != ws.ID {
		t.Fatalf("faults = %+v, want only the workspace's own", got)
	}
}

func TestOpenFaultsScopesByKind(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	if _, err := s.OpenFault(context.Background(), Fault{Kind: "converter_defect", OpenedAt: instant}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	if _, err := s.OpenFault(context.Background(), Fault{Kind: "log_sink_poisoned", OpenedAt: instant}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}

	// Act
	got, err := s.OpenFaults(context.Background(), FaultScope{Kind: "converter_defect"})

	// Assert
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(got) != 1 || got[0].Kind != "converter_defect" {
		t.Fatalf("faults = %+v, want only the converter defect", got)
	}
}

func TestOpenFaultsExcludesAResolvedFault(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	id, err := s.OpenFault(context.Background(), Fault{Kind: "vendor_query_failed", OpenedAt: instant})
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	if err := s.CloseFault(context.Background(), id, instant.Add(time.Minute)); err != nil {
		t.Fatalf("CloseFault: %v", err)
	}

	// Act
	got, err := s.OpenFaults(context.Background(), FaultScope{})

	// Assert
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("faults = %+v, want none open", got)
	}
}

func TestCloseFaultPersistsTheResolvedInstant(t *testing.T) {
	// Arrange — a card that reopens unresolved on every boot is what the
	// persisted instant makes unrepresentable.
	s, _ := testStore(t)
	id, err := s.OpenFault(context.Background(), Fault{Kind: "store_unreachable", OpenedAt: instant})
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	resolved := instant.Add(time.Hour)

	// Act
	if err := s.CloseFault(context.Background(), id, resolved); err != nil {
		t.Fatalf("CloseFault: %v", err)
	}

	// Assert
	got, err := s.Fault(context.Background(), id)
	if err != nil {
		t.Fatalf("Fault: %v", err)
	}
	if got.ResolvedAt == nil || !got.ResolvedAt.Equal(resolved) {
		t.Fatalf("resolved at = %v, want %v", got.ResolvedAt, resolved)
	}
}

func TestCloseFaultRefusesAnAlreadyResolvedFault(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	id, err := s.OpenFault(context.Background(), Fault{Kind: "store_unreachable", OpenedAt: instant})
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	if err := s.CloseFault(context.Background(), id, instant.Add(time.Minute)); err != nil {
		t.Fatalf("CloseFault: %v", err)
	}

	// Act
	err = s.CloseFault(context.Background(), id, instant.Add(time.Hour))

	// Assert
	if err == nil {
		t.Fatalf("CloseFault on a resolved fault succeeded")
	}
	if !loggedOperation(log, "daemon.wsm.close_fault", "error") {
		t.Fatalf("the refusal was not logged at error: %v", log.Records())
	}
}

func TestCloseFaultRefusesAnUnknownFault(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	err := s.CloseFault(context.Background(), FaultID("absent"), instant)

	// Assert
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("CloseFault = %v, want ErrNotFound", err)
	}
}

func TestFaultRefusesAnUnknownFault(t *testing.T) {
	// Arrange
	s, _ := testStore(t)

	// Act
	_, err := s.Fault(context.Background(), FaultID("absent"))

	// Assert
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("Fault = %v, want ErrNotFound", err)
	}
}

func TestForgetDeletesAWorkspacesFaults(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	if _, err := s.OpenFault(context.Background(), Fault{Workspace: &ws.ID, Kind: "keepalive_failed", OpenedAt: instant}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}

	// Act
	if _, err := s.Forget(context.Background(), ws.ID); err != nil {
		t.Fatalf("Forget: %v", err)
	}

	// Assert
	if n := scalar[int](t, s, `SELECT count(*) FROM faults WHERE workspace_id = ?`, ws.ID); n != 0 {
		t.Fatalf("%d faults survived the nuke, want none", n)
	}
}

func TestOpenFaultRoundTripsTheTypedArmEvidence(t *testing.T) {
	// Arrange: the typed arm's own fields travel on the record, so the reporter
	// fills the arm rather than parsing them back out of the prose detail.
	s, _ := testStore(t)
	ws := testWorkspace(t, s)

	// Act.
	id, err := s.OpenFault(context.Background(), Fault{
		Workspace: &ws.ID,
		Kind:      "shim_start_failed",
		Detail:    "the shim exited during bring-up",
		Evidence:  map[string]string{"exit_code": "127", "stderr_tail": "node: not found"},
	})
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	got, err := s.Fault(context.Background(), id)

	// Assert.
	if err != nil {
		t.Fatalf("Fault: %v", err)
	}
	if got.Evidence["exit_code"] != "127" || got.Evidence["stderr_tail"] != "node: not found" {
		t.Fatalf("evidence = %v, want the recorded exit code and stderr tail", got.Evidence)
	}
}

func TestOpenFaultStoresAbsentEvidenceAsAnEmptyObject(t *testing.T) {
	// Arrange: an absent map and an empty one read back the same, so a decode
	// never has to guess.
	s, _ := testStore(t)

	// Act.
	id, err := s.OpenFault(context.Background(), Fault{Kind: "wsm_read_only"})
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	got, err := s.Fault(context.Background(), id)

	// Assert.
	if err != nil {
		t.Fatalf("Fault: %v", err)
	}
	if len(got.Evidence) != 0 {
		t.Fatalf("evidence = %v, want it empty", got.Evidence)
	}
}

func TestOpenFaultsCarriesTheEvidence(t *testing.T) {
	// Arrange.
	s, _ := testStore(t)
	if _, err := s.OpenFault(context.Background(), Fault{
		Kind: "log_sink_poisoned", Evidence: map[string]string{"sink": "/w/.claude/emacs/daemon.log"},
	}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}

	// Act.
	got, err := s.OpenFaults(context.Background(), FaultScope{})

	// Assert.
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if len(got) != 1 || got[0].Evidence["sink"] != "/w/.claude/emacs/daemon.log" {
		t.Fatalf("faults = %+v, want the evidence carried", got)
	}
}

func TestOpenFaultsRefusesTheWholeReadOnCorruptEvidence(t *testing.T) {
	// Arrange: a fault whose typed arm cannot be filled is never reported as
	// one that can, so the corrupt row fails the read rather than degrading.
	s, _ := testStore(t)
	if _, err := s.OpenFault(context.Background(), Fault{Kind: "link_severed"}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	corrupt(t, s, `UPDATE faults SET evidence = 'not json'`)

	// Act.
	_, err := s.OpenFaults(context.Background(), FaultScope{})

	// Assert.
	if err == nil {
		t.Fatal("OpenFaults() = nil error, want the corrupt row to fail the read")
	}
}

// TestOpenFaultRefusesAForgottenWorkspaceAsNotFound is the shim-death
// cascade's root: the link watcher, the health reporter and the lifecycle sink
// all outlive a registry row, so a shim that dies after its workspace has been
// forgotten opens a fault about a workspace that is gone. The foreign key
// always refused it; what it refused WITH was `FOREIGN KEY constraint failed
// (787)` at ERROR, in three layers at once.
func TestOpenFaultRefusesAForgottenWorkspaceAsNotFound(t *testing.T) {
	tests := []struct {
		name        string
		registered  bool
		wantErr     error
		wantLevel   string
		wantSuccess bool
	}{
		{
			name:        "a workspace the registry still holds",
			registered:  true,
			wantLevel:   "debug",
			wantSuccess: true,
		},
		{
			name:       "a workspace forgotten while its shim was dying",
			registered: false,
			wantErr:    ErrNotFound,
			wantLevel:  "debug",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s, log := testStore(t)
			id := WorkspaceID("0000000000000000")
			if tt.registered {
				id = testWorkspace(t, s).ID
			}

			// Act.
			_, err := s.OpenFault(context.Background(), Fault{
				Workspace: &id, Kind: "shim_died", Detail: "the shim process is gone", OpenedAt: instant,
			})

			// Assert.
			if tt.wantSuccess {
				if err != nil {
					t.Fatalf("OpenFault: %v", err)
				}
			} else if !errors.Is(err, tt.wantErr) {
				t.Fatalf("OpenFault error = %v, want %v", err, tt.wantErr)
			}
			if loggedOperation(log, "daemon.wsm.open_fault", "error") {
				t.Fatalf("the write was reported at error: %v", log.Records())
			}
		})
	}
}

func TestFaultRecordedMatchesByWhatTheFaultWasRaisedAbout(t *testing.T) {
	recordedEvidence := map[string]string{"turn": "adopted-1", "unit": "msg-1:0", "why": "answer_row_unresolved"}
	tests := []struct {
		name     string
		resolved bool
		kind     string
		evidence map[string]string
		want     bool
	}{
		{name: "an open fault with the same evidence", kind: "final_answer_unresolved", evidence: recordedEvidence, want: true},
		{name: "a resolved fault with the same evidence", resolved: true, kind: "final_answer_unresolved", evidence: recordedEvidence, want: true},
		{name: "a subset of the recorded evidence", kind: "final_answer_unresolved", evidence: map[string]string{"turn": "adopted-1"}, want: true},
		{name: "another turn", kind: "final_answer_unresolved", evidence: map[string]string{"turn": "adopted-2", "unit": "msg-1:0", "why": "answer_row_unresolved"}, want: false},
		{name: "another kind", kind: "keepalive_failed", evidence: recordedEvidence, want: false},
		{name: "an evidence key the record does not carry", kind: "final_answer_unresolved", evidence: map[string]string{"turn": "adopted-1", "agent": "main"}, want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s, _ := testStore(t)
			ws := testWorkspace(t, s)
			id, err := s.OpenFault(context.Background(), Fault{
				Workspace: &ws.ID, Kind: "final_answer_unresolved", Detail: "no drawn row", Evidence: recordedEvidence, OpenedAt: instant,
			})
			if err != nil {
				t.Fatalf("OpenFault: %v", err)
			}
			if tt.resolved {
				if err := s.CloseFault(context.Background(), id, instant.Add(time.Minute)); err != nil {
					t.Fatalf("CloseFault: %v", err)
				}
			}

			// Act.
			got, err := s.FaultRecorded(context.Background(), FaultMatch{Workspace: ws.ID, Kind: tt.kind, Evidence: tt.evidence})

			// Assert.
			if err != nil {
				t.Fatalf("FaultRecorded: %v", err)
			}
			if got != tt.want {
				t.Fatalf("FaultRecorded = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestFaultRecordedIsScopedToItsWorkspace(t *testing.T) {
	// Arrange.
	s, _ := testStore(t)
	raised := testWorkspaceNamed(t, s, "raised")
	other := testWorkspaceNamed(t, s, "other")
	evidence := map[string]string{"turn": "adopted-1"}
	if _, err := s.OpenFault(context.Background(), Fault{
		Workspace: &raised.ID, Kind: "final_answer_unresolved", Evidence: evidence, OpenedAt: instant,
	}); err != nil {
		t.Fatalf("OpenFault: %v", err)
	}

	// Act.
	got, err := s.FaultRecorded(context.Background(), FaultMatch{Workspace: other.ID, Kind: "final_answer_unresolved", Evidence: evidence})

	// Assert.
	if err != nil {
		t.Fatalf("FaultRecorded: %v", err)
	}
	if got {
		t.Fatalf("FaultRecorded = true for a workspace that raised nothing")
	}
}

func TestFaultRecordedRefusesAnIllFormedMatch(t *testing.T) {
	tests := []struct {
		name  string
		match func(ws WorkspaceID) FaultMatch
	}{
		{name: "no kind", match: func(ws WorkspaceID) FaultMatch { return FaultMatch{Workspace: ws} }},
		{name: "no workspace", match: func(WorkspaceID) FaultMatch { return FaultMatch{Kind: "final_answer_unresolved"} }},
		{name: "an evidence key that is no field name", match: func(ws WorkspaceID) FaultMatch {
			return FaultMatch{Workspace: ws, Kind: "final_answer_unresolved", Evidence: map[string]string{"turn') OR 1=1 --": "x"}}
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s, log := testStore(t)
			ws := testWorkspace(t, s)

			// Act.
			_, err := s.FaultRecorded(context.Background(), tt.match(ws.ID))

			// Assert.
			if err == nil {
				t.Fatalf("FaultRecorded accepted an ill-formed match")
			}
			if !loggedOperation(log, "daemon.wsm.fault_recorded", "error") {
				t.Fatalf("the refusal was not logged at error: %v", log.Records())
			}
		})
	}
}

// TestEveryReadOfTheOpenFaultsIsServedByTheirIndex pins the plan of each scope:
// one walk of the open faults' own index, in the order the read answers in. A
// scan of the table read 81,550 rows to answer one (2026-12-23), and a sort
// means the planner left the index for another.
func TestEveryReadOfTheOpenFaultsIsServedByTheirIndex(t *testing.T) {
	ws := WorkspaceID("0000000000000001")
	tests := []struct {
		name  string
		scope FaultScope
	}{
		{name: "every open fault"},
		{name: "one workspace's", scope: FaultScope{Workspace: &ws}},
		{name: "one kind's", scope: FaultScope{Kind: "link_severed"}},
		{name: "one workspace's of one kind", scope: FaultScope{Workspace: &ws, Kind: "link_severed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			query, args := openFaultsQuery(tt.scope)

			// Act
			plan := queryPlan(t, s, query, args...)

			// Assert
			if !slices.Equal(plan, []string{"SCAN faults USING INDEX faults_open"}) {
				t.Fatalf("plan = %q, want the open faults' index alone, with no sort", plan)
			}
		})
	}
}

func TestOpenFaultsAnswersOldestFirstThenByID(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	for _, f := range []Fault{
		{ID: "c", Kind: "link_severed", OpenedAt: instant.Add(time.Minute)},
		{ID: "b", Kind: "link_severed", OpenedAt: instant},
		{ID: "a", Kind: "link_severed", OpenedAt: instant.Add(time.Minute)},
	} {
		if _, err := s.OpenFault(context.Background(), f); err != nil {
			t.Fatalf("OpenFault: %v", err)
		}
	}

	// Act
	got, err := s.OpenFaults(context.Background(), FaultScope{})

	// Assert
	if err != nil {
		t.Fatalf("OpenFaults: %v", err)
	}
	if ids := faultIDs(got); !slices.Equal(ids, []FaultID{"b", "a", "c"}) {
		t.Fatalf("faults = %v, want b, a, c", ids)
	}
}

// faultIDs answers each fault's id, in order.
func faultIDs(faults []Fault) []FaultID {
	out := make([]FaultID, len(faults))
	for i, f := range faults {
		out[i] = f.ID
	}
	return out
}

func TestTheMigrationIndexesTheOpenFaults(t *testing.T) {
	// Arrange
	path := layout3Fixture(t)

	// Act
	handle, err := Open(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open on a layout-3 database: %v", err)
	}
	defer handle.Close()

	// Assert
	if n := scalar[int](t, handle.(*store), `SELECT count(*) FROM sqlite_master WHERE type = 'index' AND name = 'faults_open' AND tbl_name = 'faults'`); n != 1 {
		t.Fatalf("faults_open indexes = %d, want 1", n)
	}
}

// resolvedFault records a fault of KIND resolved at AT.
func resolvedFault(t *testing.T, s *store, kind string, at time.Time) FaultID {
	t.Helper()
	id, err := s.OpenFault(context.Background(), Fault{Kind: kind, OpenedAt: at, ResolvedAt: &at})
	if err != nil {
		t.Fatalf("OpenFault: %v", err)
	}
	return id
}

func TestPruneResolvedFaultsDropsOnlyWhatIsDue(t *testing.T) {
	tests := []struct {
		name     string
		kind     string
		resolved time.Time
		open     bool
		wantGone bool
	}{
		{name: "a named kind resolved before the instant", kind: "bounce_disposition", resolved: instant.Add(-time.Nanosecond), wantGone: true},
		{name: "the second named kind resolved before the instant", kind: "bounce_died", resolved: instant.Add(-time.Hour), wantGone: true},
		{name: "a named kind resolved at the instant", kind: "bounce_disposition", resolved: instant},
		{name: "a named kind resolved after the instant", kind: "bounce_disposition", resolved: instant.Add(time.Hour)},
		{name: "a kind not named, however old", kind: "final_answer_unresolved", resolved: instant.Add(-1000 * time.Hour)},
		{name: "a named kind still open, however old", kind: "bounce_disposition", resolved: instant.Add(-1000 * time.Hour), open: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, _ := testStore(t)
			fault := Fault{Kind: tt.kind, OpenedAt: tt.resolved}
			if !tt.open {
				fault.ResolvedAt = &tt.resolved
			}
			id, err := s.OpenFault(context.Background(), fault)
			if err != nil {
				t.Fatalf("OpenFault: %v", err)
			}

			// Act
			removed, err := s.PruneResolvedFaults(context.Background(), []string{"bounce_disposition", "bounce_died"}, instant)

			// Assert
			if err != nil {
				t.Fatalf("PruneResolvedFaults: %v", err)
			}
			_, readErr := s.Fault(context.Background(), id)
			if gone := errors.Is(readErr, ErrNotFound); gone != tt.wantGone || (removed == 1) != tt.wantGone {
				t.Fatalf("gone = %v and removed = %d (read %v), want gone %v", gone, removed, readErr, tt.wantGone)
			}
		})
	}
}

// fillFaultWindow writes one prune window of resolved faults of KIND, long due.
func fillFaultWindow(t *testing.T, s *store, kind string) {
	t.Helper()
	corrupt(t, s, `
WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < ?)
INSERT INTO faults (id, kind, detail, evidence, opened_at, resolved_at) SELECT 'filler-' || i, ?, '', '{}', 1, 1 FROM n`, faultPruneWindow, kind)
}

// TestPruneResolvedFaultsWalksPastItsWindow pins that a walk goes on past its
// first step, whether or not that step held anything to drop, and answers what
// every step dropped.
func TestPruneResolvedFaultsWalksPastItsWindow(t *testing.T) {
	tests := []struct {
		name        string
		firstWindow string
		wantRemoved int64
		wantLeft    int
	}{
		{name: "a first step with nothing due", firstWindow: "final_answer_unresolved", wantRemoved: 1, wantLeft: faultPruneWindow},
		{name: "a first step all due", firstWindow: "bounce_disposition", wantRemoved: faultPruneWindow + 1, wantLeft: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one whole window, then a due row in the next.
			s, _ := testStore(t)
			fillFaultWindow(t, s, tt.firstWindow)
			due := resolvedFault(t, s, "bounce_disposition", instant.Add(-time.Hour))

			// Act
			removed, err := s.PruneResolvedFaults(context.Background(), []string{"bounce_disposition"}, instant)

			// Assert
			if err != nil || removed != tt.wantRemoved {
				t.Fatalf("PruneResolvedFaults = %d, %v; want %d", removed, err, tt.wantRemoved)
			}
			if _, err := s.Fault(context.Background(), due); !errors.Is(err, ErrNotFound) {
				t.Fatalf("Fault = %v, want the second window's due fault gone", err)
			}
			if n := scalar[int](t, s, `SELECT count(*) FROM faults`); n != tt.wantLeft {
				t.Fatalf("%d faults left, want %d", n, tt.wantLeft)
			}
		})
	}
}

// TestPruneResolvedFaultsCommitsEachWindowAlone pins that a step holds no more
// than its window: with the second window's row refused, the first window's are
// already gone and counted. One statement over the whole table would have
// dropped none, and held the state database's one connection for all of it.
func TestPruneResolvedFaultsCommitsEachWindowAlone(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	fillFaultWindow(t, s, "bounce_disposition")
	refused := resolvedFault(t, s, "bounce_died", instant.Add(-time.Hour))
	corrupt(t, s, `CREATE TRIGGER refuse_delete BEFORE DELETE ON faults WHEN OLD.kind = 'bounce_died' BEGIN SELECT RAISE(ABORT, 'refused'); END`)

	// Act
	removed, err := s.PruneResolvedFaults(context.Background(), []string{"bounce_disposition", "bounce_died"}, instant)

	// Assert
	if err == nil || removed != faultPruneWindow {
		t.Fatalf("PruneResolvedFaults = %d, %v; want the first window's %d and the refusal", removed, err, faultPruneWindow)
	}
	if _, err := s.Fault(context.Background(), refused); err != nil {
		t.Fatalf("Fault = %v, want the refused fault kept", err)
	}
	if n := scalar[int](t, s, `SELECT count(*) FROM faults`); n != 1 {
		t.Fatalf("%d faults left, want the refused one alone", n)
	}
}

func TestPruneResolvedFaultsRefusesAnIllFormedPrune(t *testing.T) {
	tests := []struct {
		name   string
		kinds  []string
		before time.Time
	}{
		{name: "no kind", before: instant},
		{name: "no instant", kinds: []string{"bounce_disposition"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			resolvedFault(t, s, "bounce_disposition", instant.Add(-time.Hour))

			// Act
			_, err := s.PruneResolvedFaults(context.Background(), tt.kinds, tt.before)

			// Assert
			if err == nil {
				t.Fatal("PruneResolvedFaults accepted an ill-formed prune")
			}
			if !loggedOperation(log, "daemon.wsm.prune_resolved_faults", "error") {
				t.Fatalf("the refusal was not logged at error: %v", log.Records())
			}
			if n := scalar[int](t, s, `SELECT count(*) FROM faults`); n != 1 {
				t.Fatalf("%d faults left, want the one kept", n)
			}
		})
	}
}

func TestPruneResolvedFaultsIsRefusedOnAReadOnlyHandle(t *testing.T) {
	// Arrange: nothing is due, so only the handle can be what refuses.
	log := dlog.NewTestLogger()
	ro, err := OpenReadOnly(context.Background(), writableStore(t), WithUnsyncedWrites(), WithLogger(log))
	if err != nil {
		t.Fatalf("OpenReadOnly: %v", err)
	}
	defer ro.Close()

	// Act
	_, err = ro.PruneResolvedFaults(context.Background(), []string{"bounce_disposition"}, instant)

	// Assert
	if !errors.Is(err, ErrReadOnly) {
		t.Fatalf("PruneResolvedFaults = %v, want ErrReadOnly", err)
	}
	if !loggedOperation(log, "daemon.wsm.prune_resolved_faults", "error") {
		t.Fatalf("the refusal was not logged at error: %v", log.Records())
	}
}

func TestPruneResolvedFaultsAnswersAReadThatFails(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	corrupt(t, s, `ALTER TABLE faults RENAME TO faults_gone`)

	// Act
	_, err := s.PruneResolvedFaults(context.Background(), []string{"bounce_disposition"}, instant)

	// Assert
	if err == nil {
		t.Fatal("PruneResolvedFaults walked a table that is not there")
	}
	if !loggedOperation(log, "daemon.wsm.prune_resolved_faults", "error") {
		t.Fatalf("the failure was not logged at error: %v", log.Records())
	}
}

func TestPruneResolvedFaultsKeepsTheRowsOfAStepThatFails(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	id := resolvedFault(t, s, "bounce_disposition", instant.Add(-time.Hour))
	corrupt(t, s, `CREATE TRIGGER refuse_delete BEFORE DELETE ON faults BEGIN SELECT RAISE(ABORT, 'refused'); END`)

	// Act
	removed, err := s.PruneResolvedFaults(context.Background(), []string{"bounce_disposition"}, instant)

	// Assert
	if err == nil || removed != 0 {
		t.Fatalf("PruneResolvedFaults = %d, %v; want the refused delete", removed, err)
	}
	if _, err := s.Fault(context.Background(), id); err != nil {
		t.Fatalf("Fault = %v, want the fault kept", err)
	}
	if !loggedOperation(log, "daemon.wsm.prune_resolved_faults", "error") {
		t.Fatalf("the failure was not logged at error: %v", log.Records())
	}
}
