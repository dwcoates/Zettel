package wsm

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/lastdaemon/lastdaemontest"
	"zettel/daemon/internal/tempdirs/tempdirstest"
)

// besideOption is an open's look that finds LIVING running, or fails with ERR.
func besideOption(t *testing.T, living []string, err error) Option {
	t.Helper()
	return WithLastDaemon(lastdaemontest.Prover(t, "self", lastdaemontest.Locks{
		LivingFunc: func() ([]string, error) { return living, err },
	}).Look)
}

// withContractBehindAnAdditiveStep appends a contract and an additive step apart
// from it past this build's own, and answers a file from before both that holds
// the table the contract removes.
func withContractBehindAnAdditiveStep(t *testing.T) string {
	t.Helper()
	last := LayoutVersion
	withSteps(t, append(slices.Clone(migrations),
		migration{To: last + 1, Name: "look_probe_contract", Kind: MigrationContract, DDL: `DROP TABLE look_probe_retired;`},
		migration{To: last + 2, Name: "look_probe_additive", Kind: MigrationAdditive, DDL: `CREATE TABLE look_probe (id INTEGER PRIMARY KEY);`})...)
	path := fixtureAt(t, last)
	execRaw(t, path, `CREATE TABLE look_probe_retired (id INTEGER PRIMARY KEY)`)
	return path
}

