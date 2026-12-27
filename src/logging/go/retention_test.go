package logging

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"syscall"
	"testing"
	"time"
)

var retentionNow = time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)

// expired and fresh are last-write instants either side of the retention.
var (
	expired = retentionNow.Add(-DefaultRetention - time.Hour)
	fresh   = retentionNow.Add(-time.Hour)
)

func TestOpenRotatingHoldsASharedLockOnTheCurrentFile(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "svc.log")

	// Act.
	openForTest(t, path, 1<<20, 5)

	// Assert.
	if got := lockOutcomeOf(t, path); got != lockHeld {
		t.Fatalf("lock outcome on the open current file = %v, want it held", got)
	}
}

func TestARollLocksTheFreshCurrentFileAndReleasesTheRetiredOne(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 1<<20, 5)
	mustWrite(t, w, "old\n")

	// Act.
	if err := w.Roll(); err != nil {
		t.Fatalf("Roll: %v", err)
	}

	// Assert.
	if got := lockOutcomeOf(t, path); got != lockHeld {
		t.Errorf("lock outcome on the fresh current file = %v, want it held", got)
	}
	if got := lockOutcomeOf(t, path+".1"); got != lockTaken {
		t.Errorf("lock outcome on the retired generation = %v, want it free", got)
	}
}

func TestFileAt(t *testing.T) {
	cases := []struct {
		name       string
		change     func(t *testing.T, path string)
		wantSame   bool
		wantAbsent bool
	}{
		{name: "the path still names the open file", change: func(*testing.T, string) {}, wantSame: true},
		{name: "the path was removed", change: func(t *testing.T, path string) { mustRemove(t, path) }, wantAbsent: true},
		{name: "the path names a newer file", change: func(t *testing.T, path string) {
			mustRemove(t, path)
			writeAged(t, path, "new\n", fresh)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "svc.log")
			writeAged(t, path, "x\n", fresh)
			f, err := os.Open(path)
			if err != nil {
				t.Fatalf("open: %v", err)
			}
			t.Cleanup(func() { _ = f.Close() })
			tc.change(t, path)

			// Act.
			same, absent, err := FileAt(path, f)

			// Assert.
			if err != nil || same != tc.wantSame || absent != tc.wantAbsent {
				t.Fatalf("FileAt = (%v, %v, %v), want same=%v absent=%v", same, absent, err, tc.wantSame, tc.wantAbsent)
			}
		})
	}
}

func TestRenameIfPresentAnswersAnAbsentSourceAsNothingToMove(t *testing.T) {
	// Arrange.
	dir := t.TempDir()

	// Act.
	err := systemDisk.renameIfPresent(filepath.Join(dir, "gone.log.2"), filepath.Join(dir, "gone.log.3"))

	// Assert.
	if err != nil {
		t.Fatalf("renameIfPresent of an absent generation = %v, want nil", err)
	}
}

func TestCurrentExpired(t *testing.T) {
	cases := []struct {
		name string
		body string
		at   time.Time
		want bool
	}{
		{name: "a written file past the retention is expired", body: "x\n", at: expired, want: true},
		{name: "a written file inside the retention is not", body: "x\n", at: fresh, want: false},
		{name: "an empty file is never expired", body: "", at: expired, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			path := filepath.Join(t.TempDir(), "svc.log")
			writeAged(t, path, tc.body, tc.at)
			w := openForTest(t, path, 1<<20, 5)

			// Act.
			got, err := w.CurrentExpired(retentionNow)

			// Assert.
			if err != nil || got != tc.want {
				t.Fatalf("CurrentExpired = (%v, %v), want %v", got, err, tc.want)
			}
		})
	}
}

func TestExpiryOfAClosedWriterIsRefused(t *testing.T) {
	cases := []struct {
		name string
		act  func(w *RotatingFile) error
	}{
		{name: "CurrentExpired", act: func(w *RotatingFile) error { _, err := w.CurrentExpired(retentionNow); return err }},
		{name: "ExpireGenerations", act: func(w *RotatingFile) error { _, err := w.ExpireGenerations(retentionNow); return err }},
		{name: "Expire", act: func(w *RotatingFile) error { _, err := w.Expire(retentionNow); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			w := openForTest(t, filepath.Join(t.TempDir(), "svc.log"), 1<<20, 5)
			if err := w.Close(); err != nil {
				t.Fatalf("Close: %v", err)
			}

			// Act.
			err := tc.act(w)

			// Assert.
			if err == nil {
				t.Fatalf("%s on a closed writer succeeded, want it refused", tc.name)
			}
		})
	}
}

