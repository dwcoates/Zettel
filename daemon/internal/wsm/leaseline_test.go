package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// askedTogether stands one acquisition for each of WORKSPACES in S's line, as
// callers that came while another transaction had the connection.
func askedTogether(s *store, workspaces ...WorkspaceID) []*leaseRequest {
	requests := make([]*leaseRequest, len(workspaces))
	for i, ws := range workspaces {
		requests[i] = &leaseRequest{
			want:   Lease{ID: LeaseID(fmt.Sprintf("lease-%d", i)), Workspace: ws, Holder: HolderRestart, Policy: PolicyHold},
			fields: dlog.Context{dlog.KeyWorkspaceID: string(ws)},
			done:   make(chan struct{}),
		}
		s.leaseLine.join(requests[i])
	}
	return requests
}

// commitsOf counts the transactions LOG says OP committed.
func commitsOf(log *dlog.TestLogger, op string) int {
	n := 0
	for _, r := range log.Records() {
		if r.Operation == op && r.Message == "wrote durable state" {
			n++
		}
	}
	return n
}

func TestLeasesAskedForTogetherAreDecidedInOneTransaction(t *testing.T) {
	held := func(err error) bool { var held *LeaseHeldError; return errors.As(err, &held) }
	taken := func(err error) bool { return err == nil }
	tests := []struct {
		name string
		// arrange answers the workspaces asked for, in order.
		arrange     func(t *testing.T, s *store) []WorkspaceID
		want        []func(error) bool
		wantCommits int
	}{
		{
			name: "every lease of a handover",
			arrange: func(t *testing.T, s *store) []WorkspaceID {
				return []WorkspaceID{testWorkspace(t, s).ID, testWorkspace(t, s).ID, testWorkspace(t, s).ID}
			},
			want: []func(error) bool{taken, taken, taken}, wantCommits: 1,
		},
		{
			name: "one held already keeps none of the others from being taken",
			arrange: func(t *testing.T, s *store) []WorkspaceID {
				busy := testWorkspace(t, s)
				corrupt(t, s, `INSERT INTO leases (`+leaseColumns+`) VALUES ('merge', ?, ?, ?, 0)`, busy.ID, int(HolderMerge), int(PolicyHold))
				return []WorkspaceID{testWorkspace(t, s).ID, busy.ID, testWorkspace(t, s).ID}
			},
			want: []func(error) bool{taken, held, taken}, wantCommits: 1,
		},
		{
			name: "nor does one whose workspace is gone or finished",
			arrange: func(t *testing.T, s *store) []WorkspaceID {
				finished := testLinkedWorkspace(t, s)
				if err := s.MarkFinished(context.Background(), finished.ID, Finish{At: time.Now(), By: FinishByAgent, Outcome: OutcomeAbandoned}); err != nil {
					t.Fatalf("MarkFinished: %v", err)
				}
				return []WorkspaceID{"absent", finished.ID, testWorkspace(t, s).ID}
			},
			want: []func(error) bool{
				func(err error) bool { return errors.Is(err, ErrNotFound) },
				func(err error) bool { return errors.Is(err, ErrFinished) },
				taken,
			}, wantCommits: 1,
		},
		{
			name: "the first of two asked for one workspace has it",
			arrange: func(t *testing.T, s *store) []WorkspaceID {
				ws := testWorkspace(t, s)
				return []WorkspaceID{ws.ID, ws.ID}
			},
			want: []func(error) bool{taken, held}, wantCommits: 1,
		},
		{
			name:    "when every one is refused nothing is committed",
			arrange: func(*testing.T, *store) []WorkspaceID { return []WorkspaceID{"absent", "missing"} },
			want: []func(error) bool{
				func(err error) bool { return errors.Is(err, ErrNotFound) && strings.Contains(err.Error(), "absent") },
				func(err error) bool { return errors.Is(err, ErrNotFound) && strings.Contains(err.Error(), "missing") },
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			requests := askedTogether(s, tt.arrange(t, s)...)

			// Act
			s.serveLeaseLine()

			// Assert
			for i, r := range requests {
				<-r.done
				if !tt.want[i](r.err) {
					t.Errorf("request %d answered %v", i, r.err)
				}
				stands := scalar[int](t, s, `SELECT COUNT(*) FROM leases WHERE id = ?`, r.want.ID)
				if (stands == 1) != (r.err == nil) || (r.err == nil && r.got.ID != r.want.ID) {
					t.Errorf("request %d answered (%+v, %v) and %d of its lease stand", i, r.got, r.err, stands)
				}
			}
			if got := commitsOf(log, opAcquireLease); got != tt.wantCommits {
				t.Errorf("%d transactions committed, want %d", got, tt.wantCommits)
			}
			if loggedOperation(log, opAcquireLease, "error") {
				t.Errorf("an answer was recorded at ERROR: %v", log.Records())
			}
		})
	}
}

