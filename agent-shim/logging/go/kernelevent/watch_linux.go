package kernelevent

import (
	"context"
	"errors"
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

// Watch reports changes under the paths added to it: an entry made, removed
// or renamed in a directory, and a file written, changed, removed or renamed.
// It is an inotify instance holding one watch per file or directory.
//
// A WATCHED FILE IS AN INODE, NOT A NAME. A file removed and made again under
// the same name is a new inode the old watch never sees; Refresh finds what a
// path names now.
type Watch struct {
	fd   int
	regs map[int32]*Registration
	// shared says registrations are added and dropped while the kernel is waited
	// on (PathSet). A report of one dropped since is passed over either way.
	shared bool
}

// report is one change as the kernel reports it, before it is matched to its
// registration.
type report = inotifyRecord

// Registration is one file or directory a Watch reports. THE KERNEL KEEPS ONE
// WATCH PER INODE, so every path that names one file shares its Registration.
type Registration struct {
	wd   int32
	dir  bool
	adds int
}

// A directory's watch reports its ENTRIES only, as a kqueue vnode watch on a
// directory does: inotify would also report every write to a file inside it,
// so a watcher that writes a file of its own there would wake itself.
//
// INOTIFY HAS NO REPORT OF A LOCK LET GO, as kqueue's NOTE_FUNLOCK is. What it
// has is IN_CLOSE_WRITE, the last close of a file opened for writing, which is
// how a flock(2) ends when its holder closes the file or dies. That report comes
// JUST BEFORE THE LOCK IS FREE (__fput raises it, then removes the locks), so a
// lock asked about on it may still answer that it is held. A holder that unlocks
// and keeps its file open, or that opened it only to read, reports nothing here.
const (
	dirChanges  = unix.IN_CREATE | unix.IN_DELETE | unix.IN_MOVED_FROM | unix.IN_MOVED_TO | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF
	fileChanges = unix.IN_MODIFY | unix.IN_ATTRIB | unix.IN_CLOSE_WRITE | unix.IN_DELETE_SELF | unix.IN_MOVE_SELF
	// namesKept are a file's changes that leave every name as it was.
	namesKept = unix.IN_MODIFY | unix.IN_CLOSE_WRITE
)

// NewWatch answers a Watch with nothing added to it.
func NewWatch() (*Watch, error) {
	fd, err := unix.InotifyInit1(unix.IN_CLOEXEC | unix.IN_NONBLOCK)
	if err != nil {
		return nil, fmt.Errorf("inotify_init1: %w", err)
	}
	return &Watch{fd: fd, regs: map[int32]*Registration{}}, nil
}

// Add watches what PATH names now. A path that does not exist is refused with
// an error wrapping fs.ErrNotExist.
func (w *Watch) Add(path string) (*Registration, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, &os.PathError{Op: "watch", Path: path, Err: err}
	}
	mask := uint32(fileChanges)
	if info.IsDir() {
		mask = dirChanges
	}
	wd, err := unix.InotifyAddWatch(w.fd, path, mask)
	if err != nil {
		return nil, &os.PathError{Op: "watch", Path: path, Err: err}
	}
	reg, held := w.regs[int32(wd)]
	if !held {
		reg = &Registration{wd: int32(wd)}
		w.regs[reg.wd] = reg
	}
	reg.dir = info.IsDir()
	reg.adds++
	return reg, nil
}

// Refresh answers the registration of what PATH names now: HELD itself while
// PATH still names HELD's file, and another (on Add's errors) once it does
// not. HELD may be nil, and is never dropped.
//
// THE KERNEL ITSELF SAYS WHETHER THE FILE IS THE SAME: a watch added on an
// inode already watched answers the standing watch's descriptor, and a
// descriptor is never given twice, so an inode number used again is no
// disguise.
func (w *Watch) Refresh(path string, held *Registration) (*Registration, error) {
	reg, err := w.Add(path)
	if err == nil && reg == held {
		reg.adds--
	}
	return reg, err
}

// Drop ends one Add's hold on a registration, and the watch with the last.
func (w *Watch) Drop(reg *Registration) {
	reg.adds--
	if reg.adds > 0 || w.regs[reg.wd] != reg {
		return
	}
	delete(w.regs, reg.wd)
	_, _ = unix.InotifyRmWatch(w.fd, uint32(reg.wd))
}

// pause stops REG's reports, and answers whether REG still stands: it does not,
// since a watch taken again costs no descriptor and the kernel has no way to
// silence one.
func (w *Watch) pause(reg *Registration) (held bool, err error) {
	w.Drop(reg)
	return false, nil
}

// resume starts REG's reports again after a pause, which left none standing.
func (w *Watch) resume(*Registration) error { return nil }

// Wait blocks until a change has been reported since the last Wait, or ctx
// ends, and answers every change already pending, so the next Wait waits for
// a new one.
func (w *Watch) Wait(ctx context.Context) ([]Event, error) {
	for {
		reports, err := w.await(ctx)
		if err != nil {
			return nil, err
		}
		if events, err := w.eventsOf(reports); err != nil || len(events) > 0 {
			return events, err
		}
	}
}

// await is Wait's blocking half: it touches no registration, so they may be
// added and dropped meanwhile.
func (w *Watch) await(ctx context.Context) ([]report, error) {
	if err := awaitReadable(ctx, w.fd); err != nil {
		return nil, err
	}
	buf := make([]byte, 64*1024)
	var reports []report
	for {
		n, err := unix.Read(w.fd, buf)
		if errors.Is(err, unix.EAGAIN) {
			return reports, nil
		}
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("take the pending changes: %w", err)
		}
		records, err := parseInotify(buf[:n])
		if err != nil {
			return nil, err
		}
		reports = append(reports, records...)
	}
}

// eventsOf is what REPORTS say of this watch's registrations.
func (w *Watch) eventsOf(reports []report) ([]Event, error) {
	var events []Event
	for _, r := range reports {
		if r.mask&unix.IN_Q_OVERFLOW != 0 {
			// THE KERNEL DROPPED REPORTS, of which it does not say, so every
			// registration may have changed in any way.
			for _, reg := range w.regs {
				events = append(events, Event{Reg: reg, Names: true})
			}
			continue
		}
		reg, held := w.regs[r.wd]
		if !held {
			// Reported before its Drop, or the kernel's last word on a watch
			// (IN_IGNORED) after it.
			continue
		}
		if r.mask&unix.IN_IGNORED != 0 {
			// The inode is gone and the kernel ended its watch.
			delete(w.regs, r.wd)
		}
		events = append(events, Event{Reg: reg, Names: reg.dir || r.mask&^namesKept != 0})
	}
	return events, nil
}

// Close releases the instance and every watch on it.
func (w *Watch) Close() {
	unix.Close(w.fd)
}
