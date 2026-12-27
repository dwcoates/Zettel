package runtimemetrics

import (
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/state/filestate"
)

// The uses the tests record.
var (
	poolRead   = filestate.OperationUse{Kind: filestate.OperationRead, Conn: filestate.ConnectionReader}
	writerRead = filestate.OperationUse{Kind: filestate.OperationRead, Conn: filestate.ConnectionWriter}
	aWrite     = filestate.OperationUse{Kind: filestate.OperationWrite, Conn: filestate.ConnectionWriter}
)

func TestTheStateOperationsServeWhatEachCost(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act: one operation read twice and written once, and a wait given up on.
	s.ObserveStateWait("daemon.wsm.workspace", poolRead, 500*time.Millisecond)
	s.ObserveStateHold("daemon.wsm.workspace", poolRead, 250*time.Millisecond)
	s.ObserveStateWait("daemon.wsm.workspace", poolRead, 250*time.Millisecond)
	s.ObserveStateHold("daemon.wsm.workspace", poolRead, 50*time.Millisecond)
	s.ObserveStateWait("daemon.wsm.workspace", aWrite, 0)
	s.ObserveStateHold("daemon.wsm.workspace", aWrite, 2*time.Millisecond)
	s.ObserveStateWait("daemon.wsm.forget", aWrite, 1500*time.Millisecond)
	s.ObserveStateHold("daemon.wsm.registry_stamp", writerRead, time.Millisecond)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_state_operations_total{connection="reader",kind="read",operation="daemon.wsm.workspace"} 2`,
		`zettel_state_operations_total{connection="writer",kind="read",operation="daemon.wsm.registry_stamp"} 1`,
		`zettel_state_hold_seconds_count{connection="writer",kind="read"} 1`,
		`zettel_state_operation_held_seconds_total{connection="reader",kind="read",operation="daemon.wsm.workspace"} 0.3`,
		`zettel_state_operation_waited_seconds_total{connection="reader",kind="read",operation="daemon.wsm.workspace"} 0.75`,
		`zettel_state_operations_total{connection="writer",kind="write",operation="daemon.wsm.workspace"} 1`,
		`zettel_state_operation_held_seconds_total{connection="writer",kind="write",operation="daemon.wsm.workspace"} 0.002`,
		// A wait given up on is time waited and no run.
		`zettel_state_operations_total{connection="writer",kind="write",operation="daemon.wsm.forget"} 0`,
		`zettel_state_operation_waited_seconds_total{connection="writer",kind="write",operation="daemon.wsm.forget"} 1.5`,
		// A hold of exactly the goal is within it.
		`zettel_state_hold_seconds_bucket{connection="reader",kind="read",le="0.025"} 0`,
		`zettel_state_hold_seconds_bucket{connection="reader",kind="read",le="0.05"} 1`,
		`zettel_state_hold_seconds_count{connection="reader",kind="read"} 2`,
		`zettel_state_hold_seconds_count{connection="writer",kind="write"} 1`,
		`zettel_state_wait_seconds_bucket{connection="writer",kind="write",le="1"} 1`,
		`zettel_state_wait_seconds_bucket{connection="writer",kind="write",le="2"} 2`,
	)
}

func TestEveryUseIsServedBeforeTheirFirstOperation(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)

	// Act
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_state_hold_seconds_count{connection="writer",kind="read"} 0`,
		`zettel_state_wait_seconds_count{connection="writer",kind="read"} 0`,
		`zettel_state_hold_seconds_count{connection="reader",kind="read"} 0`, `zettel_state_hold_seconds_count{connection="writer",kind="write"} 0`,
		`zettel_state_wait_seconds_count{connection="reader",kind="read"} 0`, `zettel_state_wait_seconds_count{connection="writer",kind="write"} 0`,
	)
}

// TestOperationsFirstSeenTogetherLoseNothing pins the lock-free publication:
// many goroutines each recording operations nobody has recorded yet.
func TestOperationsFirstSeenTogetherLoseNothing(t *testing.T) {
	// Arrange
	const goroutines, operations = 8, 20
	o := newStateOperations()
	var together sync.WaitGroup
	start := make(chan struct{})

	// Act
	for range goroutines {
		together.Add(1)
		go func() {
			defer together.Done()
			<-start
			for i := range operations {
				o.tally(stateOperation{op: strings.Repeat("x", i), use: poolRead}).runs.Add(1)
			}
		}()
	}
	close(start)
	together.Wait()

	// Assert
	tallies := *o.tallies.Load()
	if len(tallies) != operations {
		t.Fatalf("operations = %d, want %d", len(tallies), operations)
	}
	for key, tally := range tallies {
		if got := tally.runs.Load(); got != goroutines {
			t.Fatalf("runs of %q = %d, want %d", key.op, got, goroutines)
		}
	}
}

func TestRecordingAStateOperationAllocatesNothing(t *testing.T) {
	// Arrange: the operation's first run has published its totals.
	s, _ := openSurface(t)
	record := func() {
		s.ObserveStateWait("daemon.wsm.workspace", poolRead, time.Millisecond)
		s.ObserveStateHold("daemon.wsm.workspace", poolRead, time.Millisecond)
	}
	record()

	// Act
	allocations := testing.AllocsPerRun(100, record)

	// Assert
	if allocations != 0 {
		t.Fatalf("allocations per operation = %v, want none", allocations)
	}
}

func TestAnUnknownOperationUseIsABrokenInvariant(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	defer func() {
		// Assert
		if got, _ := recover().(string); !strings.Contains(got, StateHoldName) {
			t.Fatalf("panic = %q, want it to name %s", got, StateHoldName)
		}
	}()

	// Act
	s.ObserveStateHold("daemon.wsm.workspace", filestate.OperationUse{Kind: "neither"}, time.Millisecond)
}

func TestTheOffSurfaceCountsNoStateOperation(t *testing.T) {
	// Arrange
	var s *Surface

	// Act / Assert: neither call panics.
	s.ObserveStateWait("daemon.wsm.workspace", poolRead, time.Millisecond)
	s.ObserveStateHold("daemon.wsm.workspace", poolRead, time.Millisecond)
}