func TestAFailedTransactionLeavesEveryLeaseAsItWas(t *testing.T) {
	tests := []struct {
		name string
		// fail makes the transaction taking BROKEN's lease fail.
		fail func(t *testing.T, s *store, broken WorkspaceID)
	}{
		{name: "at one lease's own write", fail: func(t *testing.T, s *store, broken WorkspaceID) {
			corrupt(t, s, `CREATE TRIGGER broken BEFORE INSERT ON leases WHEN NEW.workspace_id = '`+string(broken)+`' BEGIN SELECT RAISE(ABORT, 'the disk is gone'); END`)
		}},
		{name: "before it began", fail: func(t *testing.T, s *store, _ WorkspaceID) {
			if err := s.db().Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			previous, s, standing, log := twoProcesses(t)
			before, err := s.AcquireLease(context.Background(), standing.ID, HolderMerge, PolicyHold)
			if err != nil {
				t.Fatalf("AcquireLease: %v", err)
			}
			first, broken, last := testWorkspace(t, s), testWorkspace(t, s), testWorkspace(t, s)
			tt.fail(t, s, broken.ID)
			requests := askedTogether(s, first.ID, broken.ID, last.ID)

			// Act
			s.serveLeaseLine()

			// Assert
			for i, r := range requests {
				<-r.done
				if r.err == nil || r.got != (Lease{}) {
					t.Errorf("request %d answered (%+v, %v), want the failure and no lease", i, r.got, r.err)
				}
			}
			if ids := scalar[string](t, previous, `SELECT group_concat(id) FROM leases`); ids != string(before.ID) {
				t.Errorf("the leases standing are %q, want only %q", ids, before.ID)
			}
			if !loggedOperation(log, opAcquireLease, "error") {
				t.Errorf("the failure was not recorded at ERROR: %v", log.Records())
			}
		})
	}
}

// A failed acquisition leaves its lease nobody's: what stood reserved for it is
// given up.
func TestAnAcquisitionWhoseTransactionFailsOwnsNothing(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	corrupt(t, s, `CREATE TRIGGER broken BEFORE INSERT ON leases BEGIN SELECT RAISE(ABORT, 'the disk is gone'); END`)

	// Act
	_, err := s.AcquireLeaseAs(context.Background(), ws.ID, "lease", HolderRestart, PolicyHold)

	// Assert
	if err == nil || s.owns("lease") {
		t.Fatalf("AcquireLeaseAs = %v, owned = %v; want the failure and no lease owned", err, s.owns("lease"))
	}
}

func TestACallerThatGivesUpWaitingForALeaseIsGivenNone(t *testing.T) {
	tests := []struct {
		name string
		// giveUp answers the context the caller gives up under.
		giveUp func() context.Context
	}{
		{name: "before it asked", giveUp: func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx
		}},
		{name: "in line", giveUp: func() context.Context {
			ctx, cancel := context.WithCancel(context.Background())
			return observedContext{Context: ctx, seen: cancel}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			ws := testWorkspace(t, s)
			// Another caller's transaction has the line, so this one only waits.
			s.leaseLine.served = true

			// Act
			_, err := s.AcquireLeaseAs(tt.giveUp(), ws.ID, "lease", HolderRestart, PolicyHold)

			// Assert
			if !errors.Is(err, context.Canceled) || s.owns("lease") || len(s.leaseLine.waiting) != 0 {
				t.Fatalf("AcquireLeaseAs = %v, owned = %v, %d in line; want the cancellation and nothing left behind", err, s.owns("lease"), len(s.leaseLine.waiting))
			}
			if !loggedOperation(log, opAcquireLease, "info") || loggedOperation(log, opAcquireLease, "error") {
				t.Fatalf("records = %v, want the cancellation at INFO", log.Records())
			}
		})
	}
}

