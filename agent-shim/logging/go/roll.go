package logging

// roll.go -- ONE ROLL OF A ROTATING LOG, and what a roll that cannot finish
// leaves behind.
//
// A ROLL THAT FAILS LOSES NOTHING. Its cause is usually a shortage that passes
// (no descriptors left, a full disk), so:
//
//   - THE REPLACEMENT IS OPENED AND LOCKED FIRST, under a name of its own
//     (ReplacementPath). The likeliest failures come before any rename.
//   - NO GENERATION IS DROPPED UNTIL THE REPLACEMENT HAS THE PATH. The oldest is
//     moved one slot past the last and removed at the very end.
//   - THE SHIFT GOES ONLY AS FAR AS THE FIRST EMPTY SLOT, and a roll that fails
//     leaves one. So the next attempt moves only what fills that slot, however
//     many attempts there are.
//   - THE PATH ALWAYS NAMES A LOG. The current file gets slot 1 as a second name,
//     and the replacement then takes the path from it in one rename. So another
//     process never finds the path empty and creates a file there, and a roll
//     that stops between the two only has to drop the second name. One left
//     there by a crash is recognized by the next roll, which has only the rename
//     left to do.
//
// ANOTHER PROCESS MAY ROLL THE SAME LOG: a daemon and its successor both hold
// the daemon's logs during a handover. Whoever rolls holds a lock on the
// replacement from before the first rename until the last, and whoever ages the
// generations of a log it holds takes the same lock first (retention.go), so no
// generation moves between being judged and being removed. A writer that finds
// it locked goes on with its file and tries again later, and one that finds the
// path already naming another file joins that file. Neither is a failure. A path
// that names nothing is one: somebody removed the log, and its writer goes on in
// a fresh file there.
//
// THE OWNER RECORDS WHAT CAME OF A ROLL. The write that needed the roll
// succeeds, and runs under locks the owner's logger needs to write a record. So
// the RotatingFile keeps a RollReport, and the owner takes it once it has let go
// of its locks (TakeRollReports). Close answers any failure nobody took.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
)

// replacementSuffix ends the name of the file a roll is about to put in place.
// It is no generation's number, so no reader, retention rule or tally takes the
// file for a log.
const replacementSuffix = ".next"

// ReplacementPath names the file a roll of the log at path prepares before it
// renames anything. One left by a process that died in the middle of a roll is
// used by the next roll.
func ReplacementPath(path string) string { return path + replacementSuffix }

// IsReplacement answers whether name is a ReplacementPath.
func IsReplacement(name string) bool { return strings.HasSuffix(name, replacementSuffix) }

// retryShare is the share of the cap written between two attempts at a roll
// that fails. Each attempt costs one record and a few system calls, so a
// sixteenth holds a shortage that lasts to sixteen of each for every cap's worth
// of records, and once the shortage has passed the file is at most a sixteenth
// of the cap larger than it was.
const retryShare = 16

// RollRetryDistance is how many bytes are written after a failed roll before
// another is tried, for a log of this cap.
func RollRetryDistance(capBytes int64) int64 { return (capBytes + retryShare - 1) / retryShare }

// The steps a RollReport names.
const (
	// StepOpen opens and locks the replacement.
	StepOpen = "open_replacement"
	// StepJoin opens the file another process put at the path.
	StepJoin = "join_current"
	// StepRecreate creates the log afresh at a path that names nothing.
	StepRecreate = "recreate_removed"
	// StepShift moves the retained generations down.
	StepShift = "shift_generations"
	// StepRetire gives the current file slot 1 as a second name.
	StepRetire = "retire_current"
	// StepInstall moves the replacement to the path.
	StepInstall = "install_replacement"
	// StepDropOldest removes the generation past the last slot, after the roll.
	StepDropOldest = "drop_oldest"
	// StepCloseRetired closes the retired file, after the roll.
	StepCloseRetired = "close_retired"
	// StepAge is no step of a roll: it locks the replacement to remove the
	// generations past the retention.
	StepAge = "age_generations"
)

// RollReport is what the owner of a log records of a roll that did not go as a
// roll does, or of an ageing left to another process (StepAge). The writer is in
// service either way: on the file it held, or, when Rolled, on the one that now
// has the path.
type RollReport struct {
	// Path is the log's.
	Path string
	// Size is what the file the writer goes on with holds, and Cap the size it
	// is meant to roll at.
	Size, Cap int64
	// Step is the step the roll stopped at.
	Step string
	// Rolled says the writer is on another file than before.
	Rolled bool
	// Elsewhere says the roll was left to another process, which has rolled this
	// log, or is rolling it or ageing its generations now, or that a generation is
	// left because it is still open. That is no failure.
	Elsewhere bool
	Cause     error
}

