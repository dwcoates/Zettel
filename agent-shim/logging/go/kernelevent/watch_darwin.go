package kernelevent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// Watch reports changes under the paths added to it: an entry made, removed
// or renamed in a directory (never a write to a file inside it), and a file
// written, grown, changed, removed or renamed, or whose flock(2) was let go. It
// is a kqueue holding one EVFILT_VNODE registration per Add.
//
// A WATCHED FILE IS AN INODE, NOT A NAME. A file removed and made again under
// the same name is a new inode the old registration never sees; Refresh finds
// what a path names now.
type Watch struct {
	kq   int
	regs map[int]*Registration
	// shared says registrations are added and dropped while the queue is waited
	// on (PathSet), so a report may be of one dropped since the kernel made it.
	shared bool
}

// report is one change as the kernel reports it, before it is matched to its
// registration.
type report = unix.Kevent_t

// Registration is one file or directory a Watch reports.
type Registration struct {
	// fd is the descriptor the kernel's registration hangs off. IT HOLDS THE
	// INODE: while it is open the kernel gives the inode's number to no other
	// file, so a path whose device and inode are this registration's names
	// this very file.
	fd  int
	dev int32
	ino uint64
	dir bool
	// revoked is a file the kernel took away (its volume unmounted): nothing
	// more is reported of it.
	revoked bool
	// paused is a registration the kernel reports nothing of until resume.
	paused bool
}

// vnodeChanges is every vnode change a Watch reports, and namesKept those of
// a file that leave every name as it was.
//
// NOTE_FUNLOCK IS A flock(2) LET GO, however its holder let it go: by unlocking,
// by closing the file or by dying. The kernel posts it once the lock is free
// (XNU, VNOP_ADVLOCK), so a lock asked about on the report answers as it is. A
// lock TAKEN raises nothing.
const (
	vnodeChanges = unix.NOTE_WRITE | unix.NOTE_EXTEND | unix.NOTE_ATTRIB | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE | unix.NOTE_LINK | unix.NOTE_FUNLOCK
	namesKept    = unix.NOTE_WRITE | unix.NOTE_EXTEND | unix.NOTE_FUNLOCK
)

// NewWatch answers a Watch with nothing added to it.
func NewWatch() (*Watch, error) {
	kq, err := newQueue()
	if err != nil {
		return nil, err
	}
	if err := addContextEnd(kq); err != nil {
		unix.Close(kq)
		return nil, err
	}
	return &Watch{kq: kq, regs: map[int]*Registration{}}, nil
}

// Add watches what PATH names now. A path that does not exist is refused with
// an error wrapping fs.ErrNotExist, one the kernel cannot watch (a unix socket:
// open(2) refuses it EOPNOTSUPP) with one wrapping ErrUnwatchable, and a
// symlink being replaced under the open with one wrapping ErrLinkReplaced;
// its directory is what reports each of them made, removed or replaced.
// Any other refusal states what the kernel had at PATH (openError).
func (w *Watch) Add(path string) (*Registration, error) {
	fd, err := unix.Open(path, unix.O_EVTONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, openError(path, err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("stat the watched %s: %w", path, err)
	}
	change := unix.Kevent_t{Ident: uint64(fd), Filter: unix.EVFILT_VNODE, Flags: unix.EV_ADD | unix.EV_CLEAR, Fflags: vnodeChanges}
	if _, err := unix.Kevent(w.kq, []unix.Kevent_t{change}, nil, nil); err != nil {
		unix.Close(fd)
		return nil, fmt.Errorf("register a watch on %s: %w", path, refusal(path, err))
	}
	reg := &Registration{fd: fd, dev: st.Dev, ino: st.Ino, dir: st.Mode&unix.S_IFMT == unix.S_IFDIR}
	w.regs[fd] = reg
	return reg, nil
}

// Refresh answers the registration of what PATH names now: HELD itself, with
// nothing opened, while PATH still names HELD's file, and a new one (Add, on
// Add's errors) once it names another. HELD may be nil, and is never dropped.
func (w *Watch) Refresh(path string, held *Registration) (*Registration, error) {
	if held != nil && !held.revoked {
		var st unix.Stat_t
		if err := unix.Stat(path, &st); err == nil && st.Dev == held.dev && st.Ino == held.ino {
			return held, nil
		}
	}
	return w.Add(path)
}

// Drop ends one registration.
func (w *Watch) Drop(reg *Registration) {
	delete(w.regs, reg.fd)
	unix.Close(reg.fd)
}

// openError is Add's error for PATH, which open(2) refused with ERR.
//
// A SYMLINK RENAMED OVER WHILE open(2) RESOLVES IT IS REFUSED EINVAL. Darwin
// answers so whenever the link is replaced mid-resolution, as the daemon
// replaces a workspace's canonical log link (dlog.replaceLink renames a fresh
// link onto it). The link is not missing and not broken: its directory reports
// the rename, and the next watch opens the new link.
//
// ANY OTHER REFUSAL STATES WHAT THE KERNEL HAD AT PATH (refusal): its errno by
// name, and the path's own entry and, for a link, its target's, so a refusal
// nobody has explained yet carries its cause into the failure reporting it.
func openError(path string, err error) error {
	switch {
	case errors.Is(err, unix.EOPNOTSUPP):
		err = ErrUnwatchable
	case errors.Is(err, unix.ENOENT):
	case errors.Is(err, unix.EINVAL) && isSymlink(path):
		err = ErrLinkReplaced
	default:
		err = refusal(path, err)
	}
	return &os.PathError{Op: "watch", Path: path, Err: err}
}

// isSymlink answers whether PATH is a symlink now.
func isSymlink(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}

// refusal is ERR, still matching its errno, stating the errno by name and
// what PATH was when the kernel refused it: the entry itself (lstat) and, for
// a link, where it points and what is there (stat).
func refusal(path string, err error) error {
	errno := "no errno"
	var e unix.Errno
	if errors.As(err, &e) {
		errno = fmt.Sprintf("%s(%d)", unix.ErrnoName(e), int(e))
	}
	entry, lerr := os.Lstat(path)
	if lerr != nil {
		return fmt.Errorf("%w [%s; lstat: %v]", err, errno, lerr)
	}
	described := fmt.Sprintf("%s; entry: %s", errno, describeEntry(entry))
	if entry.Mode()&fs.ModeSymlink != 0 {
		target, rerr := os.Readlink(path)
		if rerr != nil {
			described += fmt.Sprintf("; readlink: %v", rerr)
		} else {
			described += fmt.Sprintf("; link to %q", target)
		}
		if info, serr := os.Stat(path); serr != nil {
			described += fmt.Sprintf("; target: %v", serr)
		} else {
			described += "; target: " + describeEntry(info)
		}
	}
	return fmt.Errorf("%w [%s]", err, described)
}

// describeEntry states a file's type, permissions, size, device and inode.
func describeEntry(info fs.FileInfo) string {
	out := fmt.Sprintf("type=%s perm=%v size=%d", fileType(info.Mode()), info.Mode().Perm(), info.Size())
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		out += fmt.Sprintf(" dev=%d ino=%d", st.Dev, st.Ino)
	}
	return out
}

