package logging

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

// faults is a disk whose calls fail where a test says. Each hook is asked before
// its call is made.
type faults struct {
	open   func(path string) error
	link   func(from, to string) error
	rename func(from, to string) error
	remove func(path string) error
}

func (f *faults) disk() rollDisk {
	return rollDisk{
		open: func(path string, flag int, perm os.FileMode) (*os.File, error) {
			if f.open != nil {
				if err := f.open(path); err != nil {
					return nil, err
				}
			}
			return os.OpenFile(path, flag, perm)
		},
		link: func(from, to string) error {
			if f.link != nil {
				if err := f.link(from, to); err != nil {
					return err
				}
			}
			return os.Link(from, to)
		},
		rename: func(from, to string) error {
			if f.rename != nil {
				if err := f.rename(from, to); err != nil {
					return err
				}
			}
			return os.Rename(from, to)
		},
		remove: func(path string) error {
			if f.remove != nil {
				if err := f.remove(path); err != nil {
					return err
				}
			}
			return os.Remove(path)
		},
	}
}

// before has STEP run before every call of the disk, those f fails included.
func (f *faults) before(step func()) rollDisk {
	disk := f.disk()
	return rollDisk{
		open: func(path string, flag int, perm os.FileMode) (*os.File, error) {
			step()
			return disk.open(path, flag, perm)
		},
		link:   func(from, to string) error { step(); return disk.link(from, to) },
		rename: func(from, to string) error { step(); return disk.rename(from, to) },
		remove: func(path string) error { step(); return disk.remove(path) },
	}
}

var errShort = &os.PathError{Op: "open", Path: "x", Err: syscall.EMFILE}

// failsFor answers CAUSE for the files of these base names.
func failsFor(cause error, bases ...string) func(path string) error {
	return func(path string) error {
		for _, base := range bases {
			if filepath.Base(path) == base {
				return cause
			}
		}
		return nil
	}
}

// failsOnceFor is failsFor for the first call alone that names one of them.
func failsOnceFor(cause error, bases ...string) func(path string) error {
	fails, failed := failsFor(cause, bases...), false
	return func(path string) error {
		if failed {
			return nil
		}
		err := fails(path)
		failed = err != nil
		return err
	}
}

// from has FAIL judge a rename by what it moves.
func from(fail func(path string) error) func(from, to string) error {
	return func(from, _ string) error { return fail(from) }
}

// failingAt answers the faults that stop a roll at STEP with CAUSE.
func failingAt(step string, cause error) *faults {
	switch step {
	case StepOpen:
		return &faults{open: func(string) error { return cause }}
	case StepRetire:
		return &faults{link: func(string, string) error { return cause }}
	case StepInstall:
		return &faults{rename: func(from, _ string) error {
			if IsReplacement(from) {
				return cause
			}
			return nil
		}}
	}
	panic("no faults for a roll stopped at " + step)
}

// failingRolls are the ways a roll of a full three-generation svc.log can stop
// before its fresh file is in place.
var failingRolls = []struct {
	name     string
	faults   faults
	wantStep string
}{
	{"the replacement cannot be opened", *failingAt(StepOpen, errShort), StepOpen},
	{"the oldest generation cannot be moved", faults{rename: from(failsFor(errShort, "svc.log.3"))}, StepShift},
	{"a middle generation cannot be moved", faults{rename: from(failsFor(errShort, "svc.log.2"))}, StepShift},
	{"the newest generation cannot be moved", faults{rename: from(failsFor(errShort, "svc.log.1"))}, StepShift},
	{"the current file cannot get its second name", *failingAt(StepRetire, errShort), StepRetire},
	{"the replacement cannot take the path", *failingAt(StepInstall, errShort), StepInstall},
	{"nor can the current file's second name be taken back", faults{
		rename: from(failsFor(errShort, "svc.log.next")), remove: failsFor(errShort, "svc.log.1"),
	}, StepInstall},
}