func TestExpireGenerationsRemovesOnlyTheGenerationsPastTheRetention(t *testing.T) {
	// Arrange: .1 is fresh, .2 and .3 are past the retention.
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 1<<20, 5)
	writeAged(t, path+".1", "one\n", fresh)
	writeAged(t, path+".2", "two\n", expired)
	writeAged(t, path+".3", "three\n", expired)

	// Act.
	removed, err := w.ExpireGenerations(retentionNow)

	// Assert.
	if err != nil || !reflect.DeepEqual(removed, []string{path + ".2", path + ".3"}) {
		t.Fatalf("ExpireGenerations = (%v, %v), want .2 and .3 removed", removed, err)
	}
	if got := readFile(t, path+".1"); got != "one\n" {
		t.Errorf("generation .1 holds %q, want it kept", got)
	}
	if _, err := os.Lstat(ReplacementPath(path)); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of the replacement = %v, want none left behind", err)
	}
}

// TestAnotherProcessesRollNeverCostsAYoungerGeneration has a second writer of the
// log roll it while the first ages its generations: slot 1 is young and slot 2
// expired, so a roll puts the young one in slot 2.
func TestAnotherProcessesRollNeverCostsAYoungerGeneration(t *testing.T) {
	tests := []struct {
		name string
		// placed answers the faults that run roll at the case's moment.
		placed      func(path string, roll func()) *faults
		wantRolled  RollOutcome
		wantRemoved string
	}{
		{"between the look and the lock", func(path string, roll func()) *faults {
			return &faults{open: func(at string) error {
				if at == ReplacementPath(path) {
					roll()
				}
				return nil
			}}
		}, RollMade, ".3"},
		{"between the look and the removal", func(path string, roll func()) *faults {
			return &faults{remove: func(at string) error {
				if at == path+".2" {
					roll()
				}
				return nil
			}}
		}, RollStayed, ".2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "svc.log")
			first, second := openForTest(t, path, 1<<20, 5), openForTest(t, path, 1<<20, 5)
			mustWrite(t, second, "current\n")
			writeAged(t, path+".1", "young\n", fresh)
			writeAged(t, path+".2", "old\n", expired)
			rolls := 0
			var rolled RollOutcome
			first.disk = tt.placed(path, func() {
				rolls++
				var err error
				if rolled, err = second.TryRoll(); err != nil {
					t.Error(err)
				}
			}).disk()

			// Act
			removed, err := first.ExpireGenerations(retentionNow)

			// Assert
			if rolls != 1 || rolled != tt.wantRolled {
				t.Fatalf("the second writer rolled %d times with outcome %v, want once and %v", rolls, rolled, tt.wantRolled)
			}
			if err != nil || !reflect.DeepEqual(removed, []string{path + tt.wantRemoved}) {
				t.Errorf("ExpireGenerations = (%v, %v), want %s removed", removed, err, tt.wantRemoved)
			}
			files := family(t, path)
			if holds(files, "young") != 1 || holds(files, "current") != 1 || holds(files, "old") != 0 {
				t.Errorf("the family is %v, want the old generation alone gone", files)
			}
			if tt.wantRolled == RollStayed {
				if got := onlyReport(t, second); got.Step != StepOpen || !got.Elsewhere {
					t.Errorf("the second writer reported %+v, want its roll left to the first", got)
				}
			}
		})
	}
}

func TestAgeingUnderALockHeldElsewhere(t *testing.T) {
	tests := []struct {
		name       string
		generation time.Time
		wantReport bool
	}{
		{"with a generation to remove", expired, true},
		{"with none to remove", fresh, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "svc.log")
			w := openForTest(t, path, 1<<20, 5)
			writeAged(t, path+".1", "one\n", tt.generation)
			holdExclusive(t, ReplacementPath(path))

			// Act
			removed, err := w.ExpireGenerations(retentionNow)

			// Assert
			if err != nil || len(removed) != 0 || readFile(t, path+".1") != "one\n" {
				t.Errorf("ExpireGenerations = (%v, %v), want nothing removed and no failure", removed, err)
			}
			if !tt.wantReport {
				if reports := w.TakeRollReports(); len(reports) != 0 {
					t.Errorf("reports = %v, want none", reports)
				}
				return
			}
			if got := onlyReport(t, w); got.Step != StepAge || !got.Elsewhere || got.Rolled || got.Path != path {
				t.Errorf("reported %+v, want the ageing left to the other process", got)
			}
			if w.RollsBefore(1 << 20) {
				t.Error("the ageing left elsewhere changed when the log rolls")
			}
		})
	}
}

