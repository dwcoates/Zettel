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
//   - THE WRITER NEVER LETS GO OF THE FILE IT HOLDS until it has the next one. If
//     the last rename fails, the held file gets its name back. If that fails
//     too, the writer goes on appending to it in slot 1, and the next attempt
//     finds the path free and only has to move the replacement there.
//
// TWO PROCESSES NEVER ROLL ONE FAMILY AT ONCE. A daemon and its successor both
// hold the daemon's logs during a handover. Whoever rolls holds a lock on the
// replacement from before the first rename until the last, and the other's
// attempt fails before it has renamed anything.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"sync"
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
// that fails. Each attempt costs one ERROR record and a few system calls, so a
// sixteenth holds a shortage that lasts to sixteen of each for every cap's worth
// of records, and once the shortage has passed the file is at most a sixteenth
// of the cap larger than it was.
const retryShare = 16

// RollRetryDistance is how many bytes are written after a failed roll before
// another is tried, for a log of this cap.
func RollRetryDistance(capBytes int64) int64 { return (capBytes + retryShare - 1) / retryShare }

// The steps a RollFailure names.
const (
	// StepOpen opens and locks the replacement.
	StepOpen = "open_replacement"
	// StepShift moves the retained generations down.
	StepShift = "shift_generations"
	// StepRetire moves the current file into slot 1.
	StepRetire = "retire_current"
	// StepInstall moves the replacement to the path.
	StepInstall = "install_replacement"
	// StepDropOldest removes the generation past the last slot, after the roll.
	StepDropOldest = "drop_oldest"
	// StepCloseRetired closes the retired file, after the roll.
	StepCloseRetired = "close_retired"
)

// RollFailure is a roll that did not finish. The writer is in service either
// way: on the file it held, or, when Rolled, on the fresh one.
type RollFailure struct {
	// Path is the log's.
	Path string
	// Size is what the file the writer goes on with holds, and Cap the size it
	// is meant to roll at.
	Size, Cap int64
	// Step is the step that failed.
	Step string
	// Rolled says the fresh file was already in place, and only what follows a
	// roll failed.
	Rolled bool
	Cause  error
}

func (f *RollFailure) Error() string {
	return fmt.Sprintf("roll rotating log %q (%d bytes, cap %d, rolled %t) failed at %s: %v", f.Path, f.Size, f.Cap, f.Rolled, f.Step, f.Cause)
}

func (f *RollFailure) Unwrap() error { return f.Cause }

// Fields are the failure as a record's named values.
func (f *RollFailure) Fields() map[string]any {
	return map[string]any{
		"log": f.Path, "size_bytes": f.Size, "cap_bytes": f.Cap,
		"step": f.Step, "rolled": f.Rolled, "cause": f.Cause.Error(),
	}
}

// AsRollFailure answers the RollFailure in err. Any other error of a roll is a
// file that refused what its writer held back (BeforeRelease): a failed append.
func AsRollFailure(err error) (RollFailure, bool) {
	var failure *RollFailure
	if !errors.As(err, &failure) {
		return RollFailure{}, false
	}
	return *failure, true
}

// rollDisk is what a roll does to the file system. A test makes each fail.
type rollDisk struct {
	open   func(path string, flag int, perm os.FileMode) (*os.File, error)
	rename func(from, to string) error
	remove func(path string) error
}

var systemDisk = rollDisk{open: os.OpenFile, rename: os.Rename, remove: os.Remove}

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
// A roll that did not finish is answered as a *RollFailure and not reported
// (OpenRotating), and the writer stays in service.
func (r *RotatingFile) Roll() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return fmt.Errorf("rotating log %q is closed", r.path)
	}
	return r.rollLocked()
}

// rollLocked puts a fresh file at the path and moves the current one into slot
// 1, as the head of this file says. It answers a *RollFailure for a roll that
// did not finish. Caller holds mu.
//
// What the writer still holds back is written to the retiring file first
// (BeforeRelease), past the cap if it must be. A file that refuses it is not
// rolled: it stays current, the writer keeps what it holds, and the answer is
// that refusal, which is a failed append and no RollFailure.
func (r *RotatingFile) rollLocked() error {
	next, size, err := r.openReplacementLocked()
	if err != nil {
		return r.rollFailedLocked(StepOpen, false, err)
	}
	if err := r.releaseLocked(); err != nil {
		return errors.Join(err, r.discardReplacement(next))
	}
	if step, err := r.installReplacementLocked(); err != nil {
		return r.rollFailedLocked(step, false, errors.Join(err, r.discardReplacement(next)))
	}
	retired := r.f
	r.f, r.size, r.limit = next, size, r.cap

	step := StepDropOldest
	dropped := r.disk.remove(generationPath(r.path, r.backups+1))
	if errors.Is(dropped, fs.ErrNotExist) {
		dropped, step = nil, StepCloseRetired
	}
	if err := errors.Join(dropped, retired.Close()); err != nil {
		return r.rollFailedLocked(step, true, err)
	}
	return nil
}

