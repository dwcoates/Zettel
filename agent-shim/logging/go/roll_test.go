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

// noRollFails is the report of a log whose every roll is to finish.
func noRollFails(t *testing.T) func(RollFailure) {
	return func(f RollFailure) { t.Errorf("a roll failed: %v", &f) }
}

// faults is a disk whose calls fail where a test says.
type faults struct {
	open   func(path string) error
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

var errShort = &os.PathError{Op: "open", Path: "x", Err: syscall.EMFILE}

// renameFails fails the renames of the named files, by base name.
func renameFails(bases ...string) func(from, to string) error {
	return func(from, _ string) error {
		for _, base := range bases {
			if filepath.Base(from) == base {
				return errShort
			}
		}
		return nil
	}
}

// failingRolls are the ways a roll of a full three-generation svc.log can stop
// before its fresh file is in place.
var failingRolls = []struct {
	name     string
	arrange  func(f *faults)
	wantStep string
	// nameless says the held file could not be given its name back.
	nameless bool
}{
	{name: "the replacement cannot be opened", wantStep: StepOpen, arrange: func(f *faults) {
		f.open = func(string) error { return errShort }
	}},
	{name: "the oldest generation cannot be moved", wantStep: StepShift, arrange: func(f *faults) { f.rename = renameFails("svc.log.3") }},
	{name: "a middle generation cannot be moved", wantStep: StepShift, arrange: func(f *faults) { f.rename = renameFails("svc.log.2") }},
	{name: "the newest generation cannot be moved", wantStep: StepShift, arrange: func(f *faults) { f.rename = renameFails("svc.log.1") }},
	{name: "the current file cannot be moved", wantStep: StepRetire, arrange: func(f *faults) { f.rename = renameFails("svc.log") }},
	{name: "the replacement cannot be moved", wantStep: StepInstall, arrange: func(f *faults) { f.rename = renameFails("svc.log.next") }},
	{name: "nor can the current file get its name back", wantStep: StepInstall, nameless: true, arrange: func(f *faults) {
		f.rename = func(from, to string) error {
			if filepath.Base(from) == "svc.log.next" || filepath.Base(to) == "svc.log" {
				return errShort
			}
			return nil
		}
	}},
}

// fullFamily opens a log of cap 32 that holds "current\n" and has its three
// generations, each holding its own number, on a disk that fails as f says.
func fullFamily(t *testing.T, f *faults) (*RotatingFile, string, *[]RollFailure) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "svc.log")
	for _, n := range []string{"1", "2", "3"} {
		if err := os.WriteFile(path+"."+n, []byte("gen"+n+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	reported := &[]RollFailure{}
	w, err := OpenRotating(path, 32, 3, func(f RollFailure) { *reported = append(*reported, f) })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	w.disk = f.disk()
	mustWrite(t, w, "current\n")
	return w, path, reported
}

// family answers what each file of the log's directory holds, by base name.
func family(t *testing.T, path string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, e := range entries {
		got[e.Name()] = readFile(t, filepath.Join(filepath.Dir(path), e.Name()))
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

func TestARecordIsWrittenThoughItsRollFails(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path, reported := fullFamily(t, f)
			tt.arrange(f)
			record := strings.Repeat("x", 30) + "\n"

			// Act
			n, err := w.Write([]byte(record))

			// Assert
			if n != len(record) || err != nil {
				t.Fatalf("Write = %d, %v; want the record taken", n, err)
			}
			held := path
			if tt.nameless {
				held = path + ".1"
			}
			if got := readFile(t, held); got != "current\n"+record {
				t.Errorf("the held file reads %q, want both records", got)
			}
			if got := lockOutcomeOf(t, held); got != lockHeld {
				t.Errorf("lock outcome on the held file = %v, want it held", got)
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
			w.reports.wait()
			if len(*reported) != 1 {
				t.Fatalf("reported %v, want one failure", *reported)
			}
			got := (*reported)[0]
			if got.Step != tt.wantStep || got.Path != path || got.Size != 8 || got.Cap != 32 || got.Rolled || !errors.Is(got.Cause, syscall.EMFILE) {
				t.Errorf("reported %+v, want step %s of %s at 8 of 32 bytes", got, tt.wantStep, path)
			}
		})
	}
}

func TestFiveFailedRollsKeepEveryGenerationAndTheSixthRolls(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path, reported := fullFamily(t, f)
			tt.arrange(f)

			// Act
			for range 5 {
				if _, ok := AsRollFailure(w.Roll()); !ok {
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
			w.reports.wait()
			if len(*reported) != 0 {
				t.Errorf("reported %v, want an explicit roll's failure answered alone", *reported)
			}
		})
	}
}

func TestTheNextAttemptComesAfterTheRetryDistance(t *testing.T) {
	// Arrange: a full log of cap 160, so a retry distance of 10.
	attempts := 0
	f := &faults{}
	path := filepath.Join(t.TempDir(), "svc.log")
	w, err := OpenRotating(path, 160, 3, func(RollFailure) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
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
	f.open = nil
	for !strings.HasPrefix(readFile(t, path), "z") {
		mustWrite(t, w, "z")
	}

	// Assert
	if want := []int{1, 11, 21}; !reflect.DeepEqual(at, want) {
		t.Errorf("attempts came at bytes %v past the cap, want %v", at, want)
	}
	if got := int64(len(readFile(t, path+".1"))); got != 190 {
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
			w, path, _ := fullFamily(t, &faults{})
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

func TestAReplacementIsNoLog(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	path := filepath.Join(dir, "svc.log")
	writeAged(t, ReplacementPath(path), "x\n", expired)

	// Act
	report, err := PruneDirectory(dir, retentionNow, DefaultRetention, func(base string) bool { return base == "svc.log" })

	// Assert
	if err != nil || report.Families != 0 {
		t.Errorf("PruneDirectory = %+v, %v; want no family found", report, err)
	}
	if !IsReplacement("svc.log.next") || IsReplacement("svc.log") || IsReplacement("svc.log.1") {
		t.Error("IsReplacement does not tell a replacement from a log")
	}
}

func TestTwoProcessesNeverRollOneFamilyAtOnce(t *testing.T) {
	// Arrange: another process has the replacement locked.
	w, path, _ := fullFamily(t, &faults{})
	other, err := os.OpenFile(ReplacementPath(path), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := syscall.Flock(int(other.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	before := family(t, path)

	// Act
	failure, ok := AsRollFailure(w.Roll())

	// Assert
	if !ok || failure.Step != StepOpen || !errors.Is(failure.Cause, syscall.EWOULDBLOCK) {
		t.Errorf("Roll = %+v, want it refused before any rename", failure)
	}
	if after := family(t, path); !reflect.DeepEqual(after, before) {
		t.Errorf("the family went from %v to %v", before, after)
	}
}

func TestAReplacementTakenWhileItWasOpenedFailsTheRoll(t *testing.T) {
	// Arrange: the replacement is moved away between its open and its lock.
	f := &faults{}
	w, path, _ := fullFamily(t, f)
	disk := f.disk()
	w.disk.open = func(name string, flag int, perm os.FileMode) (*os.File, error) {
		file, err := disk.open(name, flag, perm)
		if err == nil {
			err = os.Remove(name)
		}
		return file, err
	}

	// Act
	failure, ok := AsRollFailure(w.Roll())

	// Assert
	if !ok || failure.Step != StepOpen {
		t.Errorf("Roll = %+v, want a failed open", failure)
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
			w, path, _ := fullFamily(t, f)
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
			tt.arrange(f)

			// Act
			if _, ok := AsRollFailure(w.Roll()); !ok {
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

func TestSomeFileOfTheFamilyIsLockedAtEveryStepOfARoll(t *testing.T) {
	for _, tt := range failingRolls {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &faults{}
			w, path, _ := fullFamily(t, f)
			tt.arrange(f)
			steps := 0
			check := func() {
				steps++
				for _, name := range []string{path, path + ".1"} {
					if _, err := os.Lstat(name); err == nil && lockOutcomeOf(t, name) == lockHeld {
						return
					}
				}
				t.Errorf("no file of the family is locked at step %d", steps)
			}
			disk := f.disk()
			w.disk = rollDisk{
				open: func(name string, flag int, perm os.FileMode) (*os.File, error) {
					defer check()
					return disk.open(name, flag, perm)
				},
				rename: func(from, to string) error { defer check(); return disk.rename(from, to) },
				remove: func(name string) error { defer check(); return disk.remove(name) },
			}

			// Act: a roll that fails, and one that does not.
			_, failed := AsRollFailure(w.Roll())
			*f = faults{}
			err := w.Roll()

			// Assert
			if !failed || err != nil || steps == 0 {
				t.Errorf("failed = %v, then %v, over %d steps", failed, err, steps)
			}
		})
	}
}

func TestAGenerationThatCannotBeDroppedIsDroppedByTheNextRoll(t *testing.T) {
	// Arrange
	f := &faults{}
	w, path, reported := fullFamily(t, f)
	f.remove = func(name string) error {
		if filepath.Base(name) == "svc.log.4" {
			return errShort
		}
		return nil
	}
	record := strings.Repeat("x", 30) + "\n"

	// Act
	mustWrite(t, w, record)
	w.reports.wait()
	first := family(t, path)
	*f = faults{}
	err := w.Roll()

	// Assert: the first roll took place, one generation over.
	if len(*reported) != 1 || (*reported)[0].Step != StepDropOldest || !(*reported)[0].Rolled {
		t.Errorf("reported %+v, want the drop alone, after the roll", *reported)
	}
	if first["svc.log"] != record || first["svc.log.4"] != "gen3\n" {
		t.Errorf("the family is %v, want it rolled and the oldest still there", first)
	}
	want := map[string]string{"svc.log": "", "svc.log.1": record, "svc.log.2": "current\n", "svc.log.3": "gen1\n"}
	if got := family(t, path); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Roll = %v and the family is %v, want %v", err, got, want)
	}
}

func TestAFailedRollsReportMayWriteToTheSameLogAndCloseWaitsForIt(t *testing.T) {
	// Arrange: a report that starts only once Close has been called.
	path := filepath.Join(t.TempDir(), "svc.log")
	closing := make(chan struct{})
	var w *RotatingFile
	w, err := OpenRotating(path, 1600, 3, func(f RollFailure) {
		<-closing
		if _, err := w.Write([]byte("failed at " + f.Step + "\n")); err != nil {
			t.Errorf("the report's own record: %v", err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	w.disk = (&faults{open: func(string) error { return errShort }}).disk()
	mustWrite(t, w, strings.Repeat("x", 1600))
	mustWrite(t, w, "y")

	// Act
	close(closing)
	err = w.Close()

	// Assert
	if err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := readFile(t, path); !strings.HasSuffix(got, "xy"+"failed at "+StepOpen+"\n") {
		t.Errorf("the log ends %q, want the failure last", got[len(got)-min(len(got), 60):])
	}
}

func TestReportRolledReportsTheOwnersOwnStep(t *testing.T) {
	// Arrange
	w, path, reported := fullFamily(t, &faults{})

	// Act
	w.ReportRolled("refresh_link", errFull)
	w.reports.wait()

	// Assert
	want := []RollFailure{{Path: path, Size: 8, Cap: 32, Step: "refresh_link", Rolled: true, Cause: errFull}}
	if !reflect.DeepEqual(*reported, want) {
		t.Errorf("reported %+v, want %+v", *reported, want)
	}
}

func TestOpenRotatingRefusesALogThatTellsNobodyOfAFailedRoll(t *testing.T) {
	if _, err := OpenRotating(filepath.Join(t.TempDir(), "svc.log"), 0, 0, nil); err == nil {
		t.Error("a log with no report was opened")
	}
}

func TestAFailedAppendIsRefusedAndNotReportedAsARoll(t *testing.T) {
	// Arrange: the descriptor is gone under the writer.
	w, _, reported := fullFamily(t, &faults{})
	if err := w.f.Close(); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := w.Write([]byte("x\n"))

	// Assert
	w.reports.wait()
	if _, roll := AsRollFailure(err); err == nil || roll || len(*reported) != 0 {
		t.Errorf("Write = %v and reported %v, want a plain refusal", err, *reported)
	}
}

func TestARollFailureSaysWhatFailed(t *testing.T) {
	// Arrange
	f := RollFailure{Path: "/l/svc.log", Size: 40, Cap: 32, Step: StepInstall, Cause: fs.ErrPermission}

	// Act and Assert
	want := map[string]any{"log": "/l/svc.log", "size_bytes": int64(40), "cap_bytes": int64(32), "step": StepInstall, "rolled": false, "cause": "permission denied"}
	if got := f.Fields(); !reflect.DeepEqual(got, want) {
		t.Errorf("Fields = %v, want %v", got, want)
	}
	for _, part := range []string{"/l/svc.log", "40", "32", StepInstall, "permission denied"} {
		if !strings.Contains(f.Error(), part) {
			t.Errorf("Error = %q, want %q in it", f.Error(), part)
		}
	}
	if !errors.Is(&f, fs.ErrPermission) {
		t.Error("the cause is not unwrapped")
	}
}

func TestAnExpiryWhoseRollFails(t *testing.T) {
	tests := []struct {
		name string
		fail func(f *faults)
		// held is where the file being written is afterwards.
		held string
	}{
		{"before any rename", func(f *faults) { f.open = func(string) error { return errShort } }, "svc.log"},
		{"with the current file left in slot 1", failingRolls[len(failingRolls)-1].arrange, "svc.log.1"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: everything is past the retention.
			f := &faults{}
			w, path, reported := fullFamily(t, f)
			for _, name := range []string{path, path + ".1", path + ".2", path + ".3"} {
				writeAged(t, name, readFile(t, name), expired)
			}
			tt.fail(f)

			// Act
			result, err := w.Expire(retentionNow)
			left := family(t, path)
			*f = faults{}
			again, retried := w.Expire(retentionNow)

			// Assert: the generations went, the file being written did not.
			if _, ok := AsRollFailure(err); !ok || result.RolledCurrent || len(result.Removed) != 3 {
				t.Errorf("Expire = %+v, %v; want the failed roll and three generations removed", result, err)
			}
			if want := map[string]string{tt.held: "current\n"}; !reflect.DeepEqual(left, want) {
				t.Errorf("the family is %v, want %v", left, want)
			}
			if retried != nil || !again.RolledCurrent {
				t.Errorf("the next Expire = %+v, %v; want it rolled", again, retried)
			}
			w.reports.wait()
			if len(*reported) != 0 {
				t.Errorf("reported %v, want the failure answered alone", *reported)
			}
		})
	}
}