func TestAgeingLeavesAnExpiredGenerationSomebodyStillWrites(t *testing.T) {
	tests := []struct {
		name string
		// ager answers which writer ages: the one that rolled, or the one that
		// still writes what is slot 1 now.
		ager func(rolled, behind *RotatingFile) *RotatingFile
	}{
		{"another process that has yet to join", func(rolled, _ *RotatingFile) *RotatingFile { return rolled }},
		{"the ageing process itself", func(_, behind *RotatingFile) *RotatingFile { return behind }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: both held the log until one of them rolled it, long after its
			// last write. Slot 3 is past the retention and nobody's.
			path := filepath.Join(t.TempDir(), "svc.log")
			rolled, behind := openForTest(t, path, 1<<20, 5), openForTest(t, path, 1<<20, 5)
			mustWrite(t, behind, "quiet\n")
			if err := rolled.Roll(); err != nil {
				t.Fatal(err)
			}
			writeAged(t, path+".1", "quiet\n", expired)
			writeAged(t, path+".3", "old\n", expired)
			ager := tt.ager(rolled, behind)

			// Act
			removed, err := ager.ExpireGenerations(retentionNow)
			report := onlyReport(t, ager)
			mustWrite(t, behind, "late\n")

			// Assert
			if err != nil || !reflect.DeepEqual(removed, []string{path + ".3"}) {
				t.Errorf("ExpireGenerations = (%v, %v), want .3 alone removed", removed, err)
			}
			if report.Step != StepAge || !report.Elsewhere {
				t.Errorf("reported %+v, want the held generation left", report)
			}
			if got := readFile(t, path+".1"); got != "quiet\nlate\n" {
				t.Errorf("generation .1 holds %q, want the record written after the ageing in it", got)
			}
		})
	}
}

func TestAgeingRemovesAGenerationOnceItsWriterLetsGo(t *testing.T) {
	// Arrange
	path := filepath.Join(t.TempDir(), "svc.log")
	w, behind := openForTest(t, path, 1<<20, 5), openForTest(t, path, 1<<20, 5)
	mustWrite(t, behind, "quiet\n")
	if err := w.Roll(); err != nil {
		t.Fatal(err)
	}
	writeAged(t, path+".1", "quiet\n", expired)
	if err := behind.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	removed, err := w.ExpireGenerations(retentionNow)

	// Assert
	if err != nil || !reflect.DeepEqual(removed, []string{path + ".1"}) {
		t.Fatalf("ExpireGenerations = (%v, %v), want .1 removed", removed, err)
	}
	if reports := w.TakeRollReports(); len(reports) != 0 {
		t.Errorf("reports = %v, want none", reports)
	}
}

func TestAgeingThatCannotFinish(t *testing.T) {
	tests := []struct {
		name        string
		faults      func() *faults
		wantErr     error
		wantRemoved []string
	}{
		{"the replacement cannot be opened", func() *faults { return failingAt(StepOpen, errShort) }, errShort, nil},
		{"a generation cannot be removed", func() *faults {
			return &faults{remove: failsFor(errShort, "svc.log.1")}
		}, errShort, []string{".2"}},
		{"a generation is gone by then", func() *faults {
			return &faults{remove: failsFor(fs.ErrNotExist, "svc.log.1")}
		}, nil, []string{".1", ".2"}},
		{"the replacement cannot be removed", func() *faults {
			return &faults{remove: failsFor(errShort, "svc.log.next")}
		}, errShort, []string{".1", ".2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			path := filepath.Join(t.TempDir(), "svc.log")
			w := openForTest(t, path, 1<<20, 5)
			writeAged(t, path+".1", "one\n", expired)
			writeAged(t, path+".2", "two\n", expired)
			w.disk = tt.faults().disk()

			// Act
			removed, err := w.ExpireGenerations(retentionNow)

			// Assert
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("err = %v, want %v", err, tt.wantErr)
			}
			var want []string
			for _, slot := range tt.wantRemoved {
				want = append(want, path+slot)
			}
			if !reflect.DeepEqual(removed, want) {
				t.Errorf("removed %v, want %v", removed, want)
			}
			if reports := w.TakeRollReports(); len(reports) != 0 {
				t.Errorf("reports = %v, want the failure answered and not kept", reports)
			}
		})
	}
}

func TestExpireRollsAnExpiredCurrentFileAndRemovesIt(t *testing.T) {
	// Arrange: a current file whose last write is past the retention.
	path := filepath.Join(t.TempDir(), "svc.log")
	writeAged(t, path, "stale\n", expired)
	w := openForTest(t, path, 1<<20, 5)

	// Act.
	result, err := w.Expire(retentionNow)

	// Assert: the stale file is gone and the next write starts a fresh one.
	if err != nil || !result.RolledCurrent || !reflect.DeepEqual(result.Removed, []string{path + ".1"}) {
		t.Fatalf("Expire = (%+v, %v), want the current rolled and its generation removed", result, err)
	}
	mustWrite(t, w, "after\n")
	if got := readFile(t, path); got != "after\n" {
		t.Errorf("the current log holds %q, want only the record written after the expiry", got)
	}
}