// openReplacementLocked opens the replacement and locks it, exclusively first,
// so that no other process can be preparing the same one, and then with the
// shared lock every current file is held under. It answers the file's size too:
// nothing should have been written to a replacement, but one that holds
// anything is kept as it is.
func (r *RotatingFile) openReplacementLocked() (*os.File, int64, error) {
	path := ReplacementPath(r.path)
	f, err := r.disk.open(path, appendFlags, 0o644)
	if err != nil {
		return nil, 0, fmt.Errorf("open the replacement: %w", err)
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, 0, closeAfter(f, fmt.Errorf("another process is rolling this log: %w", err))
	}
	if err != nil {
		return nil, 0, closeAfter(f, fmt.Errorf("lock the replacement %q: %w", path, err))
	}
	// The process that held it until now may have moved it into place or removed
	// it between this open and this lock.
	same, err := namesFile(path, f)
	if err != nil {
		return nil, 0, closeAfter(f, err)
	}
	if !same {
		return nil, 0, closeAfter(f, fmt.Errorf("another process took the replacement %q", path))
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return nil, 0, closeAfter(f, fmt.Errorf("share the lock on the replacement %q: %w", path, err))
	}
	info, err := f.Stat()
	if err != nil {
		return nil, 0, closeAfter(f, fmt.Errorf("stat the replacement %q: %w", path, err))
	}
	return f, info.Size(), nil
}

// discardReplacement removes the replacement of a roll that failed, under the
// lock next holds on it. One that cannot be removed is used by the next roll.
func (r *RotatingFile) discardReplacement(next *os.File) error {
	var removed error
	if err := r.disk.remove(ReplacementPath(r.path)); err != nil {
		removed = fmt.Errorf("remove the unused replacement: %w", err)
	}
	return closeAfter(next, removed)
}

// installReplacementLocked does a roll's renames, and answers the step that
// failed.
func (r *RotatingFile) installReplacementLocked() (step string, err error) {
	// Nothing has the path when an earlier roll could not give it back: the held
	// file is in slot 1 already, and only the last rename is left to do.
	_, err = os.Lstat(r.path)
	vacant := errors.Is(err, fs.ErrNotExist)
	if err != nil && !vacant {
		return StepShift, fmt.Errorf("look for the current file: %w", err)
	}
	first := generationPath(r.path, 1)
	if !vacant {
		if err := r.shiftGenerationsLocked(); err != nil {
			return StepShift, err
		}
		if err := r.disk.rename(r.path, first); err != nil {
			return StepRetire, fmt.Errorf("move the current file to %q: %w", first, err)
		}
	}
	if err := r.disk.rename(ReplacementPath(r.path), r.path); err != nil {
		err = fmt.Errorf("move the replacement into place: %w", err)
		if vacant {
			return StepInstall, err
		}
		if back := r.disk.rename(first, r.path); back != nil {
			err = errors.Join(err, fmt.Errorf("give the current file its name back: %w", back))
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

// rollFailedLocked answers the RollFailure of step, and puts the next attempt
// off until more has been written.
func (r *RotatingFile) rollFailedLocked(step string, rolled bool, cause error) error {
	// Measured, because a descriptor another process shares (the shim's) grows
	// the file without this writer.
	if info, err := r.f.Stat(); err != nil {
		cause = errors.Join(cause, fmt.Errorf("stat the held file: %w", err))
	} else {
		r.size = info.Size()
	}
	r.limit = max(r.cap, r.size+RollRetryDistance(r.cap))
	return &RollFailure{Path: r.path, Size: r.size, Cap: r.cap, Step: step, Rolled: rolled, Cause: cause}
}

// ReportRolled reports, as a write's failed roll is reported, that the owner's
// own part of a roll that did take place failed at step.
func (r *RotatingFile) ReportRolled(step string, cause error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.reports.add(RollFailure{Path: r.path, Size: r.size, Cap: r.cap, Step: step, Rolled: true, Cause: cause})
}

// LockUnreported takes mu at an instant when no failed roll of r is still being
// reported. It is for an owner that rolls and closes r only under a lock the
// report takes too: while the owner holds mu no roll can fail, so its Close
// finds nothing to wait for.
func (r *RotatingFile) LockUnreported(mu sync.Locker) {
	for {
		r.reports.wait()
		mu.Lock()
		if !r.reports.busy() {
			return
		}
		mu.Unlock()
	}
}

// rollReports hands failed rolls to an owner's report, one at a time and in
// order, on a goroutine that lives only while there are any.
//
// THE WRITE CANNOT CALL THE REPORT ITSELF. It runs under the file's lock, and
// under the lock its logger writes records under, and the report writes a
// record.
type rollReports struct {
	report func(RollFailure)

	mu      sync.Mutex
	idle    *sync.Cond
	pending []RollFailure
	running bool
}

func newRollReports(report func(RollFailure)) *rollReports {
	q := &rollReports{report: report}
	q.idle = sync.NewCond(&q.mu)
	return q
}

func (q *rollReports) add(f RollFailure) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pending = append(q.pending, f)
	if !q.running {
		q.running = true
		go q.run()
	}
}

func (q *rollReports) run() {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			q.idle.Broadcast()
			q.mu.Unlock()
			return
		}
		f := q.pending[0]
		q.pending = q.pending[1:]
		q.mu.Unlock()
		q.report(f)
	}
}

// busy answers whether a report is owed or being made.
func (q *rollReports) busy() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.running
}

// wait returns once nothing is owed.
func (q *rollReports) wait() {
	q.mu.Lock()
	defer q.mu.Unlock()
	for q.running {
		q.idle.Wait()
	}
}