// fullFamily opens a log of cap 32 that holds "current\n" and has its three
// generations, each holding its own number, on a disk that fails as f says.
func fullFamily(t *testing.T, f *faults) (*RotatingFile, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "svc.log")
	for _, n := range []string{"1", "2", "3"} {
		if err := os.WriteFile(path+"."+n, []byte("gen"+n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	w := openForTest(t, path, 32, 3)
	w.disk = f.disk()
	mustWrite(t, w, "current\n")
	return w, path
}

// family answers what each file of the log's directory holds, by its first base
// name.
func family(t *testing.T, path string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	var seen []os.FileInfo
	for _, e := range entries {
		name := filepath.Join(filepath.Dir(path), e.Name())
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		again := false
		for _, s := range seen {
			again = again || os.SameFile(s, info)
		}
		if again {
			continue
		}
		seen = append(seen, info)
		got[e.Name()] = readFile(t, name)
	}
	return got
}

// holds answers how many times the family's files hold text.
func holds(files map[string]string, text string) int {
	n := 0
	for _, body := range files {
		n += strings.Count(body, text)
	}
	return n
}

// onlyReport answers the one report w keeps.
func onlyReport(t *testing.T, w *RotatingFile) RollReport {
	t.Helper()
	reports := w.TakeRollReports()
	if len(reports) != 1 {
		t.Fatalf("reports = %v, want one", reports)
	}
	return reports[0]
}

func TestARecordIsWrittenThoughItsRollFails(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path := fullFamily(t, f)
			*f = tt.faults
			record := strings.Repeat("x", 30) + "\n"

			// Act
			n, err := w.Write([]byte(record))

			// Assert
			if n != len(record) || err != nil {
				t.Fatalf("Write = %d, %v; want the record taken", n, err)
			}
			if got := readFile(t, path); got != "current\n"+record {
				t.Errorf("the path reads %q, want both records", got)
			}
			files := family(t, path)
			for _, gen := range []string{"gen1", "gen2", "gen3"} {
				if holds(files, gen) != 1 {
					t.Errorf("%s is lost: %v", gen, files)
				}
			}
			if _, left := files["svc.log.next"]; left {
				t.Error("the unused replacement was left behind")
			}
			got := onlyReport(t, w)
			if got.Step != tt.wantStep || got.Path != path || got.Size != 8 || got.Cap != 32 || got.Rolled || got.Elsewhere || !errors.Is(got.Cause, syscall.EMFILE) {
				t.Errorf("reported %+v, want step %s of %s at 8 of 32 bytes", got, tt.wantStep, path)
			}
			if again := w.TakeRollReports(); len(again) != 0 {
				t.Errorf("reported again: %v", again)
			}
		})
	}
}

func TestFiveFailedRollsKeepEveryGenerationAndTheSixthRolls(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path := fullFamily(t, f)
			*f = tt.faults

			// Act
			for range 5 {
				if _, ok := AsRollReport(w.Roll()); !ok {
					t.Fatal("Roll did not answer its failure")
				}
			}
			failed := family(t, path)
			*f = faults{}
			err := w.Roll()

			// Assert
			for _, text := range []string{"gen1", "gen2", "gen3", "current"} {
				if holds(failed, text) != 1 {
					t.Errorf("after five failures the family is %v, want %s in it once", failed, text)
				}
			}
			if err != nil {
				t.Fatalf("Roll on a disk that works again = %v", err)
			}
			want := map[string]string{"svc.log": "", "svc.log.1": "current\n", "svc.log.2": "gen1\n", "svc.log.3": "gen2\n"}
			if got := family(t, path); !reflect.DeepEqual(got, want) {
				t.Errorf("the family is %v, want %v", got, want)
			}
			if kept := w.TakeRollReports(); len(kept) != 0 {
				t.Errorf("kept %v, want an explicit roll's failure answered alone", kept)
			}
		})
	}
}

func TestTheNextAttemptComesAfterTheRetryDistance(t *testing.T) {
	// Arrange: a full log of cap 160, so a retry distance of 10.
	attempts := 0
	f := &faults{}
	path := filepath.Join(t.TempDir(), "svc.log")
	w := openForTest(t, path, 160, 3)
	w.disk = f.disk()
	mustWrite(t, w, strings.Repeat("x", 160))
	f.open = func(string) error { attempts++; return errShort }

	// Act
	var at []int
	for i := 1; i <= 21; i++ {
		before := attempts
		mustWrite(t, w, "y")
		if attempts != before {
			at = append(at, i)
		}
	}
	*f = faults{}
	for !strings.HasPrefix(readFile(t, path), "z") {
		mustWrite(t, w, "z")
	}

	// Assert
	if want := []int{1, 11, 21}; !reflect.DeepEqual(at, want) {
		t.Errorf("attempts came at bytes %v past the cap, want %v", at, want)
	}
	if got := len(readFile(t, path+".1")); got != 190 {
		t.Errorf("the retired file holds %d bytes, want it rolled at the next attempt, at 190", got)
	}
	if w.RollsBefore(159) || !w.RollsBefore(160) {
		t.Error("the log does not roll at its cap again")
	}
}