func TestExpireLeavesAFreshFamilyAlone(t *testing.T) {
	// Arrange.
	path := filepath.Join(t.TempDir(), "svc.log")
	writeAged(t, path, "live\n", fresh)
	writeAged(t, path+".1", "one\n", fresh)
	w := openForTest(t, path, 1<<20, 5)

	// Act.
	result, err := w.Expire(retentionNow)

	// Assert.
	if err != nil || result.RolledCurrent || len(result.Removed) != 0 {
		t.Fatalf("Expire = (%+v, %v), want nothing done", result, err)
	}
}

func TestExpireOnAgesAtOnceAndAtEveryTickUntilCancelled(t *testing.T) {
	// Arrange: a generation that expires only at the tick's later instant.
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 1<<20, 5)
	writeAged(t, path+".1", "one\n", fresh)
	ticks := make(chan time.Time)
	reports := make(chan ExpireResult)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	// Act.
	go func() {
		defer close(done)
		ExpireOn(ctx, w, ticks, func() time.Time { return retentionNow }, func(r ExpireResult, err error) {
			if err != nil {
				t.Errorf("Expire reported %v", err)
			}
			reports <- r
		})
	}()
	first := <-reports
	ticks <- retentionNow.Add(DefaultRetention)
	second := <-reports
	cancel()
	<-done

	// Assert.
	if len(first.Removed) != 0 {
		t.Errorf("the immediate expiry removed %v, want nothing yet", first.Removed)
	}
	if !reflect.DeepEqual(second.Removed, []string{path + ".1"}) {
		t.Errorf("the tick's expiry removed %v, want .1", second.Removed)
	}
}

func TestAgedPast(t *testing.T) {
	cases := []struct {
		name string
		at   time.Time
		want bool
	}{
		{"a last write past the retention", expired, true},
		{"a last write exactly at the retention", retentionNow.Add(-DefaultRetention), false},
		{"a last write inside the retention", fresh, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act / Assert.
			if got := agedPast(retentionNow, DefaultRetention).expired(tc.at); got != tc.want {
				t.Fatalf("expired(%v) = %v, want %v", tc.at, got, tc.want)
			}
		})
	}
}

func TestPruneDirectory(t *testing.T) {
	owned := func(base string) bool { return filepath.Ext(base) == ".log" }
	type file struct {
		name string
		at   time.Time
	}
	cases := []struct {
		name string
		// files are created before act, each aged to its instant.
		files []file
		// hold opens a RotatingFile on this base before act.
		hold string
		// holdShared takes a shared flock on this name before act.
		holdShared  string
		wantRemoved []string
		wantHeld    []string
		wantKept    int
	}{
		{
			name:        "an expired family nobody holds is removed whole",
			files:       []file{{"a.log", expired}, {"a.log.1", expired}, {"a.log.2", expired}},
			wantRemoved: []string{"a.log", "a.log.1", "a.log.2"},
		},
		{
			name:     "a fresh family is kept",
			files:    []file{{"a.log", fresh}, {"a.log.1", fresh}},
			wantKept: 2,
		},
		{
			name:        "only the expired files of a family nobody holds are removed",
			files:       []file{{"a.log", fresh}, {"a.log.1", expired}},
			wantRemoved: []string{"a.log.1"},
			wantKept:    1,
		},
		{
			name:     "a held family is skipped whole",
			files:    []file{{"a.log", expired}, {"a.log.1", expired}},
			hold:     "a.log",
			wantHeld: []string{"a.log"},
		},
		{
			name:        "the generations of a family with no current file are removed",
			files:       []file{{"a.log.1", expired}, {"a.log.2", expired}},
			wantRemoved: []string{"a.log.1", "a.log.2"},
		},
		{
			name:        "a generation a retiring child still holds is kept",
			files:       []file{{"a.log.1", expired}, {"a.log.2", expired}},
			holdShared:  "a.log.1",
			wantRemoved: []string{"a.log.2"},
			wantHeld:    []string{"a.log.1"},
		},
		{
			name:        "an expired replacement goes with its family",
			files:       []file{{"a.log", expired}, {"a.log.1", expired}, {"a.log.next", expired}},
			wantRemoved: []string{"a.log", "a.log.1", "a.log.next"},
		},
		{
			name:        "an expired replacement whose log is gone is removed",
			files:       []file{{"a.log.next", expired}},
			wantRemoved: []string{"a.log.next"},
		},
		{
			name:     "a fresh replacement is kept",
			files:    []file{{"a.log.next", fresh}},
			wantKept: 1,
		},
		{
			name:     "the replacement of a held family is left to its next roll",
			files:    []file{{"a.log", expired}, {"a.log.next", expired}},
			hold:     "a.log",
			wantHeld: []string{"a.log"},
		},
		{
			name:       "a replacement another process holds is left to it",
			files:      []file{{"a.log.next", expired}},
			holdShared: "a.log.next",
			wantHeld:   []string{"a.log.next"},
		},
		{
			name:  "a family owned answers false about is never touched",
			files: []file{{"a.txt", expired}, {"a.txt.1", expired}, {"a.txt.next", expired}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			for _, f := range tc.files {
				writeAged(t, filepath.Join(dir, f.name), "x\n", f.at)
			}
			if tc.hold != "" {
				w := openForTest(t, filepath.Join(dir, tc.hold), 1<<20, 5)
				// Opening touches nothing, but the age is re-applied so the
				// held family is expired by every measure.
				writeAged(t, w.Path(), "", expired)
			}
			if tc.holdShared != "" {
				holdShared(t, filepath.Join(dir, tc.holdShared))
			}

			// Act.
			report, err := PruneDirectory(dir, retentionNow, DefaultRetention, owned)

			// Assert.
			if err != nil {
				t.Fatalf("PruneDirectory: %v", err)
			}
			if got := baseNames(report.Removed); !reflect.DeepEqual(got, sorted(tc.wantRemoved)) {
				t.Errorf("Removed = %v, want %v", got, tc.wantRemoved)
			}
			if got := baseNames(report.Held); !reflect.DeepEqual(got, sorted(tc.wantHeld)) {
				t.Errorf("Held = %v, want %v", got, tc.wantHeld)
			}
			if report.Kept != tc.wantKept {
				t.Errorf("Kept = %d, want %d", report.Kept, tc.wantKept)
			}
			for _, name := range report.Removed {
				if _, err := os.Lstat(name); !os.IsNotExist(err) {
					t.Errorf("%s is reported removed but is still present", name)
				}
			}
		})
	}
}

