package recordlock

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"syscall"

	"zettel/daemon/internal/inflight"
)

// HoldDirectory waits until this process holds the lock on the standing
// directory DIR, and answers what lets it go; a nil release with no error
// says CTX ended first. standBy, once, is told the lock is held elsewhere and
// the wait begins.
//
// A FLOCK, LIKE HoldInheritable's: a record lock needs a file open for
// writing, which a directory never is. It is for a lock whose holder need
// only be the sole one eventually, since a child forked at the holder's death
// may keep it until that child's exec (the package's own account above): a
// waiter then waits a moment longer, and no two ever hold it. The wait is in
// the kernel, which hands the lock over at the holder's exit, however it ended.
func HoldDirectory(ctx context.Context, dir string, standBy func()) (release func(), err error) {
	f, err := lockDirectory(ctx, dir, standBy)
	if f == nil {
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// TryHoldDirectory is HoldDirectory with no wait: a nil release with no error
// says the lock is held elsewhere.
func TryHoldDirectory(dir string) (release func(), err error) {
	f, err := tryLockDirectory(dir)
	if f == nil {
		return nil, err
	}
	return func() { _ = f.Close() }, nil
}

// HoldMadeDirectory is HoldDirectory for a lock that leaves nothing behind: the
// directory DIR is made for the hold, in a parent that stands, and the answered
// release removes it before it lets the lock go. One a crashed holder left is
// taken as it is. A release that could not remove the directory answers why;
// the lock is let go all the same.
//
// ONLY THE DIRECTORY AT DIR IS EVER HELD. A waiter opened the directory its
// holder then removed, so the lock it is handed is of a directory nobody else
// will ever find: it is let go, and the one that stands now is waited for.
func HoldMadeDirectory(ctx context.Context, dir string, standBy func()) (release func() error, err error) {
	standBy = sync.OnceFunc(standBy)
	return holdMade(dir, func() (*os.File, error) { return lockDirectory(ctx, dir, standBy) })
}

// TryHoldMadeDirectory is HoldMadeDirectory with no wait: a nil release with no
// error says the lock is held elsewhere.
func TryHoldMadeDirectory(dir string) (release func() error, err error) {
	return holdMade(dir, func() (*os.File, error) { return tryLockDirectory(dir) })
}

// holdMade makes DIR and has LOCK open and lock it, until what LOCK holds is the
// directory that stands at DIR. LOCK answers nil with no error when it holds
// nothing, and so does holdMade.
func holdMade(dir string, lock func() (*os.File, error)) (release func() error, err error) {
	for {
		if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("recordlock: make the directory to lock: %w", err)
		}
		f, err := lock()
		if errors.Is(err, fs.ErrNotExist) {
			// Its holder removed it between the two steps above.
			continue
		}
		if f == nil {
			return nil, err
		}
		stands, err := standsAt(f, dir)
		if err != nil {
			_ = f.Close()
			return nil, err
		}
		if !stands {
			_ = f.Close()
			continue
		}
		return func() error {
			defer func() { _ = f.Close() }()
			if err := os.Remove(dir); err != nil {
				return fmt.Errorf("recordlock: remove the held directory: %w", err)
			}
			return nil
		}, nil
	}
}

// standsAt reports whether F is the directory that stands at DIR now.
func standsAt(f *os.File, dir string) (bool, error) {
	held, err := f.Stat()
	if err != nil {
		return false, fmt.Errorf("recordlock: stat the held directory: %w", err)
	}
	now, err := os.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("recordlock: stat the directory to lock: %w", err)
	}
	return os.SameFile(held, now), nil
}

// lockDirectory opens DIR and waits until this process holds its lock,
// answering the open directory whose close lets the lock go, or nil with no
// error once CTX ended.
func lockDirectory(ctx context.Context, dir string, standBy func()) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("recordlock: open the directory to lock: %w", err)
	}
	held, err := awaitTake(ctx, f, standBy)
	if err != nil {
		return nil, fmt.Errorf("recordlock: lock the directory %q: %w", dir, err)
	}
	if !held {
		return nil, nil
	}
	return f, nil
}

// tryLockDirectory is lockDirectory with no wait: nil with no error says the lock
// is held elsewhere.
func tryLockDirectory(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, fmt.Errorf("recordlock: open the directory to lock: %w", err)
	}
	held, err := tryTake(f)
	if held {
		return f, nil
	}
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("recordlock: lock the directory %q: %w", dir, err)
	}
	return nil, nil
}

// tryTake takes F's flock if it is free, answering false when it is held
// elsewhere.
func tryTake(f *os.File) (bool, error) {
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	return err == nil, err
}

// awaitTake waits until F's flock is held, answering false when CTX ended
// first. standBy, once, is told the lock is held elsewhere and the wait begins.
// F is closed unless the lock is held.
func awaitTake(ctx context.Context, f *os.File, standBy func()) (bool, error) {
	held, err := tryTake(f)
	if err != nil {
		_ = f.Close()
		return false, err
	}
	if held {
		return true, nil
	}
	standBy()
	taken := make(chan error, 1)
	// A BLOCKED FLOCK CANNOT BE INTERRUPTED: a wait CTX ends leaves it
	// pending, and whatever it takes then is let go at once.
	inflight.Standing(func() {
		for {
			err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			taken <- err
			return
		}
	})
	select {
	case err := <-taken:
		if err != nil {
			_ = f.Close()
			return false, fmt.Errorf("wait for the lock: %w", err)
		}
		return true, nil
	case <-ctx.Done():
		inflight.Standing(func() {
			<-taken
			_ = f.Close()
		})
		return false, nil
	}
}