func TestRollRetryDistance(t *testing.T) {
	tests := []struct {
		name string
		cap  int64
		want int64
	}{
		{"production's cap", DefaultCapBytes, 4 << 20},
		{"a cap that does not divide", 17, 2},
		{"a cap smaller than the share", 4, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := RollRetryDistance(tt.cap); got != tt.want {
				t.Errorf("RollRetryDistance(%d) = %d, want %d", tt.cap, got, tt.want)
			}
		})
	}
}

func TestALeftoverReplacementIsUsedByTheNextRoll(t *testing.T) {
	for _, body := range []string{"", "found\n"} {
		t.Run("holding "+strconv.Quote(body), func(t *testing.T) {
			// Arrange
			w, path := fullFamily(t, &faults{})
			if err := os.WriteFile(ReplacementPath(path), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
			leftover, err := os.Stat(ReplacementPath(path))
			if err != nil {
				t.Fatal(err)
			}

			// Act
			err = w.Roll()

			// Assert
			if err != nil {
				t.Fatalf("Roll: %v", err)
			}
			current, err := os.Stat(path)
			if err != nil || !os.SameFile(leftover, current) {
				t.Errorf("the current file is not the leftover (%v)", err)
			}
			mustWrite(t, w, "new\n")
			if got := readFile(t, path); got != body+"new\n" || w.Size() != int64(len(got)) {
				t.Errorf("the current file holds %q at size %d", got, w.Size())
			}
		})
	}
}

func TestARollCutOffBeforeItsLastRenameIsFinishedByTheNext(t *testing.T) {
	// Arrange: a process died with the generations shifted, the current file
	// named slot 1 too, and the replacement still to be moved.
	path := filepath.Join(t.TempDir(), "svc.log")
	for name, body := range map[string]string{"": "current\n", ".next": "", ".2": "gen1\n", ".3": "gen2\n", ".4": "gen3\n"} {
		if err := os.WriteFile(path+name, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	w := openForTest(t, path, 32, 3)

	// Act
	err := w.Roll()

	// Assert: nothing is shifted a second time.
	want := map[string]string{"svc.log": "", "svc.log.1": "current\n", "svc.log.2": "gen1\n", "svc.log.3": "gen2\n"}
	if got := family(t, path); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Roll = %v and the family is %v, want %v", err, got, want)
	}
}

func TestAReplacementHasTheModeOfTheFileItReplaces(t *testing.T) {
	for _, leftover := range []bool{false, true} {
		t.Run("one left over "+strconv.FormatBool(leftover), func(t *testing.T) {
			// Arrange
			w, path := fullFamily(t, &faults{})
			if err := os.Chmod(path, 0o600); err != nil {
				t.Fatal(err)
			}
			if leftover {
				if err := os.WriteFile(ReplacementPath(path), nil, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			// The mode the replacement has when it takes the path.
			var atInstall os.FileMode
			f := &faults{rename: func(from, _ string) error {
				if !IsReplacement(from) {
					return nil
				}
				info, err := os.Stat(from)
				if err == nil {
					atInstall = info.Mode().Perm()
				}
				return err
			}}
			w.disk = f.disk()

			// Act
			err := w.Roll()

			// Assert
			if err != nil || atInstall != 0o600 {
				t.Errorf("Roll = %v with the replacement at %o, want 600", err, atInstall)
			}
		})
	}
}

func TestIsReplacement(t *testing.T) {
	tests := []struct {
		name string
		want bool
	}{{"svc.log.next", true}, {"svc.log", false}, {"svc.log.1", false}}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act / Assert
			if got := IsReplacement(tt.name); got != tt.want {
				t.Errorf("IsReplacement(%q) = %v, want %v", tt.name, got, tt.want)
			}
		})
	}
}

// rollCalls is how many calls a roll of a fullFamily makes of the disk: the
// replacement's open, three generations moved, the link, the last rename and the
// oldest generation's removal.
const rollCalls = 7

// TestTwoProcessesNeverRollOneFamilyAtOnce has a second writer of the same log
// try to roll it before each step of the first one's roll.
func TestTwoProcessesNeverRollOneFamilyAtOnce(t *testing.T) {
	for at := range rollCalls {
		t.Run("before call "+strconv.Itoa(at), func(t *testing.T) {
			// Arrange
			first, path := fullFamily(t, &faults{})
			second := openForTest(t, path, 32, 3)
			calls := 0
			var meanwhile []RollReport
			first.disk = (&faults{}).before(func() {
				if calls++; calls-1 == at {
					mustWrite(t, second, "second-one "+strings.Repeat("2", 20)+"\n")
					meanwhile = second.TakeRollReports()
				}
			})

			// Act
			mustWrite(t, first, "first-one "+strings.Repeat("1", 21)+"\n")
			mustWrite(t, second, "second-two "+strings.Repeat("2", 20)+"\n")
			mustWrite(t, first, "first-two\n")

			// Assert: every record is there once, and nobody saw a failure.
			files := family(t, path)
			for _, text := range []string{"current", "first-one", "second-one", "first-two", "second-two"} {
				if holds(files, text) != 1 {
					t.Errorf("%s is in the family %d times, want once: %v", text, holds(files, text), files)
				}
			}
			for _, r := range append(append(meanwhile, first.TakeRollReports()...), second.TakeRollReports()...) {
				if !r.Elsewhere {
					t.Errorf("a writer reported a failure: %v", &r)
				}
			}
			switch {
			case at == 0 && len(meanwhile) != 0:
				t.Errorf("the second writer came first and reported %v, want its own roll", meanwhile)
			case at > 0 && at < rollCalls-1 && (len(meanwhile) != 1 || meanwhile[0].Rolled || meanwhile[0].Step != StepOpen):
				t.Errorf("the second writer reported %v, want the roll left to the first", meanwhile)
			case at == rollCalls-1 && (len(meanwhile) != 1 || !meanwhile[0].Rolled || meanwhile[0].Step != StepJoin):
				t.Errorf("the second writer reported %v, want it to join the first's file", meanwhile)
			}
		})
	}
}

func TestAProcessThatOpensTheLogDuringARollFindsItAtThePath(t *testing.T) {
	for at := range rollCalls {
		t.Run("before call "+strconv.Itoa(at), func(t *testing.T) {
			// Arrange
			first, path := fullFamily(t, &faults{})
			calls := 0
			first.disk = (&faults{}).before(func() {
				if _, err := os.Stat(path); err != nil {
					t.Errorf("the path is empty before call %d: %v", calls, err)
				}
				if calls++; calls-1 == at {
					mustWrite(t, openForTest(t, path, 32, 3), "successor\n")
				}
			})

			// Act
			err := first.Roll()

			// Assert
			files := family(t, path)
			if err != nil || calls != rollCalls {
				t.Errorf("Roll = %v after %d calls, want %d", err, calls, rollCalls)
			}
			for _, text := range []string{"current", "successor", "gen1", "gen2"} {
				if holds(files, text) != 1 {
					t.Errorf("%s is in the family %d times, want once: %v", text, holds(files, text), files)
				}
			}
		})
	}
}

// rolledByAnother puts another process's fresh file at path.
func rolledByAnother(t *testing.T, path string) {
	t.Helper()
	if err := os.Rename(path, path+".held"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("theirs\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestAWriterJoinsTheFileAnotherProcessPutAtThePath(t *testing.T) {
	tests := []struct {
		name string
		roll func(w *RotatingFile) error
	}{
		{"at a write", func(w *RotatingFile) error { _, err := w.Write([]byte(strings.Repeat("x", 30) + "\n")); return err }},
		{"at an explicit roll", (*RotatingFile).Roll},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w, path := fullFamily(t, &faults{})
			holding(w, "count\n")
			rolledByAnother(t, path)

			// Act
			err := tt.roll(w)

			// Assert: no generation moved, and the old file got what it was owed.
			if err != nil {
				t.Fatalf("err = %v, want none", err)
			}
			files := family(t, path)
			if w.RollsBefore(32-int(w.Size())) || !w.RollsBefore(33-int(w.Size())) {
				t.Errorf("the log of %d bytes does not roll at its cap of 32", w.Size())
			}
			if !strings.HasPrefix(files["svc.log"], "theirs\n") || files["svc.log.held"] != "current\ncount\n" ||
				files["svc.log.1"] != "gen1\n" || files["svc.log.3"] != "gen3\n" || len(files) != 5 {
				t.Errorf("the family is %v, want the file joined and nothing rolled", files)
			}
			if got := lockOutcomeOf(t, path); got != lockHeld {
				t.Errorf("lock outcome on the joined file = %v, want it held", got)
			}
			got := onlyReport(t, w)
			if got.Step != StepJoin || !got.Rolled || !got.Elsewhere || got.Size != 7 {
				t.Errorf("reported %+v, want the 7 bytes joined", got)
			}
		})
	}
}

func TestAWriterThatCannotJoinGoesOnWithItsFile(t *testing.T) {
	// Arrange
	f := &faults{}
	w, path := fullFamily(t, f)
	rolledByAnother(t, path)
	f.open = failsFor(errShort, "svc.log")
	record := strings.Repeat("x", 30) + "\n"

	// Act
	mustWrite(t, w, record)

	// Assert
	files := family(t, path)
	if files["svc.log.held"] != "current\n"+record || files["svc.log"] != "theirs\n" {
		t.Errorf("the family is %v, want the record in the held file", files)
	}
	if got := onlyReport(t, w); got.Step != StepJoin || got.Rolled || got.Elsewhere || !errors.Is(got.Cause, syscall.EMFILE) {
		t.Errorf("reported %+v, want the failed join", got)
	}
}

func TestAWriterThatJoinsAndCannotCloseItsOldFileReportsAFailure(t *testing.T) {
	// Arrange: the joined file stands two bytes under the cap.
	f := &faults{}
	w, path := fullFamily(t, f)
	rolledByAnother(t, path)
	theirs := strings.Repeat("t", 30)
	if err := os.WriteFile(path, []byte(theirs), 0o644); err != nil {
		t.Fatal(err)
	}
	held := w.f
	f.open = func(name string) error {
		if filepath.Base(name) == "svc.log" {
			return held.Close()
		}
		return nil
	}

	// Act
	outcome, err := w.TryRoll()

	// Assert
	if err != nil || outcome != RollJoined {
		t.Errorf("TryRoll = %v, %v; want the file joined", outcome, err)
	}
	got := onlyReport(t, w)
	if got.Step != StepCloseRetired || !got.Rolled || got.Elsewhere || !errors.Is(got.Cause, fs.ErrClosed) || !errors.Is(got.Cause, errJoined) {
		t.Errorf("reported %+v, want the failed close of a join", got)
	}
	if w.RollsBefore(2) || !w.RollsBefore(3) {
		t.Error("the joined file does not roll at its cap")
	}
}

func TestALogRemovedFromItsPathIsCreatedAgain(t *testing.T) {
	// Arrange: a count is still held back as somebody removes the log.
	w, path := fullFamily(t, &faults{})
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	released := 0
	w.BeforeRelease(func(io.Writer) error { released++; return nil })
	mustRemove(t, path)
	record := strings.Repeat("x", 30) + "\n"

	// Act
	mustWrite(t, w, record)

	// Assert: the record is at the path, the history where it was.
	want := map[string]string{"svc.log": record, "svc.log.1": "gen1\n", "svc.log.2": "gen2\n", "svc.log.3": "gen3\n"}
	if got := family(t, path); !reflect.DeepEqual(got, want) {
		t.Errorf("the family is %v, want %v", got, want)
	}
	got := onlyReport(t, w)
	if got.Step != StepRecreate || !got.Rolled || got.Elsewhere || got.Size != 0 || !errors.Is(got.Cause, errRemoved) {
		t.Errorf("reported %+v, want the removed log, and no word of another process", got)
	}
	if released != 0 {
		t.Error("what was held back was written to the removed file")
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("stat = %v, %v; want mode 600", info, err)
	}
	if lock := lockOutcomeOf(t, path); lock != lockHeld {
		t.Errorf("lock outcome on the fresh file = %v, want it held", lock)
	}
	if w.RollsBefore(1) || !w.RollsBefore(2) {
		t.Error("the fresh file does not roll at its cap")
	}
}

func TestOnlyABareRollElsewhereIsNoFailure(t *testing.T) {
	tests := []struct {
		name  string
		cause error
		want  bool
	}{
		{"another process at work", errElsewhere, true},
		{"and a real error with it", errors.Join(errElsewhere, errShort), false},
		{"a real error", errShort, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w, _ := fullFamily(t, &faults{})

			// Act
			report, ok := AsRollReport(w.stoppedLocked(StepOpen, false, tt.cause))

			// Assert
			if !ok || report.Elsewhere != tt.want || !errors.Is(report.Cause, tt.cause) {
				t.Errorf("report = %+v, want elsewhere %v", report, tt.want)
			}
		})
	}
}