func TestPruneGenerations(t *testing.T) {
	cases := []struct {
		name        string
		files       map[string]time.Time
		holdShared  string
		wantRemoved []string
		wantHeld    []string
		wantKept    int
	}{
		{name: "expired generations go and the current file stays, held or not",
			files: map[string]time.Time{"a.log": expired, "a.log.1": expired, "a.log.2": expired}, holdShared: "a.log",
			wantRemoved: []string{"a.log.1", "a.log.2"}},
		{name: "a fresh generation is kept",
			files: map[string]time.Time{"a.log.1": fresh, "a.log.2": expired}, wantRemoved: []string{"a.log.2"}, wantKept: 1},
		{name: "a generation a writer still holds is kept",
			files: map[string]time.Time{"a.log.1": expired}, holdShared: "a.log.1", wantHeld: []string{"a.log.1"}},
		{name: "the oldest generation is expired one slot past the last, where a failed roll left it",
			files: map[string]time.Time{"a.log.3": fresh, "a.log.4": expired}, wantRemoved: []string{"a.log.4"}, wantKept: 1},
		{name: "a slot no roll reaches is not looked at",
			files: map[string]time.Time{"a.log.5": expired}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			for name, at := range tc.files {
				writeAged(t, filepath.Join(dir, name), "x\n", at)
			}
			if tc.holdShared != "" {
				holdShared(t, filepath.Join(dir, tc.holdShared))
			}

			// Act.
			report, err := PruneGenerations(filepath.Join(dir, "a.log"), 3, retentionNow, DefaultRetention)

			// Assert.
			if err != nil {
				t.Fatalf("PruneGenerations: %v", err)
			}
			if got := baseNames(report.Removed); !reflect.DeepEqual(got, sorted(tc.wantRemoved)) {
				t.Errorf("Removed = %v, want %v", got, tc.wantRemoved)
			}
			if got := baseNames(report.Held); !reflect.DeepEqual(got, sorted(tc.wantHeld)) {
				t.Errorf("Held = %v, want %v", got, tc.wantHeld)
			}
			if report.Kept != tc.wantKept {
				t.Errorf("Kept = %d, want %d", report.Kept, tc.wantKept)
			}
		})
	}
}

func TestPruneGenerationsRefusals(t *testing.T) {
	cases := []struct {
		name      string
		current   func(dir string) string
		retention time.Duration
	}{
		{name: "a retention that is not positive", current: func(dir string) string { return filepath.Join(dir, "a.log") }},
		{name: "a generation that cannot be opened", retention: DefaultRetention,
			current: func(dir string) string { return filepath.Join(dir, "file", "a.log") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			writeAged(t, filepath.Join(dir, "file"), "x\n", fresh)

			// Act.
			_, err := PruneGenerations(tc.current(dir), 3, retentionNow, tc.retention)

			// Assert.
			if err == nil {
				t.Fatalf("PruneGenerations accepted %s", tc.name)
			}
		})
	}
}