func (r *RollReport) Error() string {
	return fmt.Sprintf("roll rotating log %q (%d bytes, cap %d, rolled %t) stopped at %s: %v", r.Path, r.Size, r.Cap, r.Rolled, r.Step, r.Cause)
}

func (r *RollReport) Unwrap() error { return r.Cause }

// AsRollReport answers the RollReport in err. Any other error of a roll is a
// file that refused what its writer held back (BeforeRelease): a failed append.
func AsRollReport(err error) (RollReport, bool) {
	var report *RollReport
	if !errors.As(err, &report) {
		return RollReport{}, false
	}
	return *report, true
}

// errElsewhere is the cause of a report of a replacement another process holds.
var errElsewhere = errors.New("another process is rolling this log or ageing its generations")

// errJoined is the cause of a report of a writer that joined the file another
// process put at the path.
var errJoined = errors.New("another process had already rolled this log")

// errRemoved is the cause of a report of a log somebody removed from its path.
var errRemoved = errors.New("the log was removed from its path while this process was writing it")

// RollOutcome is the file a roll left its writer on.
type RollOutcome int

const (
	// RollStayed is the file it held.
	RollStayed RollOutcome = iota
	// RollMade is a fresh one, the file it held being slot 1 now.
	RollMade
	// RollJoined is the one another process had put at the path, or one created
	// there because the path named nothing. This writer rolled nothing.
	RollJoined
)

// KeepOwnStep keeps the report that the owner's own part of a roll that did take
// place failed at step.
func (r *RotatingFile) KeepOwnStep(step string, cause error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.kept = append(r.kept, RollReport{Path: r.path, Size: r.size, Cap: r.cap, Step: step, Rolled: true, Cause: cause})
}

// TakeRollReports answers what is kept of the rolls a write or an expiry needed,
// each once. The owner asks after every write, every WriteHeld and every Expire,
// holding no lock its own records need.
func (r *RotatingFile) TakeRollReports() []RollReport {
	r.mu.Lock()
	defer r.mu.Unlock()
	kept := r.kept
	r.kept = nil
	return kept
}

// TakeRollReports answers what SINK keeps of its rolls (RotatingFile,
// RotatingPair). Any other writer never rolls.
func TakeRollReports(sink io.Writer) []RollReport {
	if rolls, ok := sink.(interface{ TakeRollReports() []RollReport }); ok {
		return rolls.TakeRollReports()
	}
	return nil
}

// WithRollReports adds the failures SINK keeps of its rolls to CAUSE, for an
// owner that CAUSE leaves no log to record it in. A full disk fails a roll and
// then the append after it.
func WithRollReports(sink io.Writer, cause error) error {
	failures := rollFailures(TakeRollReports(sink))
	if len(failures) == 0 {
		return cause
	}
	return errors.Join(append([]error{cause}, failures...)...)
}

// rollFailures answers those of REPORTS that are failures, as errors. A roll left
// to another process is none.
func rollFailures(reports []RollReport) []error {
	var failures []error
	for i := range reports {
		if !reports[i].Elsewhere {
			failures = append(failures, &reports[i])
		}
	}
	return failures
}

// rollDisk is what a roll does to the file system. A test makes each fail.
type rollDisk struct {
	open   openFunc
	link   func(from, to string) error
	rename func(from, to string) error
	remove func(path string) error
}

var systemDisk = rollDisk{open: os.OpenFile, link: os.Link, rename: os.Rename, remove: os.Remove}

// renameIfPresent moves from onto to. An absent from is the rename's own
// answer rather than a separate stat's, so a generation a pruner removed an
// instant earlier is absent and not a failure.
func (d rollDisk) renameIfPresent(from, to string) error {
	if err := d.rename(from, to); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("move %q to %q: %w", from, to, err)
	}
	return nil
}

// Roll rolls the file now, whatever its size. Size-triggered writers do not
// need it; descriptor-inheriting writers use it only at process replacement,
// so the retired child keeps its duplicated descriptor on the renamed inode
// while the replacement child inherits the fresh one.
//
// A roll that did not finish is answered as a *RollReport and not kept, and the
// writer stays in service. A roll that joined another process's file is no error,
// and its report is kept.
func (r *RotatingFile) Roll() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return fmt.Errorf("rotating log %q is closed", r.path)
	}
	_, err := r.rollLocked()
	return err
}

// TryRoll is Roll for an owner that records what came of it as it does of every
// other roll: the report of one that did not finish is kept (TakeRollReports),
// and the outcome says which file the writer is on. An error is a file that
// refused what was held back from it.
func (r *RotatingFile) TryRoll() (RollOutcome, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return RollStayed, fmt.Errorf("rotating log %q is closed", r.path)
	}
	return r.rollKeepingLocked()
}

