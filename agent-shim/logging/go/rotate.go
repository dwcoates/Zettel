package logging

// rotate.go -- THE SIZE-CAPPED, N-GENERATION LOG FILE every long-lived Go
// runtime in this repo appends through.
//
// WHY IT LIVES HERE. Every long-lived Go runtime needs the same cap in bytes,
// the same fixed number of retained generations, and a roll that renames
// rather than truncates so the newest evidence is never the evidence that gets
// thrown away. The daemon, store and sidecar are separate Go modules and
// cannot own that answer for each other. The answer belongs with the other
// facts every runtime must answer identically, so it is hoisted here.
//
// Every consumer appends to what it finds and rolls ONLY at the cap or at
// expiry (retention.go). A deploy, crash, or ordinary process restart never
// consumes a history generation.
//
// THE CURRENT GENERATION IS HELD UNDER A SHARED flock FOR AS LONG AS IT IS
// OPEN. That lock is how a pruner in ANY process tells a family somebody still
// writes from one nobody does (PruneDirectory): it is attached to the open file
// description, so a child that inherits the descriptor (the shim's fd 3) holds
// it too, and the kernel drops it with the last holder. A roll never leaves the
// family unlocked: the replacement is locked before anything is renamed, and
// the current file is closed only once the replacement has the path.
//
// A ROLL THAT CANNOT FINISH COSTS NOTHING (roll.go). The writer goes on
// appending to the file it holds, past the cap if it must, and tries again
// later.

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// DefaultCapBytes is how large one generation may grow before the writer
// rolls. It matches the daemon's own cap so a reader of any runtime's log
// knows the same number.
const DefaultCapBytes = 64 << 20

// DefaultBackups is how many previous generations are retained beside the
// current file, as `<path>.1` (the most recent) through `<path>.N` (the
// oldest).
const DefaultBackups = 5

// RotatingFile is an io.Writer over a log file kept to (backups+1) * cap bytes on
// disk. It goes past that only by what cannot wait: a record larger than the cap,
// what its writer held back (BeforeRelease), and what is written while its rolls
// fail (roll.go).
//
// It is safe for concurrent use: a logging package that serializes its own
// records still shares this writer with whatever else holds it.
type RotatingFile struct {
	path      string
	cap       int64
	backups   int
	retention time.Duration

	// disk is what a roll does to the file system.
	disk rollDisk

	mu   sync.Mutex
	f    *os.File
	size int64
	// limit is the size a write may not carry the file past without a roll
	// being tried: the cap, or further on after a roll that failed.
	limit int64
	// kept is what the owner has yet to record of the rolls (TakeRollReports).
	kept []RollReport
	// release writes what the file's writer still holds back, before the
	// current generation is let go of (BeforeRelease).
	release func(io.Writer) error
}

// File answers the current generation's descriptor. The RotatingFile retains
// ownership: callers may hand the descriptor to exec.Cmd.ExtraFiles, which
// duplicates it into the child, but must never close it themselves.
func (r *RotatingFile) File() *os.File {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.f
}

// OpenRotating opens (creating as needed) the log file at path, appending to
// whatever is already there. A cap or backup count of zero takes the default;
// a negative one is a programming error and is refused rather than clamped,
// because "no cap" is precisely the state this type exists to make
// unreachable.
func OpenRotating(path string, capBytes int64, backups int) (*RotatingFile, error) {
	if path == "" {
		return nil, fmt.Errorf("rotating log path is empty")
	}
	if capBytes < 0 {
		return nil, fmt.Errorf("rotating log %q: cap %d bytes is negative", path, capBytes)
	}
	if backups < 0 {
		return nil, fmt.Errorf("rotating log %q: backup count %d is negative", path, backups)
	}
	if capBytes == 0 {
		capBytes = DefaultCapBytes
	}
	if backups == 0 {
		backups = DefaultBackups
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create rotating log directory %q: %w", dir, err)
	}
	return OpenRotatingIn(path, capBytes, backups)
}

// OpenRotatingIn is OpenRotating that NEVER makes the log's directory: a
// missing one is an error wrapping os.ErrNotExist. It is for a log opened while
// its program runs, whose open must not put back a directory that was removed.
func OpenRotatingIn(path string, capBytes int64, backups int) (*RotatingFile, error) {
	if path == "" {
		return nil, fmt.Errorf("rotating log path is empty")
	}
	if capBytes < 0 {
		return nil, fmt.Errorf("rotating log %q: cap %d bytes is negative", path, capBytes)
	}
	if backups < 0 {
		return nil, fmt.Errorf("rotating log %q: backup count %d is negative", path, backups)
	}
	if capBytes == 0 {
		capBytes = DefaultCapBytes
	}
	if backups == 0 {
		backups = DefaultBackups
	}
	f, err := openLocked(path, appendFlags)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		statErr := fmt.Errorf("stat rotating log %q: %w", path, err)
		if closeErr := f.Close(); closeErr != nil {
			return nil, errors.Join(statErr, fmt.Errorf("close rotating log %q: %w", path, closeErr))
		}
		return nil, statErr
	}
	return &RotatingFile{
		path: path, cap: capBytes, backups: backups, retention: DefaultRetention,
		disk: systemDisk, f: f, size: info.Size(), limit: capBytes,
	}, nil
}

// appendFlags open a rotating log's current file: created when absent, every
// write appended.
const appendFlags = os.O_CREATE | os.O_APPEND | os.O_WRONLY