func TestTryRoll(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, w *RotatingFile, f *faults)
		want    RollOutcome
		// kept is the step of the one report kept, "" for none.
		kept    string
		refused bool
	}{
		{"a roll", func(*testing.T, *RotatingFile, *faults) {}, RollMade, "", false},
		{"one that fails", func(_ *testing.T, _ *RotatingFile, f *faults) { *f = *failingAt(StepInstall, errShort) }, RollStayed, StepInstall, false},
		{"one that fails at its end", func(_ *testing.T, _ *RotatingFile, f *faults) { f.remove = failsFor(errShort, "svc.log.4") }, RollMade, StepDropOldest, false},
		{"a join", func(t *testing.T, w *RotatingFile, _ *faults) { rolledByAnother(t, w.path) }, RollJoined, StepJoin, false},
		{"a removed log", func(t *testing.T, w *RotatingFile, _ *faults) { mustRemove(t, w.path) }, RollJoined, StepRecreate, false},
		{"one whose file refuses what is held back", func(_ *testing.T, w *RotatingFile, _ *faults) {
			w.BeforeRelease(func(io.Writer) error { return errFull })
		}, RollStayed, "", true},
		{"a closed log", func(t *testing.T, w *RotatingFile, _ *faults) {
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
		}, RollStayed, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, _ := fullFamily(t, f)
			tt.arrange(t, w, f)

			// Act
			outcome, err := w.TryRoll()

			// Assert
			if outcome != tt.want || (err != nil) != tt.refused {
				t.Errorf("TryRoll = %v, %v; want %v and an error %v", outcome, err, tt.want, tt.refused)
			}
			kept := ""
			for _, report := range w.TakeRollReports() {
				kept += report.Step
			}
			if kept != tt.kept {
				t.Errorf("kept %q, want %q", kept, tt.kept)
			}
		})
	}
}

