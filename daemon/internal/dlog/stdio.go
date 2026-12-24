package dlog

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"zettel/logging"
)

// StdioLogName is the file under the state root's logs directory that Emacs's
// detacher appends the daemon's stdout and stderr to (lisp/daemon.el,
// `zettel-workspace-daemon--stdio-log-path').
const StdioLogName = "daemon.stdio.log"

// stdioLog is the daemon's stdout and stderr when they are the stdio log: a
// RotatingFile on that path whose descriptor is duplicated onto fds 1 and 2.
//
// WHY THE DAEMON TAKES IT OVER. The detacher's `/bin/sh` opens the file for
// append and execs the daemon, and every rollout successor inherits that
// descriptor, so nothing ever closed it, rolled it or aged it: 6 GB by
// 2026-10-19. Re-opening the path as a RotatingFile and pointing fds 1 and 2
// at it gives the file the same cap, generations, shared lock and retention as
// every other daemon log, without changing what Emacs reads (the path's last
// line) or what a successor inherits (fds 1 and 2).
type stdioLog struct {
	path string
	file *logging.RotatingFile
	// fds are the descriptors pointed at the current file: 1 and 2 in
	// production, test-owned descriptors in a test.
	fds []int
	// dup is dup2(2).
	dup func(oldfd, newfd int) error
	// flock is flock(2), which lockMaintenance takes.
	flock func(fd, how int) error
}

// stdioSource is what the daemon's stderr turned out to be.
type stdioSource struct {
	// ours says stderr is the stdio log, under whatever name it has now.
	ours bool
	// name is the file's name in the logs directory: the stdio log's, one of
	// its generations', or a stranger's. It is removedStdio for a removed file,
	// and empty for any other that has no name there.
	name string
}

// removedStdio is what the adoption's record calls a stderr whose file was
// removed while the descriptor stayed open.
const removedStdio = "removed"

// identifyStdio answers which file std is, by the file's identity and never by
// the path it was opened at: a successor inherits its predecessor's descriptor,
// and a roll renames the file under it.
//
// THE SLOTS ARE PROBED IN THE ORDER A FILE MOVES THROUGH THEM, the path and
// then .1 to .N, so a roll in another daemon during the probe cannot hide the
// file: when a slot is found not to hold it, the file is in a later slot or
// removed. That it was removed is therefore asked last.
//
// A REMOVED FILE IS TAKEN FOR OURS. It has no name left to compare, but no
// reader can open it, no pruner can see it and nothing bounds it, so whatever
// it was, output is better sent to the stdio log. A roll that drops the last
// generation, and a retention pass of a build before the generations were
// proved unheld, are what remove one.
func identifyStdio(logsDir string, std *os.File) (stdioSource, error) {
	info, err := std.Stat()
	if err != nil {
		return stdioSource{}, fmt.Errorf("stat the daemon's stderr to tell whether it is the stdio log: %w", err)
	}
	if !info.Mode().IsRegular() {
		return stdioSource{}, nil
	}
	for generation := 0; generation <= logging.DefaultBackups; generation++ {
		name := StdioLogName
		if generation > 0 {
			name = fmt.Sprintf("%s.%d", StdioLogName, generation)
		}
		slot, err := os.Stat(filepath.Join(logsDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return stdioSource{}, fmt.Errorf("stat %q to tell whether it is the daemon's stderr: %w", filepath.Join(logsDir, name), err)
		}
		if os.SameFile(info, slot) {
			return stdioSource{ours: true, name: name}, nil
		}
	}
	if info, err = std.Stat(); err != nil {
		return stdioSource{}, fmt.Errorf("stat the daemon's stderr to tell whether its file was removed: %w", err)
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink == 0 {
		return stdioSource{ours: true, name: removedStdio}, nil
	}
	entries, err := os.ReadDir(logsDir)
	if err != nil {
		return stdioSource{}, fmt.Errorf("list %q to tell whether the daemon's stderr is a file in it: %w", logsDir, err)
	}
	for _, entry := range entries {
		other, err := entry.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return stdioSource{}, fmt.Errorf("stat %q to tell whether it is the daemon's stderr: %w", filepath.Join(logsDir, entry.Name()), err)
		}
		if os.SameFile(info, other) {
			return stdioSource{name: entry.Name()}, nil
		}
	}
	return stdioSource{}, nil
}

// adoptStdio takes over the stdio log under logsDir when std is it
// (identifyStdio), pointing fds at the file its path names now. It answers a
// nil log when std is anything else (a terminal, /dev/null, a harness's pipe or
// file): the daemon owns that file only when Emacs's detacher chose it.
func adoptStdio(logsDir string, std *os.File, fds []int, dup func(oldfd, newfd int) error) (*stdioLog, stdioSource, error) {
	source, err := identifyStdio(logsDir, std)
	if err != nil || !source.ours {
		return nil, source, err
	}
	path := filepath.Join(logsDir, StdioLogName)
	file, err := logging.OpenRotating(path, CapBytes, logging.DefaultBackups)
	if err != nil {
		return nil, source, fmt.Errorf("open the stdio log %q: %w", path, err)
	}
	l := &stdioLog{path: path, file: file, fds: fds, dup: dup, flock: syscall.Flock}
	if err := l.point(); err != nil {
		if closeErr := file.Close(); closeErr != nil {
			return nil, source, errors.Join(err, closeErr)
		}
		return nil, source, err
	}
	return l, source, nil
}

// point duplicates the current file's descriptor onto every one of fds.
func (l *stdioLog) point() error {
	f := l.file.File()
	if f == nil {
		return fmt.Errorf("point the daemon's stdio at %q: the rotating file is closed", l.path)
	}
	for _, fd := range l.fds {
		if err := l.dup(int(f.Fd()), fd); err != nil {
			return fmt.Errorf("point fd %d at the stdio log %q: %w", fd, l.path, err)
		}
	}
	return nil
}

// stdioPass is what one maintain did.
type stdioPass struct {
	// rejoined says another daemon had rolled the log, so this one left the
	// file it held for the one the path names.
	rejoined bool
	// rolled says this daemon rolled the log, at the cap or at expiry.
	rolled bool
	// removed are the generations removed.
	removed []string
}

// errStdioBusy says another daemon is maintaining the stdio log at this
// instant.
var errStdioBusy = errors.New("another daemon is maintaining the stdio log")

// maintain keeps the stdio log inside its cap and its retention, and fds on the
// file its path names. The cap is read from the file, because every byte
// reaches it through fds 1 and 2 and none through the RotatingFile's own Write.
//
// TWO DAEMONS HOLD THIS LOG AT ONCE during a handover, the predecessor and the
// successor that inherited its descriptor, and each runs this on its own clock.
//
// No output is lost:
//   - A roll renames, so a daemon whose file was rolled under it goes on
//     appending to the same file, now a generation.
//   - Rolls never overlap. Each pass holds an exclusive lock on the logs
//     directory, so one daemon's shift of the generations cannot rename over a
//     file the other's has just moved. A daemon that finds the lock taken
//     leaves this pass to the other.
//   - A generation is removed for its age only under its own exclusive lock
//     (logging.PruneGenerations), which the shared lock of a daemon still
//     writing to it refuses.
//   - Only the last generation is dropped unasked, by a roll. A file another
//     daemon writes is there only after five rolls between two of that daemon's
//     passes, which are an hour apart.
//
// No file is left without a cap:
//   - A pass first compares the file it holds with the one the path names, and
//     moves to the latter when they differ. A file rolled under a daemon
//     therefore grows for at most the time to its next pass, and a daemon never
//     rolls the current file for the size of one it no longer names.
//   - fds are pointed at the current file on every pass, whether or not it
//     changed, so a pass that failed to point them is made good by the next.
//   - A daemon started on a file already rolled away finds it by its identity
//     (identifyStdio).
func (l *stdioLog) maintain(now time.Time) (stdioPass, error) {
	var pass stdioPass
	unlock, err := l.lockMaintenance()
	if err != nil {
		return pass, err
	}
	err = l.maintainLocked(now, &pass)
	return pass, errors.Join(err, unlock())
}

// lockMaintenance takes the exclusive lock on the logs directory, without
// waiting, and answers what releases it. The directory is locked rather than a
// file of its own because no other lock is taken on it, and it always exists.
func (l *stdioLog) lockMaintenance() (unlock func() error, err error) {
	path := filepath.Dir(l.path)
	dir, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open the logs directory %q to maintain the stdio log: %w", path, err)
	}
	if err := l.flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			err = errStdioBusy
		} else {
			err = fmt.Errorf("lock the logs directory %q to maintain the stdio log: %w", path, err)
		}
		return nil, errors.Join(err, dir.Close())
	}
	return dir.Close, nil
}