// rollKeepingLocked is rollLocked with the report of a roll that did not finish
// kept. An error is a failed append. Caller holds mu.
func (r *RotatingFile) rollKeepingLocked() (RollOutcome, error) {
	outcome, err := r.rollLocked()
	report, unfinished := AsRollReport(err)
	if !unfinished {
		return outcome, err
	}
	r.kept = append(r.kept, report)
	return outcome, nil
}

// rollLocked puts a fresh file at the path and leaves the current one in slot 1,
// as the head of this file says. It answers a *RollReport for a roll that did not
// finish. Caller holds mu.
//
// What the writer still holds back is written to the retiring file first
// (BeforeRelease), past the cap if it must be. A file that refuses it is not
// rolled: it stays current, what it refused is its writer's to report, and the
// answer is that refusal, which is a failed append and no RollReport.
func (r *RotatingFile) rollLocked() (RollOutcome, error) {
	next, size, err := r.openReplacementLocked()
	if err != nil {
		return RollStayed, r.stoppedLocked(StepOpen, false, err)
	}
	// Asked under the replacement's lock, so no other process can change the
	// answer before the renames.
	current, removed, err := fileAt(r.path, r.f)
	if err != nil {
		return RollStayed, r.stoppedLocked(StepOpen, false, errors.Join(err, r.discardReplacement(next)))
	}
	if !current {
		if err := r.discardReplacement(next); err != nil {
			return RollStayed, r.stoppedLocked(StepJoin, false, err)
		}
		return r.joinLocked(removed)
	}
	if err := r.releaseLocked(); err != nil {
		return RollStayed, errors.Join(err, r.discardReplacement(next))
	}
	if step, err := r.installReplacementLocked(); err != nil {
		return RollStayed, r.stoppedLocked(step, false, errors.Join(err, r.discardReplacement(next)))
	}
	retired := r.f
	r.f, r.size, r.limit = next, size, r.cap

	dropped := r.disk.remove(generationPath(r.path, LastSlot(r.backups)))
	if errors.Is(dropped, fs.ErrNotExist) {
		dropped = nil
	}
	closed := retired.Close()
	if dropped != nil {
		return RollMade, r.stoppedLocked(StepDropOldest, true, errors.Join(dropped, closed))
	}
	if closed != nil {
		return RollMade, r.stoppedLocked(StepCloseRetired, true, closed)
	}
	return RollMade, nil
}

// joinLocked goes on with the file at the path, which is not the one held:
// another process put it there, the one held being a generation of its roll
// already, or, when REMOVED, the path names nothing and the file is created.
// Caller holds mu.
func (r *RotatingFile) joinLocked(removed bool) (RollOutcome, error) {
	step, why := StepJoin, errJoined
	if removed {
		step, why = StepRecreate, errRemoved
	}
	mode, err := r.modeLocked()
	if err != nil {
		return RollStayed, r.stoppedLocked(step, false, err)
	}
	f, err := openLockedWith(r.disk.open, r.path, appendFlags, mode)
	if err != nil {
		return RollStayed, r.stoppedLocked(step, false, err)
	}
	info, err := f.Stat()
	if err != nil {
		return RollStayed, r.stoppedLocked(step, false, closeAfter(f, fmt.Errorf("stat the file to join: %w", err)))
	}
	// Nobody will read a removed file, so what is held back stays with its
	// writer, for the fresh one.
	if !removed {
		if err := r.releaseLocked(); err != nil {
			return RollStayed, closeAfter(f, err)
		}
	}
	left := r.f
	r.f, r.size, r.limit = f, info.Size(), r.cap
	if err := left.Close(); err != nil {
		return RollJoined, r.stoppedLocked(StepCloseRetired, true, errors.Join(why, err))
	}
	r.kept = append(r.kept, RollReport{Path: r.path, Size: r.size, Cap: r.cap, Step: step, Rolled: true, Elsewhere: !removed, Cause: why})
	return RollJoined, nil
}

// modeLocked answers the permissions of the file held, which the next one gets.
func (r *RotatingFile) modeLocked() (os.FileMode, error) {
	info, err := r.f.Stat()
	if err != nil {
		return 0, fmt.Errorf("stat the held file for its mode: %w", err)
	}
	return info.Mode().Perm(), nil
}