func TestAReplacementTakenWhileItWasOpenedIsLeftToItsTaker(t *testing.T) {
	// Arrange: the replacement is moved away between its open and its lock.
	w, path := fullFamily(t, &faults{})
	disk := w.disk
	w.disk.open = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		file, err := disk.open(name, flag, perm)
		if err == nil {
			err = os.Remove(name)
		}
		return file, err
	}

	// Act
	report, ok := AsRollReport(w.Roll())

	// Assert
	if !ok || report.Step != StepOpen || !report.Elsewhere || report.Rolled {
		t.Errorf("Roll = %+v, want the roll left to another process", report)
	}
	if got := readFile(t, path); got != "current\n" {
		t.Errorf("the current file holds %q, want it as it was", got)
	}
}

func TestWhatIsHeldBackIsWrittenOnceAcrossAFailedRollAndItsRetry(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path := fullFamily(t, f)
			owed := []string{"count-a\n"}
			w.BeforeRelease(func(file io.Writer) error {
				for _, line := range owed {
					if _, err := io.WriteString(file, line); err != nil {
						return err
					}
				}
				owed = nil
				return nil
			})
			*f = tt.faults

			// Act
			if _, ok := AsRollReport(w.Roll()); !ok {
				t.Fatal("the roll did not fail")
			}
			owed = append(owed, "count-b\n")
			*f = faults{}
			err := w.Roll()

			// Assert
			files := family(t, path)
			if err != nil || holds(files, "count-a") != 1 || holds(files, "count-b") != 1 {
				t.Errorf("Roll = %v and the family is %v, want each count once", err, files)
			}
			if got := files["svc.log"]; got != "" {
				t.Errorf("the fresh file holds %q, want the counts in the retired one", got)
			}
		})
	}
}