func TestPruneDirectoryRefusals(t *testing.T) {
	cases := []struct {
		name      string
		dir       func(t *testing.T) string
		retention time.Duration
	}{
		{name: "a non-positive retention", dir: func(t *testing.T) string { return t.TempDir() }, retention: 0},
		{name: "a missing directory", dir: func(t *testing.T) string { return filepath.Join(t.TempDir(), "absent") }, retention: DefaultRetention},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			_, err := PruneDirectory(tc.dir(t), retentionNow, tc.retention, func(string) bool { return true })

			// Assert.
			if err == nil {
				t.Fatalf("PruneDirectory succeeded, want %s refused", tc.name)
			}
		})
	}
}

func TestRemoveFamilies(t *testing.T) {
	owned := func(base string) bool { return filepath.Ext(base) == ".log" }
	type file struct {
		name string
		body string
		at   time.Time
	}
	cases := []struct {
		name string
		// files are created before act, each aged to its instant.
		files []file
		// hold opens a RotatingFile on this base before act.
		hold        string
		judgeOnly   bool
		wantRemoved []string
		wantHeld    []string
		// wantPresent are the files still on disk after act.
		wantPresent []string
	}{
		{
			name:        "an unheld family goes whole whatever its age",
			files:       []file{{"a.log", "fresh\n", fresh}, {"a.log.1", "old\n", expired}},
			wantRemoved: []string{"a.log", "a.log.1"},
		},
		{
			name:        "a held family is skipped whole",
			files:       []file{{"a.log", "x\n", fresh}, {"a.log.1", "x\n", fresh}},
			hold:        "a.log",
			wantHeld:    []string{"a.log"},
			wantPresent: []string{"a.log", "a.log.1"},
		},
		{
			name:        "a replacement goes with its family",
			files:       []file{{"a.log", "x\n", fresh}, {"a.log.next", "", fresh}},
			wantRemoved: []string{"a.log", "a.log.next"},
		},
		{
			name:        "a family owned answers false about is never touched",
			files:       []file{{"a.txt", "x\n", fresh}},
			wantPresent: []string{"a.txt"},
		},
		{
			name:        "judging only reports the family and removes nothing",
			files:       []file{{"a.log", "x\n", fresh}, {"a.log.1", "x\n", fresh}},
			judgeOnly:   true,
			wantRemoved: []string{"a.log", "a.log.1"},
			wantPresent: []string{"a.log", "a.log.1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			dir := t.TempDir()
			sizes := map[string]int64{}
			for _, f := range tc.files {
				writeAged(t, filepath.Join(dir, f.name), f.body, f.at)
				sizes[filepath.Join(dir, f.name)] = int64(len(f.body))
			}
			if tc.hold != "" {
				openForTest(t, filepath.Join(dir, tc.hold), 1<<20, 5)
			}

			// Act.
			report, err := RemoveFamilies(dir, owned, tc.judgeOnly)

			// Assert.
			if err != nil {
				t.Fatalf("RemoveFamilies: %v", err)
			}
			if got := baseNames(report.Removed); !reflect.DeepEqual(got, sorted(tc.wantRemoved)) {
				t.Errorf("Removed = %v, want %v", got, tc.wantRemoved)
			}
			if got := baseNames(report.Held); !reflect.DeepEqual(got, sorted(tc.wantHeld)) {
				t.Errorf("Held = %v, want %v", got, tc.wantHeld)
			}
			for _, path := range report.Removed {
				if report.Sizes[path] != sizes[path] {
					t.Errorf("Sizes[%s] = %d, want %d", path, report.Sizes[path], sizes[path])
				}
			}
			var present []string
			for _, f := range tc.files {
				if _, err := os.Lstat(filepath.Join(dir, f.name)); err == nil {
					present = append(present, f.name)
				}
			}
			if !reflect.DeepEqual(sorted(present), sorted(tc.wantPresent)) {
				t.Errorf("still present = %v, want %v", present, tc.wantPresent)
			}
		})
	}
}