// openReplacementLocked opens the replacement, gives it the held file's mode and
// locks it: exclusively first, so that no other process can be preparing the same
// one, and then with the shared lock every current file is held under. It
// answers the file's size too: nothing should have been written to a
// replacement, but one that holds anything is kept as it is.
//
// Every way to find another process at work on it is errElsewhere.
func (r *RotatingFile) openReplacementLocked() (*os.File, int64, error) {
	path := ReplacementPath(r.path)
	mode, err := r.modeLocked()
	if err != nil {
		return nil, 0, err
	}
	f, err := r.disk.open(path, appendFlags, mode)
	if err != nil {
		return nil, 0, fmt.Errorf("open the replacement: %w", err)
	}
	if err := lockReplacement(f, syscall.LOCK_EX); err != nil {
		return nil, 0, closeAfter(f, err)
	}
	// The process that held it until now may have moved it into place or removed
	// it between this open and this lock.
	same, err := namesFile(path, f)
	if err != nil {
		return nil, 0, closeAfter(f, err)
	}
	if !same {
		return nil, 0, closeAfter(f, errElsewhere)
	}
	if err := lockReplacement(f, syscall.LOCK_SH); err != nil {
		return nil, 0, closeAfter(f, err)
	}
	if err := f.Chmod(mode); err != nil {
		return nil, 0, errors.Join(err, r.discardReplacement(f))
	}
	info, err := f.Stat()
	if err != nil {
		return nil, 0, errors.Join(fmt.Errorf("stat the replacement: %w", err), r.discardReplacement(f))
	}
	return f, info.Size(), nil
}

// lockReplacement takes the lock HOW on the replacement f without waiting.
func lockReplacement(f *os.File, how int) error {
	err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return errElsewhere
	}
	if err != nil {
		return fmt.Errorf("lock the replacement %q: %w", f.Name(), err)
	}
	return nil
}

// discardReplacement removes the replacement of a roll that stopped, under the
// lock next holds on it. One that cannot be removed is used by the next roll.
func (r *RotatingFile) discardReplacement(next *os.File) error {
	var removed error
	if err := r.disk.remove(ReplacementPath(r.path)); err != nil {
		removed = fmt.Errorf("remove the unused replacement: %w", err)
	}
	return closeAfter(next, removed)
}

// installReplacementLocked does a roll's renames, and answers the step that
// failed. The path names the file held until its last rename, and the
// replacement from then on.
func (r *RotatingFile) installReplacementLocked() (step string, err error) {
	first := generationPath(r.path, 1)
	// A roll cut off by a crash, or one that could not take the name back, left
	// the held file in slot 1 as well.
	retired, err := namesFile(first, r.f)
	if err != nil {
		return StepShift, err
	}
	if !retired {
		if err := r.shiftGenerationsLocked(); err != nil {
			return StepShift, err
		}
		if err := r.disk.link(r.path, first); err != nil {
			return StepRetire, fmt.Errorf("name the current file %q too: %w", first, err)
		}
	}
	if err := r.disk.rename(ReplacementPath(r.path), r.path); err != nil {
		err = fmt.Errorf("move the replacement into place: %w", err)
		if undo := r.disk.remove(first); undo != nil {
			err = errors.Join(err, fmt.Errorf("take slot 1 back from the current file: %w", undo))
		}
		return StepInstall, err
	}
	return "", nil
}

// shiftGenerationsLocked empties slot 1 by moving each generation before the
// first empty slot down by one. When every slot is full, the oldest goes one
// past the last, over one left there by a roll that could not remove it.
func (r *RotatingFile) shiftGenerationsLocked() error {
	empty := 1
	for ; empty <= r.backups; empty++ {
		_, err := os.Lstat(generationPath(r.path, empty))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if err != nil {
			return fmt.Errorf("look for an empty slot: %w", err)
		}
	}
	for i := empty - 1; i >= 1; i-- {
		if err := r.disk.renameIfPresent(generationPath(r.path, i), generationPath(r.path, i+1)); err != nil {
			return err
		}
	}
	return nil
}

// stoppedLocked answers the RollReport of a roll that stopped at step, and puts
// the next attempt off until more has been written, unless the writer is on
// another file already.
func (r *RotatingFile) stoppedLocked(step string, rolled bool, cause error) error {
	// Measured, because a descriptor another process shares (the shim's) grows
	// the file without this writer.
	if info, err := r.f.Stat(); err != nil {
		cause = errors.Join(cause, fmt.Errorf("stat the held file: %w", err))
	} else {
		r.size = info.Size()
	}
	r.limit = r.cap
	if !rolled {
		r.limit = max(r.cap, r.size+RollRetryDistance(r.cap))
	}
	// Compared, not searched for: anything joined to it did fail.
	elsewhere := cause == errElsewhere
	return &RollReport{Path: r.path, Size: r.size, Cap: r.cap, Step: step, Rolled: rolled, Elsewhere: elsewhere, Cause: cause}
}