// TestSomeFileOfTheFamilyIsLockedAtEveryStepOfARoll asks at each call of the disk
// whether the file at the path is locked, and whether the replacement is from the
// moment anything is renamed.
func TestSomeFileOfTheFamilyIsLockedAtEveryStepOfARoll(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path := fullFamily(t, f)
			*f = tt.faults
			locked := func(name string) {
				t.Helper()
				if got := lockOutcomeOf(t, name); got != lockHeld {
					t.Errorf("lock outcome on %s = %v, want it held", filepath.Base(name), got)
				}
			}
			disk := f.before(func() { locked(path) })
			w.disk = disk
			w.disk.link = func(from, to string) error {
				locked(ReplacementPath(path))
				return disk.link(from, to)
			}
			w.disk.rename = func(from, to string) error {
				locked(ReplacementPath(path))
				return disk.rename(from, to)
			}

			// Act: a roll that fails, and one that does not.
			_, failed := AsRollReport(w.Roll())
			locked(path)
			*f = faults{}
			err := w.Roll()

			// Assert
			locked(path)
			if !failed || err != nil {
				t.Errorf("failed = %v, then %v; want one failure and one roll", failed, err)
			}
		})
	}
}

// TestTheEndOfARollThatFails is about a roll whose fresh file is in place, with
// every slot full, so that a generation stood past the last.
func TestTheEndOfARollThatFails(t *testing.T) {
	tests := []struct {
		name       string
		dropFails  bool
		closeFails bool
		wantStep   string
		wantCauses []error
	}{
		{"the oldest generation cannot be dropped", true, false, StepDropOldest, []error{syscall.EMFILE}},
		{"the retired file cannot be closed", false, true, StepCloseRetired, []error{fs.ErrClosed}},
		{"both", true, true, StepDropOldest, []error{syscall.EMFILE, fs.ErrClosed}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path := fullFamily(t, f)
			retired := w.f
			f.remove = func(name string) error {
				if filepath.Base(name) != "svc.log.4" {
					return nil
				}
				if tt.closeFails {
					_ = retired.Close()
				}
				if tt.dropFails {
					return errShort
				}
				return nil
			}
			record := strings.Repeat("x", 30) + "\n"

			// Act
			mustWrite(t, w, record)
			report := onlyReport(t, w)
			first := family(t, path)
			*f = faults{}
			err := w.Roll()

			// Assert: the roll took place, and the next one makes good.
			if report.Step != tt.wantStep || !report.Rolled || report.Elsewhere {
				t.Errorf("reported %+v, want %s after the roll", report, tt.wantStep)
			}
			for _, cause := range tt.wantCauses {
				if !errors.Is(report.Cause, cause) {
					t.Errorf("cause = %v, want %v in it", report.Cause, cause)
				}
			}
			if _, left := first["svc.log.4"]; first["svc.log"] != record || left != tt.dropFails {
				t.Errorf("the family is %v, want it rolled and the oldest there only when it could not be dropped", first)
			}
			want := map[string]string{"svc.log": "", "svc.log.1": record, "svc.log.2": "current\n", "svc.log.3": "gen1\n"}
			if got := family(t, path); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("Roll = %v and the family is %v, want %v", err, got, want)
			}
		})
	}
}