// maintainLocked is maintain under the maintenance lock.
func (l *stdioLog) maintainLocked(now time.Time, pass *stdioPass) error {
	rejoined, err := l.rejoin()
	if err != nil {
		return err
	}
	pass.rejoined = rejoined
	info, err := l.file.File().Stat()
	if err != nil {
		return fmt.Errorf("stat the stdio log %q for its cap: %w", l.path, err)
	}
	expired, err := l.file.CurrentExpired(now)
	if err != nil {
		return fmt.Errorf("age the stdio log %q: %w", l.path, err)
	}
	if expired || info.Size() >= CapBytes {
		if err := l.file.Roll(); err != nil {
			return fmt.Errorf("roll the stdio log %q: %w", l.path, err)
		}
		pass.rolled = true
	}
	// Before the generations are pruned: until fds leave a retired file, this
	// daemon is itself one of its holders.
	if err := l.point(); err != nil {
		return err
	}
	report, err := logging.PruneGenerations(l.path, logging.DefaultBackups, now, logging.DefaultRetention)
	pass.removed = report.Removed
	return err
}

// rejoin opens the file the path names when it is not the one held, because
// another daemon rolled the log, and lets the held one go.
func (l *stdioLog) rejoin() (bool, error) {
	held := l.file.File()
	if held == nil {
		return false, fmt.Errorf("maintain the stdio log %q: the rotating file is closed", l.path)
	}
	heldInfo, err := held.Stat()
	if err != nil {
		return false, fmt.Errorf("stat the held stdio log %q: %w", l.path, err)
	}
	named, err := os.Stat(l.path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, fmt.Errorf("stat the stdio log %q: %w", l.path, err)
	}
	if err == nil && os.SameFile(heldInfo, named) {
		return false, nil
	}
	file, err := logging.OpenRotating(l.path, CapBytes, logging.DefaultBackups)
	if err != nil {
		return false, fmt.Errorf("rejoin the stdio log %q another daemon rolled: %w", l.path, err)
	}
	retired := l.file
	l.file = file
	if err := retired.Close(); err != nil {
		return true, fmt.Errorf("let go of the rolled stdio log %q: %w", l.path, err)
	}
	return true, nil
}

func (l *stdioLog) close() error {
	if err := l.file.Close(); err != nil {
		return fmt.Errorf("close the stdio log %q: %w", l.path, err)
	}
	return nil
}