// fileType names a mode's file type.
func fileType(mode fs.FileMode) string {
	switch {
	case mode.IsRegular():
		return "file"
	case mode.IsDir():
		return "dir"
	case mode&fs.ModeSymlink != 0:
		return "symlink"
	case mode&fs.ModeNamedPipe != 0:
		return "fifo"
	case mode&fs.ModeSocket != 0:
		return "socket"
	case mode&fs.ModeDevice != 0:
		return "device"
	}
	return mode.Type().String()
}

// pause stops REG's reports until resume, and answers whether REG still stands.
func (w *Watch) pause(reg *Registration) (held bool, err error) {
	if err := w.set(reg, unix.EV_DISABLE); err != nil {
		return true, fmt.Errorf("pause a watch: %w", err)
	}
	reg.paused = true
	return true, nil
}

// resume starts REG's reports again after a pause.
func (w *Watch) resume(reg *Registration) error {
	if !reg.paused {
		return nil
	}
	if err := w.set(reg, unix.EV_ENABLE); err != nil {
		return fmt.Errorf("resume a watch: %w", err)
	}
	reg.paused = false
	return nil
}

// set gives REG's standing registration FLAGS.
func (w *Watch) set(reg *Registration, flags uint16) error {
	change := unix.Kevent_t{Ident: uint64(reg.fd), Filter: unix.EVFILT_VNODE, Flags: flags, Fflags: vnodeChanges}
	_, err := unix.Kevent(w.kq, []unix.Kevent_t{change}, nil, nil)
	return err
}

// Wait blocks until a change has been reported since the last Wait, or ctx
// ends, and answers every change already pending, so the next Wait waits for
// a new one. A change pending when ctx ends is answered, and the next Wait
// answers the context's error.
func (w *Watch) Wait(ctx context.Context) ([]Event, error) {
	reports, err := w.await(ctx)
	if err != nil {
		return nil, err
	}
	return w.eventsOf(reports)
}

// await is Wait's blocking half: it touches no registration, so they may be
// added and dropped meanwhile.
func (w *Watch) await(ctx context.Context) ([]report, error) {
	return awaitPending(ctx, w.kq)
}

// eventsOf is what REPORTS say of this watch's registrations.
func (w *Watch) eventsOf(reports []report) ([]Event, error) {
	events := make([]Event, 0, len(reports))
	for _, r := range reports {
		reg, held := w.regs[int(r.Ident)]
		if !held {
			if w.shared {
				// Dropped since the kernel reported it. Had its descriptor been
				// given out again meanwhile, the report would be of the file that
				// has it now: a change that did not happen, which costs a caller
				// one look.
				continue
			}
			// A registration leaves the queue with its descriptor (Drop), so
			// nothing is reported of one no longer held.
			return nil, fmt.Errorf("kernelevent: the kernel reported descriptor %d, which this watch does not hold", r.Ident)
		}
		if r.Fflags&unix.NOTE_REVOKE != 0 {
			reg.revoked = true
		}
		events = append(events, Event{Reg: reg, Names: reg.dir || r.Fflags&^namesKept != 0})
	}
	return events, nil
}

// Close releases every registration.
func (w *Watch) Close() {
	for fd := range w.regs {
		unix.Close(fd)
	}
	unix.Close(w.kq)
}