func TestCloseAnswersTheFailuresNobodyTook(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(t *testing.T, w *RotatingFile, f *faults)
		take    bool
		// want is the step of the failure answered, "" for none.
		want string
	}{
		{"a failure", func(_ *testing.T, _ *RotatingFile, f *faults) { *f = *failingAt(StepOpen, errShort) }, false, StepOpen},
		{"a failure somebody took", func(_ *testing.T, _ *RotatingFile, f *faults) { *f = *failingAt(StepOpen, errShort) }, true, ""},
		{"a removed log", func(t *testing.T, w *RotatingFile, _ *faults) { mustRemove(t, w.path) }, false, StepRecreate},
		{"a join", func(t *testing.T, w *RotatingFile, _ *faults) { rolledByAnother(t, w.path) }, false, ""},
		{"another process's roll", func(t *testing.T, w *RotatingFile, _ *faults) {
			holdExclusive(t, ReplacementPath(w.path))
		}, false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, _ := fullFamily(t, f)
			tt.arrange(t, w, f)
			mustWrite(t, w, strings.Repeat("x", 30)+"\n")
			if len(w.kept) != 1 {
				t.Fatalf("kept %v, want one report", w.kept)
			}
			if tt.take {
				onlyReport(t, w)
			}

			// Act
			err := w.Close()
			again := w.Close()

			// Assert
			report, left := AsRollReport(err)
			if left != (tt.want != "") || report.Step != tt.want || (err != nil) != left {
				t.Errorf("Close = %v, want the failure %q alone", err, tt.want)
			}
			if again != nil || len(w.TakeRollReports()) != 0 {
				t.Errorf("a second Close = %v, want nothing left", again)
			}
		})
	}
}

func TestAnOwnersOwnStepIsKept(t *testing.T) {
	// Arrange
	w, path := fullFamily(t, &faults{})

	// Act
	w.KeepOwnStep("refresh_link", errFull)

	// Assert
	want := []RollReport{{Path: path, Size: 8, Cap: 32, Step: "refresh_link", Rolled: true, Cause: errFull}}
	if got := TakeRollReports(w); !reflect.DeepEqual(got, want) {
		t.Errorf("reports = %+v, want %+v", got, want)
	}
}

func TestOnlyALogThatRollsKeepsReports(t *testing.T) {
	if got := TakeRollReports(io.Discard); got != nil {
		t.Errorf("reports = %v, want none of a writer that never rolls", got)
	}
}

func TestWithRollReports(t *testing.T) {
	// Arrange
	w, _ := fullFamily(t, &faults{})

	// Act
	bare := WithRollReports(w, errFull)
	w.KeepOwnStep(StepOpen, errShort)
	joined := WithRollReports(w, errFull)

	// Assert
	if bare != errFull {
		t.Errorf("without a report the cause is %v, want it unchanged", bare)
	}
	if _, ok := AsRollReport(joined); !ok || !errors.Is(joined, errFull) || !errors.Is(joined, syscall.EMFILE) {
		t.Errorf("the cause is %v, want both", joined)
	}
	if left := w.TakeRollReports(); len(left) != 0 {
		t.Errorf("still kept: %v", left)
	}
}