// A caller that gives up once a transaction has its request is told what that
// one did, or a lease would stand that nobody knows of.
func TestACallerThatGivesUpOnceItsLeaseIsBeingTakenIsToldOfIt(t *testing.T) {
	// Arrange
	s, _ := testStore(t)
	ws := testWorkspace(t, s)
	s.leaseLine.served = true
	ctx, cancel := context.WithCancel(context.Background())
	giveUp := observedContext{Context: ctx, seen: sync.OnceFunc(func() {
		s.serveLeaseLine()
		cancel()
	})}

	// Act
	lease, err := s.AcquireLeaseAs(giveUp, ws.ID, "lease", HolderRestart, PolicyHold)

	// Assert
	if err != nil || lease.ID != "lease" || !s.owns("lease") {
		t.Fatalf("AcquireLeaseAs = (%+v, %v), owned = %v; want the lease that was taken", lease, err, s.owns("lease"))
	}
}

// A transaction everybody left takes nothing, and one that asks after they left
// is not told of their leaving.
func TestOneWhoAsksAfterEverybodyLeftIsTakenByTheNextTransaction(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	left := askedTogether(s, testWorkspace(t, s).ID)[0]
	ctx, giveUp, fields, _ := s.leaseLine.begin()
	defer giveUp()
	if !s.leaseLine.leave(left) || ctx.Err() == nil {
		t.Fatalf("the last to leave did not end the transaction's wait: %v", ctx.Err())
	}
	came := askedTogether(s, testWorkspace(t, s).ID)[0]

	// Act
	s.takeLeasesInLine(ctx, fields)
	waits := len(s.leaseLine.waiting)
	s.serveLeaseLine()

	// Assert
	<-came.done
	if waits != 1 || came.err != nil {
		t.Fatalf("%d in line after the abandoned transaction, then %v; want the one that came, then its lease", waits, came.err)
	}
	if loggedOperation(log, opAcquireLease, "error") {
		t.Fatalf("a wait everybody left was recorded at ERROR: %v", log.Records())
	}
}

func TestAnAcquisitionInsideAnotherWriteIsRefused(t *testing.T) {
	// Arrange
	s, log := testStore(t)
	ws := testWorkspace(t, s)
	inside := context.WithValue(context.Background(), connKey{}, (*sql.Conn)(nil))

	// Act
	_, err := s.AcquireLeaseAs(inside, ws.ID, "lease", HolderRestart, PolicyHold)

	// Assert
	if err == nil || s.owns("lease") || !loggedOperation(log, opAcquireLease, "error") {
		t.Fatalf("AcquireLeaseAs = %v, owned = %v; want it refused at ERROR", err, s.owns("lease"))
	}
}

// Two daemons asking for the same workspaces at once never both have one.
func TestTwoDaemonsNeverBothTakeALease(t *testing.T) {
	// Arrange
	previous, current, first, _ := twoProcesses(t)
	workspaces := []WorkspaceID{first.ID}
	for range 9 {
		workspaces = append(workspaces, testWorkspace(t, previous).ID)
	}
	var mu sync.Mutex
	holders := map[WorkspaceID]int{}
	var asking sync.WaitGroup

	// Act
	for _, s := range []*store{previous, current} {
		for _, ws := range workspaces {
			asking.Add(1)
			go func() {
				defer asking.Done()
				_, err := s.AcquireLease(context.Background(), ws, HolderRestart, PolicyHold)
				var held *LeaseHeldError
				if err != nil && !errors.As(err, &held) {
					t.Errorf("AcquireLease: %v", err)
				}
				if err == nil {
					mu.Lock()
					defer mu.Unlock()
					holders[ws]++
				}
			}()
		}
	}
	asking.Wait()

	// Assert
	for _, ws := range workspaces {
		if holders[ws] != 1 {
			t.Errorf("%d daemons hold workspace %s, want one", holders[ws], ws)
		}
	}
}