// CreateLocked creates (or truncates) the log file at path for writing and
// holds the shared lock on it until the file is closed, so PruneDirectory
// never removes it while it is being written. It is for a log written once,
// start to finish, rather than appended to and rolled.
func CreateLocked(path string) (*os.File, error) {
	return openLocked(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY)
}

// AppendLocked opens the log file at path for appending, creating it when
// absent, under the same shared lock CreateLocked holds. It is for a log
// written in parts, whose earlier parts are kept.
func AppendLocked(path string) (*os.File, error) {
	return openLocked(path, appendFlags)
}

// openLocked opens path with flag and takes the shared lock on it, then
// checks that the path STILL names the file it locked. A pruner that holds the
// exclusive lock may unlink the path between this open and this lock; the
// check catches that, and the second open creates a fresh file no pruner can
// take (a fresh file is not expired). A second miss is therefore not a race to
// wait out but a broken invariant, and it is refused.
func openLocked(path string, flag int) (*os.File, error) {
	return openLockedWith(os.OpenFile, path, flag, 0o644)
}

// openFunc is os.OpenFile.
type openFunc func(path string, flag int, perm os.FileMode) (*os.File, error)

// openLockedWith is openLocked through OPEN, a file it creates getting the mode
// PERM.
func openLockedWith(open openFunc, path string, flag int, perm os.FileMode) (*os.File, error) {
	for attempt := 1; attempt <= 2; attempt++ {
		f, err := open(path, flag, perm)
		if err != nil {
			return nil, fmt.Errorf("open rotating log %q: %w", path, err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
			return nil, closeAfter(f, fmt.Errorf("lock rotating log %q: %w", path, err))
		}
		same, err := namesFile(path, f)
		if err != nil {
			return nil, closeAfter(f, err)
		}
		if same {
			return f, nil
		}
		if err := f.Close(); err != nil {
			return nil, fmt.Errorf("close rotating log %q after a pruner replaced it: %w", path, err)
		}
	}
	return nil, fmt.Errorf("open rotating log %q: the path named a different file after each of two locked opens", path)
}

// namesFile answers whether path names the file f has open.
func namesFile(path string, f *os.File) (bool, error) {
	same, _, err := fileAt(path, f)
	return same, err
}

// fileAt answers whether path names the file f has open, and whether it names
// nothing at all.
func fileAt(path string, f *os.File) (same, absent bool, err error) {
	held, err := f.Stat()
	if err != nil {
		return false, false, fmt.Errorf("stat the open rotating log %q: %w", path, err)
	}
	named, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, true, nil
	}
	if err != nil {
		return false, false, fmt.Errorf("stat rotating log path %q: %w", path, err)
	}
	return os.SameFile(held, named), false, nil
}

// closeAfter closes f and answers cause joined with any close failure.
func closeAfter(f *os.File, cause error) error {
	if err := f.Close(); err != nil {
		return errors.Join(cause, fmt.Errorf("close %q: %w", f.Name(), err))
	}
	return cause
}

// Path answers the current generation's path.
func (r *RotatingFile) Path() string { return r.path }

// Size answers how many bytes the current generation held when this writer last
// wrote to it or measured it.
func (r *RotatingFile) Size() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.size
}

// RollsBefore answers whether a write of n bytes would first try to roll.
func (r *RotatingFile) RollsBefore(n int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.rollsBeforeLocked(n)
}

func (r *RotatingFile) rollsBeforeLocked(n int) bool {
	return r.size > 0 && r.size+int64(n) > r.limit
}

// Write appends p, rolling FIRST when p would carry the file past the cap, so
// a record is never split across two generations. A record larger than the cap
// still lands whole in a file of its own rather than being refused: losing the
// record would be worse than exceeding the cap once. For the same reason p is
// appended to the file held when the roll fails, and the failure is kept for the
// owner to record (TakeRollReports).
func (r *RotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.writeLocked(p)
}

func (r *RotatingFile) writeLocked(p []byte) (int, error) {
	if r.f == nil {
		return 0, fmt.Errorf("rotating log %q is closed", r.path)
	}
	if r.rollsBeforeLocked(len(p)) {
		if _, err := r.rollKeepingLocked(); err != nil {
			return 0, err
		}
	}
	return r.appendLocked(p)
}

// appendLocked appends p to the current generation, whatever its size.
func (r *RotatingFile) appendLocked(p []byte) (int, error) {
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// Close writes what the writer still holds back (BeforeRelease) and releases
// the descriptor, which it does even when the file refuses the last of it. A
// closed writer refuses further writes rather than silently dropping them.
//
// A failed roll whose report the owner did not take is part of the error, so none
// is lost. A roll left to another process is no failure and is dropped.
func (r *RotatingFile) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	errs := []error{r.releaseLocked()}
	f := r.f
	r.f = nil
	if err := f.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close rotating log %q: %w", r.path, err))
	}
	errs = append(errs, rollFailures(r.kept)...)
	r.kept = nil
	return errors.Join(errs...)
}

// LastSlot answers the highest slot a generation of a log that keeps BACKUPS of
// them can be in. It is one past the last retained one, where the oldest stands
// while a roll that could not remove it has yet to be made good (roll.go).
func LastSlot(backups int) int { return backups + 1 }

// generationPath names the i-th retained generation.
func generationPath(path string, i int) string { return path + "." + strconv.Itoa(i) }

func removeIfPresent(remove func(path string) error, path string) error {
	if err := remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("remove rotating log generation %q: %w", path, err)
	}
	return nil
}