func TestWithRollReportsLeavesOutAnotherProcessesRoll(t *testing.T) {
	// Arrange
	w, path := fullFamily(t, &faults{})
	rolledByAnother(t, path)
	mustWrite(t, w, strings.Repeat("x", 30)+"\n")

	// Act and Assert
	if got := WithRollReports(w, errFull); got != errFull {
		t.Errorf("the cause is %v, want it unchanged by a join", got)
	}
}

func TestAFailedAppendIsRefusedAndNoRollReport(t *testing.T) {
	// Arrange: the descriptor is gone under the writer.
	w, _ := fullFamily(t, &faults{})
	if err := w.f.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := w.Write([]byte("x\n"))

	// Assert
	if _, roll := AsRollReport(err); err == nil || roll || len(w.TakeRollReports()) != 0 {
		t.Errorf("Write = %v, want a plain refusal", err)
	}
}

func TestARollReportSaysWhatStoppedIt(t *testing.T) {
	// Arrange
	r := RollReport{Path: "/l/svc.log", Size: 40, Cap: 32, Step: StepInstall, Cause: fs.ErrPermission}

	// Act and Assert
	for _, part := range []string{"/l/svc.log", "40", "32", StepInstall, "permission denied"} {
		if !strings.Contains(r.Error(), part) {
			t.Errorf("Error = %q, want %q in it", r.Error(), part)
		}
	}
	if !errors.Is(&r, fs.ErrPermission) {
		t.Error("the cause is not unwrapped")
	}
}

func TestAnExpiryWhoseRollFails(t *testing.T) {
	secondNameStays := failingRolls[len(failingRolls)-1]
	tests := []struct {
		name        string
		faults      faults
		wantStep    string
		wantRemoved int
		wantErr     error
	}{
		// The replacement, which no roll can open, is what the generations are aged
		// under too.
		{"before any rename", *failingAt(StepOpen, errShort), StepOpen, 0, errShort},
		// Slot 1 is then only a second name of the file being written.
		{secondNameStays.name, faults{rename: secondNameStays.faults.rename, remove: failsOnceFor(errShort, "svc.log.1")}, StepInstall, 4, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: everything is past the retention.
			f := &faults{}
			w, path := fullFamily(t, f)
			for _, name := range []string{path, path + ".1", path + ".2", path + ".3"} {
				writeAged(t, name, readFile(t, name), expired)
			}
			*f = tt.faults

			// Act
			result, err := w.Expire(retentionNow)
			report := onlyReport(t, w)
			left := family(t, path)
			*f = faults{}
			again, retried := w.Expire(retentionNow)

			// Assert: the file being written stayed.
			if !errors.Is(err, tt.wantErr) || result.RolledCurrent || len(result.Removed) != tt.wantRemoved {
				t.Errorf("Expire = %+v, %v; want %d generations removed, nothing rolled and the error %v", result, err, tt.wantRemoved, tt.wantErr)
			}
			if report.Step != tt.wantStep || report.Rolled {
				t.Errorf("reported %+v, want the roll stopped at %s", report, tt.wantStep)
			}
			want := map[string]string{"svc.log": "current\n"}
			if tt.wantRemoved == 0 {
				want["svc.log.1"], want["svc.log.2"], want["svc.log.3"] = "gen1\n", "gen2\n", "gen3\n"
			}
			if !reflect.DeepEqual(left, want) {
				t.Errorf("the family is %v, want %v", left, want)
			}
			if retried != nil || !again.RolledCurrent {
				t.Errorf("the next Expire = %+v, %v; want it rolled", again, retried)
			}
			if after := family(t, path); !reflect.DeepEqual(after, map[string]string{"svc.log": ""}) {
				t.Errorf("the family is %v after the next Expire, want a fresh log alone", after)
			}
		})
	}
}

func TestAnExpiryThatJoinsRolledNothing(t *testing.T) {
	// Arrange: the file held is past the retention, and another process has rolled it.
	w, path := fullFamily(t, &faults{})
	writeAged(t, path, "current\n", expired)
	rolledByAnother(t, path)

	// Act
	result, err := w.Expire(retentionNow)

	// Assert
	if err != nil || result.RolledCurrent {
		t.Errorf("Expire = %+v, %v; want no word of a roll", result, err)
	}
	if got := onlyReport(t, w); got.Step != StepJoin {
		t.Errorf("reported %+v, want the join", got)
	}
}