// TestAFileThatIsAlsoItsOwnFirstGeneration is about what a roll cut off before its
// last rename leaves: slot 1 and the path as two names of one file.
func TestAFileThatIsAlsoItsOwnFirstGeneration(t *testing.T) {
	owned := func(base string) bool { return base == "a.log" }
	tests := []struct {
		name        string
		at          time.Time
		hold        bool
		prune       func(dir string) (PruneReport, error)
		wantRemoved []string
		wantHeld    []string
		wantKept    int
		wantPresent []string
	}{
		{"a discard removes both names", fresh, false,
			func(dir string) (PruneReport, error) { return RemoveFamilies(dir, owned, false) },
			[]string{"a.log", "a.log.1", "a.log.2"}, nil, 0, nil},
		{"judging names both and removes neither", fresh, false,
			func(dir string) (PruneReport, error) { return RemoveFamilies(dir, owned, true) },
			[]string{"a.log", "a.log.1", "a.log.2"}, nil, 0, []string{"a.log", "a.log.1", "a.log.2"}},
		{"the retention removes both", expired, false,
			func(dir string) (PruneReport, error) {
				return PruneDirectory(dir, retentionNow, DefaultRetention, owned)
			},
			[]string{"a.log", "a.log.1", "a.log.2"}, nil, 0, nil},
		{"the retention keeps both while the file is young", fresh, false,
			func(dir string) (PruneReport, error) {
				return PruneDirectory(dir, retentionNow, DefaultRetention, owned)
			},
			nil, nil, 3, []string{"a.log", "a.log.1", "a.log.2"}},
		{"a writer holds them", fresh, true,
			func(dir string) (PruneReport, error) { return RemoveFamilies(dir, owned, false) },
			nil, []string{"a.log"}, 0, []string{"a.log", "a.log.1", "a.log.2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			current := filepath.Join(dir, "a.log")
			writeAged(t, current, "four\n", tt.at)
			writeAged(t, current+".2", "older\n", tt.at)
			if err := os.Link(current, current+".1"); err != nil {
				t.Fatal(err)
			}
			if tt.hold {
				openForTest(t, current, 1<<20, 5)
			}

			// Act
			report, err := tt.prune(dir)

			// Assert
			if err != nil || report.Kept != tt.wantKept {
				t.Errorf("err = %v and %d kept, want none and %d", err, report.Kept, tt.wantKept)
			}
			if got := baseNames(report.Removed); !reflect.DeepEqual(got, sorted(tt.wantRemoved)) {
				t.Errorf("Removed = %v, want %v", got, tt.wantRemoved)
			}
			if got := baseNames(report.Held); !reflect.DeepEqual(got, sorted(tt.wantHeld)) {
				t.Errorf("Held = %v, want %v", got, tt.wantHeld)
			}
			var freed int64
			for _, size := range report.Sizes {
				freed += size
			}
			if want := int64(len("four\n") + len("older\n")); tt.wantRemoved != nil && freed != want {
				t.Errorf("the sizes add up to %d, want the %d bytes of the two files", freed, want)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var present []string
			for _, e := range entries {
				present = append(present, e.Name())
			}
			if !reflect.DeepEqual(sorted(present), sorted(tt.wantPresent)) {
				t.Errorf("still present = %v, want %v", present, tt.wantPresent)
			}
		})
	}
}

// TestAPathThatChangesBeforeItsLockIsNotRemoved has a pruner's file change its name
// once the pruner has opened it and before it locks it, so that the lock is free
// and the file expired, and the path is no longer that file's.
func TestAPathThatChangesBeforeItsLockIsNotRemoved(t *testing.T) {
	tests := []struct {
		name string
		// base is the expired file pruned, and change what happens to its path.
		base        string
		change      func(t *testing.T, path string)
		wantHeld    []string
		wantPresent []string
	}{
		{"its holder rolls the log and lets go of the file", "a.log", func(t *testing.T, path string) {
			w := openForTest(t, path, 1<<20, 5)
			if err := w.Roll(); err != nil {
				t.Fatal(err)
			}
		}, []string{"a.log"}, []string{"a.log", "a.log.1"}},
		{"the log is removed", "a.log", mustRemove, nil, nil},
		{"another file takes a generation's place", "a.log.1", func(t *testing.T, path string) {
			mustRemove(t, path)
			writeAged(t, path, "young\n", fresh)
		}, []string{"a.log.1"}, []string{"a.log.1"}},
		{"a generation is removed", "a.log.1", mustRemove, nil, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, tt.base)
			writeAged(t, path, "x\n", expired)
			rule := agedPast(retentionNow, DefaultRetention)
			rule.open = func(name string, flag int, perm os.FileMode) (*os.File, error) {
				f, err := os.OpenFile(name, flag, perm)
				tt.change(t, path)
				return f, err
			}

			// Act
			report, err := pruneFamilies(dir, func(base string) bool { return base == "a.log" }, rule)

			// Assert
			if err != nil || len(report.Removed) != 0 {
				t.Errorf("Removed = %v, %v; want nothing removed", report.Removed, err)
			}
			if got := baseNames(report.Held); !reflect.DeepEqual(got, sorted(tt.wantHeld)) {
				t.Errorf("Held = %v, want %v", got, tt.wantHeld)
			}
			entries, err := os.ReadDir(dir)
			if err != nil {
				t.Fatal(err)
			}
			var present []string
			for _, e := range entries {
				present = append(present, e.Name())
			}
			if !reflect.DeepEqual(sorted(present), sorted(tt.wantPresent)) {
				t.Errorf("still present = %v, want %v", present, tt.wantPresent)
			}
		})
	}
}