// tableStands answers whether the file at PATH holds TABLE.
func tableStands(t *testing.T, path, table string) bool {
	t.Helper()
	return rawScalar[int](t, path, `SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, table) == 1
}

// AN ORDINARY OPEN RUNS A CONTRACT STEP ONLY ON THE PROOF that no other daemon
// reads what it removes, looked for after the additive steps are stamped.
func TestOpenRunsTheContractStepsOnlyOnAProof(t *testing.T) {
	tests := []struct {
		name         string
		living       []string
		err          error
		wantContract bool
	}{
		{name: "no other daemon runs", wantContract: true},
		{name: "another daemon runs", living: []string{"elder"}},
		{name: "the look failed", err: errors.New("no such permission")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := withContractBehindAnAdditiveStep(t)
			var atLook layoutStamp
			looks := 0
			prover := lastdaemontest.Prover(t, "self", lastdaemontest.Locks{LivingFunc: func() ([]string, error) {
				looks++
				atLook = rawStamp(t, path)
				return tt.living, tt.err
			}})

			// Act
			db, err := Open(context.Background(), path, WithUnsyncedWrites(), WithLastDaemon(prover.Look))

			// Assert
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { db.Close() })
			if want := (layoutStamp{Version: LayoutVersion - 2, AdditiveThrough: LayoutVersion}); looks != 1 || atLook != want {
				t.Fatalf("looked %d times, at %+v; want once, once the additive steps stood at %+v", looks, atLook, want)
			}
			if !tableStands(t, path, "look_probe") {
				t.Fatal("the additive step did not run, want it run whatever the look finds")
			}
			if removed := !tableStands(t, path, "look_probe_retired"); removed != tt.wantContract {
				t.Fatalf("the contract step ran = %v, want %v", removed, tt.wantContract)
			}
			if copies := backupsBeside(t, path); len(copies) != 1 {
				t.Fatalf("copies = %v, want the one taken before the first step", copies)
			}
		})
	}
}

// WHAT AN OPEN LEFT OWED IS APPLIED BY THE SAME HANDLE once the proof comes.
func TestTheContractStepsAnOpenLeftRunOnceTheProofComes(t *testing.T) {
	// Arrange
	path := withContractBehindAnAdditiveStep(t)
	db, err := Open(context.Background(), path, WithUnsyncedWrites(), besideOption(t, []string{"elder"}, nil))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	// Act
	err = db.ApplyContracts(context.Background(), lastdaemontest.Last(t, "self"))

	// Assert
	if want := (layoutStamp{Version: LayoutVersion, AdditiveThrough: LayoutVersion}); err != nil || rawStamp(t, path) != want || tableStands(t, path, "look_probe_retired") {
		t.Fatalf("ApplyContracts = %v, file at %+v; want the contract run and %+v", err, rawStamp(t, path), want)
	}
}

// A BREAKING STEP CANNOT WAIT, so a file that needs one opens only on the proof
// and is otherwise left exactly as found.
func TestOpenRefusesABreakingStepWithoutAProof(t *testing.T) {
	last := 0
	for _, m := range migrations {
		if m.Kind == MigrationBreaking {
			last = m.To
		}
	}
	tests := []struct {
		name   string
		option func(t *testing.T) Option
		want   string
	}{
		{name: "another daemon runs", option: func(t *testing.T) Option { return besideOption(t, []string{"elder"}, nil) }, want: "other daemons still run on it: elder"},
		{name: "the look failed", option: func(t *testing.T) Option { return besideOption(t, nil, errors.New("no such permission")) }, want: "no such permission"},
		{name: "no look was given", option: func(*testing.T) Option {
			return WithLastDaemon(func(context.Context, lastdaemon.File) lastdaemon.Found { return lastdaemon.Found{} })
		}, want: "not proven the only one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := fixtureAt(t, last-1)

			// Act
			db, err := Open(context.Background(), path, WithUnsyncedWrites(), tt.option(t))
			if err == nil {
				db.Close()
			}

			// Assert
			var refusal *LayoutError
			if !errors.As(err, &refusal) || !strings.Contains(refusal.Reason, tt.want) {
				t.Fatalf("Open = %v, want a *LayoutError saying %q", err, tt.want)
			}
			if got := rawScalar[int](t, path, `SELECT version FROM layout WHERE id = 1`); got != last-1 {
				t.Fatalf("the refused file stands at layout %d, want it left at %d", got, last-1)
			}
			if copies := backupsBeside(t, path); len(copies) != 0 {
				t.Fatalf("copies = %v, want none beside a refused file", copies)
			}
		})
	}
}

// THE ROWS OTHER DAEMONS MAY USE ARE RECONCILED ONLY ON THE PROOF.
func TestOpenLeavesTheDirectorySpellingsBesideAnotherDaemon(t *testing.T) {
	// Arrange: a file whose rows could be reconciled, and a canonicalizer that
	// says it was asked.
	path := writableStore(t)
	asked := func(calls *int) Option {
		return func(s *store) {
			canonical := s.canonicalDir
			s.canonicalDir = func(dir string) (string, error) { *calls++; return canonical(dir) }
		}
	}
	seeding, err := Open(context.Background(), path, WithUnsyncedWrites())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	testWorkspace(t, seeding.(*store))
	if err := seeding.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	for _, tt := range []struct {
		name   string
		option Option
		want   bool
	}{
		{name: "beside another daemon", option: besideOption(t, []string{"elder"}, nil)},
		{name: "as the last daemon", option: besideOption(t, nil, nil), want: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			calls := 0
			db, err := Open(context.Background(), path, WithUnsyncedWrites(), tt.option, asked(&calls))
			if err != nil {
				t.Fatalf("Open: %v", err)
			}
			t.Cleanup(func() { db.Close() })

			// Assert
			if got := calls > 0; got != tt.want {
				t.Fatalf("the rows were reconciled = %v (%d directories), want %v", got, calls, tt.want)
			}
		})
	}
}

func TestConfirmOlderRefused(t *testing.T) {
	tests := []struct {
		name      string
		version   int
		additive  any
		wantErr   string
		wantStamp layoutStamp
	}{
		{name: "every step run", version: LayoutVersion, additive: LayoutVersion, wantStamp: layoutStamp{LayoutVersion, LayoutVersion}},
		{name: "a contract owed before the last step", version: LayoutVersion - 1, additive: LayoutVersion, wantStamp: layoutStamp{LayoutVersion - 1, LayoutVersion}},
		{name: "the last step is a contract still owed", version: LayoutVersion - 1, additive: LayoutVersion - 1, wantStamp: layoutStamp{LayoutVersion - 1, LayoutVersion}},
		{name: "the last step is a contract still owed, stamped by a build from before the second number", version: LayoutVersion - 1, wantStamp: layoutStamp{LayoutVersion - 1, LayoutVersion}},
		{name: "a newer file", version: LayoutVersion + 1, additive: LayoutVersion + 1, wantErr: "a downgrade is not a migration", wantStamp: layoutStamp{LayoutVersion + 1, LayoutVersion + 1}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			markStepsContract(t, 1)
			s, _ := fileStore(t)
			execRaw(t, s.path, `UPDATE layout SET version = ?, additive_through = ?`, tt.version, tt.additive)

			// Act
			err := s.ConfirmOlderRefused(context.Background())

			// Assert
			if (tt.wantErr == "") != (err == nil) || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("ConfirmOlderRefused = %v, want an error holding %q", err, tt.wantErr)
			}
			if got := rawStamp(t, s.path); got != tt.wantStamp {
				t.Fatalf("the file stands at %+v, want %+v", got, tt.wantStamp)
			}
		})
	}
}

// TestAJoinRefusesOlderBuildsBeforeItsHandleWrites pins that a successor's
// look, taken while its handle is still read-only, finds the file stamped: the
// join's own open stamped it, though the last step is a contract still owed.
func TestAJoinRefusesOlderBuildsBeforeItsHandleWrites(t *testing.T) {
	// Arrange
	markStepsContract(t, 1)
	s, _ := fileStore(t)
	execRaw(t, s.path, `UPDATE layout SET version = ?, additive_through = ?`, LayoutVersion-1, LayoutVersion-1)

	// Act
	joined, err := OpenJoining(context.Background(), s.path, WithTemporaryGuard(tempdirstest.Guard(t)))
	if err != nil {
		t.Fatalf("OpenJoining: %v", err)
	}
	t.Cleanup(func() { joined.Close() })

	// Assert
	if err := joined.ConfirmOlderRefused(context.Background()); err != nil {
		t.Fatalf("ConfirmOlderRefused on the joining handle = %v, want it stamped already", err)
	}
	if got, want := rawStamp(t, s.path), (layoutStamp{LayoutVersion - 1, LayoutVersion}); got != want {
		t.Fatalf("the file stands at %+v, want %+v, its contract still owed", got, want)
	}
}

func TestConfirmOlderRefusedRefusesAFileOlderBuildsCanOpen(t *testing.T) {
	// Arrange: this build's last step is additive, and has not run.
	markLastStepAdditive(t)
	s, _ := fileStore(t)
	execRaw(t, s.path, `UPDATE layout SET version = ?, additive_through = ?`, LayoutVersion-1, LayoutVersion-1)

	// Act
	err := s.ConfirmOlderRefused(context.Background())

	// Assert
	if err == nil || !strings.Contains(err.Error(), "can still open it") {
		t.Fatalf("ConfirmOlderRefused = %v, want the file said open to older builds", err)
	}
	if got, want := rawStamp(t, s.path), (layoutStamp{LayoutVersion - 1, LayoutVersion - 1}); got != want {
		t.Fatalf("the file stands at %+v, want it left at %+v", got, want)
	}
}

// NO ACT ON ANOTHER DAEMON'S STATE TAKES A ZERO PROOF: each refuses it, records
// it at ERROR and changes nothing.
func TestEveryActThatNeedsAProofRefusesNone(t *testing.T) {
	lease := Lease{ID: "lease-of-another"}
	tests := []struct {
		op  string
		act func(ctx context.Context, s *store) error
	}{
		{op: "daemon.wsm.contracts", act: func(ctx context.Context, s *store) error { return s.ApplyContracts(ctx, lastdaemon.Last{}) }},
		{op: opAlone, act: func(ctx context.Context, s *store) error { return s.RecordAlone(ctx, lastdaemon.Last{}) }},
		{op: "daemon.wsm.release_foreign_lease", act: func(ctx context.Context, s *store) error {
			_, err := s.ReleaseForeignLease(ctx, lease, lastdaemon.Last{})
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.op, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			before := scalar[int64](t, s, `SELECT total_changes()`)

			// Act
			err := tt.act(context.Background(), s)

			// Assert
			if !errors.Is(err, lastdaemon.ErrUnproven) || !loggedOperation(log, tt.op, "error") {
				t.Fatalf("act = %v, records %v; want ErrUnproven, recorded at error", err, log.Records())
			}
			if after := scalar[int64](t, s, `SELECT total_changes()`); after != before || latched(s.Alone()) {
				t.Fatalf("the refused act changed %d rows, latch closed %v; want nothing changed", after-before, latched(s.Alone()))
			}
		})
	}
}

func TestReleaseForeignLeaseReleasesAnotherDaemonsLease(t *testing.T) {
	// Arrange: a lease another handle took on the same file.
	s, _ := fileStore(t)
	ws := testWorkspace(t, s)
	other, err := Open(context.Background(), s.path, WithUnsyncedWrites(), besideOption(t, []string{"self"}, nil))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	lease, err := other.AcquireLease(context.Background(), ws.ID, HolderRestart, PolicyHold)
	if err != nil {
		t.Fatalf("AcquireLease: %v", err)
	}
	other.HandOffLease(lease.ID)
	if err := other.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Act
	released, releaseErr := s.ReleaseForeignLease(context.Background(), lease, lastdaemontest.Last(t, "self"))
	_, held, err := s.Lease(context.Background(), ws.ID)

	// Assert
	if !released || releaseErr != nil || err != nil || held {
		t.Fatalf("ReleaseForeignLease = %v, %v, then held %v, %v; want the lease gone", released, releaseErr, held, err)
	}
}

// A DAEMON THAT SERVES WHILE IT READS THE LEASES can have taken, or let go, one
// it read as foreign: neither is released, and neither is a failure.
func TestReleaseForeignLeaseLeavesWhatNoOtherDaemonLeft(t *testing.T) {
	tests := []struct {
		name string
		// arrange answers the lease asked about, and whether it stands after.
		arrange func(t *testing.T, s *store, ws WorkspaceID) Lease
		stands  bool
		because string
	}{
		{name: "one this daemon took", arrange: func(t *testing.T, s *store, ws WorkspaceID) Lease {
			lease, err := s.AcquireLease(context.Background(), ws, HolderDrain, PolicyHold)
			if err != nil {
				t.Fatalf("AcquireLease: %v", err)
			}
			return lease
		}, stands: true, because: "this daemon took it"},
		{name: "one already gone", arrange: func(_ *testing.T, _ *store, ws WorkspaceID) Lease {
			return Lease{ID: "gone", Workspace: ws, Holder: HolderDrain, Policy: PolicyHold}
		}, because: "it was already released"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := testStore(t)
			ws := testWorkspace(t, s)
			lease := tt.arrange(t, s, ws.ID)

			// Act
			released, err := s.ReleaseForeignLease(context.Background(), lease, lastdaemontest.Last(t, "self"))

			// Assert
			if released || err != nil {
				t.Fatalf("ReleaseForeignLease = %v, %v; want nothing released and no failure", released, err)
			}
			if _, held, err := s.Lease(context.Background(), ws.ID); err != nil || held != tt.stands {
				t.Fatalf("Lease stands = %v, %v; want %v", held, err, tt.stands)
			}
			rec, found := dlog.FindRecord(log.Records(), dlog.RecordQuery{Operation: "daemon.wsm.release_foreign_lease", Level: dlog.LevelDebug,
				Message: "the lease is not one another daemon left standing; nothing was released"})
			if !found || rec.Context["because"] != tt.because {
				t.Fatalf("record = %+v (%v), want why: %q", rec, found, tt.because)
			}
		})
	}
}

func TestUnprovenReason(t *testing.T) {
	look := func(living []string, err error) lastdaemon.Found {
		return lastdaemontest.Prover(t, "self", lastdaemontest.Locks{LivingFunc: func() ([]string, error) { return living, err }}).
			Look(context.Background(), lastdaemontest.StampedFile{})
	}
	tests := []struct {
		name  string
		found lastdaemon.Found
		want  string
	}{
		{name: "a failed look says why, even with a daemon known to run", found: look([]string{"a"}, errors.New("refused")), want: "could not be read: lastdaemon: read which other daemons run: refused"},
		{name: "daemons that run are named", found: look([]string{"b", "a"}, nil), want: "still run on it: a, b"},
		{name: "no look at all", want: "not proven the only one"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := unprovenReason("step 9 breaks", tt.found)

			// Assert
			if !strings.HasPrefix(got, "step 9 breaks, ") || !strings.Contains(got, tt.want) {
				t.Fatalf("unprovenReason = %q, want it to hold %q", got, tt.want)
			}
		})
	}
}