func TestRemoveFamiliesRefusesAMissingDirectory(t *testing.T) {
	// Act.
	_, err := RemoveFamilies(filepath.Join(t.TempDir(), "absent"), func(string) bool { return true }, false)

	// Assert.
	if err == nil {
		t.Fatal("RemoveFamilies succeeded, want a missing directory refused")
	}
}

func TestAWriterOpeningAPrunedPathWritesTheFileThePathNames(t *testing.T) {
	// Arrange: an expired family nobody holds is pruned away.
	dir := t.TempDir()
	path := filepath.Join(dir, "a.log")
	writeAged(t, path, "stale\n", expired)
	if _, err := PruneDirectory(dir, retentionNow, DefaultRetention, func(string) bool { return true }); err != nil {
		t.Fatalf("PruneDirectory: %v", err)
	}

	// Act.
	w := openForTest(t, path, 1<<20, 5)
	mustWrite(t, w, "fresh\n")

	// Assert.
	if got := readFile(t, path); got != "fresh\n" {
		t.Fatalf("the path holds %q, want the record written after the prune", got)
	}
}

func TestSplitGeneration(t *testing.T) {
	cases := []struct {
		name     string
		wantBase string
		wantGen  int
	}{
		{"svc.log", "svc.log", 0},
		{"svc.log.1", "svc.log", 1},
		{"svc.log.12", "svc.log", 12},
		{"svc.log.0", "svc.log.0", 0},
		{"svc.log.01", "svc.log.01", 0},
		{"svc.log.-1", "svc.log.-1", 0},
		{"svc.log.", "svc.log.", 0},
		{".5", ".5", 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			base, gen := splitGeneration(tc.name)

			// Assert.
			if base != tc.wantBase || gen != tc.wantGen {
				t.Fatalf("splitGeneration(%q) = (%q, %d), want (%q, %d)", tc.name, base, gen, tc.wantBase, tc.wantGen)
			}
		})
	}
}

func writeAged(t *testing.T, path, body string, at time.Time) {
	t.Helper()
	if body != "" {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatalf("writing %q: %v", path, err)
		}
	} else if _, err := os.Lstat(path); os.IsNotExist(err) {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatalf("creating %q: %v", path, err)
		}
	}
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatalf("aging %q: %v", path, err)
	}
}

func mustRemove(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatalf("removing %q: %v", path, err)
	}
}

func holdShared(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("opening %q: %v", path, err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatalf("locking %q: %v", path, err)
	}
}

// holdExclusive creates path and holds the lock another process at work on it has.
func holdExclusive(t *testing.T, path string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
}

func lockOutcomeOf(t *testing.T, path string) lockOutcome {
	t.Helper()
	f, outcome, err := lockExclusive(os.OpenFile, path)
	if err != nil {
		t.Fatalf("lockExclusive(%q): %v", path, err)
	}
	if f != nil {
		if err := f.Close(); err != nil {
			t.Fatalf("closing %q: %v", path, err)
		}
	}
	return outcome
}

func baseNames(paths []string) []string {
	names := make([]string, 0, len(paths))
	for _, p := range paths {
		names = append(names, filepath.Base(p))
	}
	return sorted(names)
}

func sorted(names []string) []string {
	out := append([]string{}, names...)
	sort.Strings(out)
	if len(out) == 0 {
		return []string{}
	}
	return out
}

func TestStartExpiringAgesAtOnceAndStopsWhenAsked(t *testing.T) {
	// Arrange: a generation already past the retention.
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 1<<20, 5)
	writeAged(t, path+".1", "old\n", time.Now().Add(-DefaultRetention-time.Hour))
	reports := make(chan ExpireResult, 1)

	// Act.
	stop := StartExpiring(w, func(r ExpireResult, err error) {
		if err != nil {
			t.Errorf("Expire reported %v", err)
		}
		reports <- r
	})
	first := <-reports
	stop()

	// Assert.
	if !reflect.DeepEqual(first.Removed, []string{path + ".1"}) {
		t.Fatalf("the immediate expiry removed %v, want .1", first.Removed)
	}
}

func TestExpireResultChanged(t *testing.T) {
	cases := []struct {
		name   string
		result ExpireResult
		want   bool
	}{
		{name: "nothing aged", result: ExpireResult{}, want: false},
		{name: "the current rolled", result: ExpireResult{RolledCurrent: true}, want: true},
		{name: "a generation removed", result: ExpireResult{Removed: []string{"svc.log.1"}}, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act / Assert.
			if got := tc.result.Changed(); got != tc.want {
				t.Fatalf("Changed() = %v, want %v", got, tc.want)
			}
		})
	}
}
