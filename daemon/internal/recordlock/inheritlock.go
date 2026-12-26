package recordlock

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
)

// Inheritable is a held lock a child process can be handed: whoever holds a
// copy of File holds the lock, and the kernel frees it when the last copy
// closes. So a lock handed to a child and let go here lasts until that child
// and everything it started have ended, whatever becomes of this process.
//
// A FLOCK, NEVER A RECORD LOCK, for exactly what the package's own account
// above holds against one: an flock belongs to the open file, which a child
// inherits, and a record lock to the process, which it does not.
type Inheritable struct{ f *os.File }

// HoldInheritable waits until this process holds the lock file at PATH, making
// it and its directory when they are absent. A nil lock with no error says CTX ended first. standBy,
// once, is told the lock is held elsewhere and the wait begins.
func HoldInheritable(ctx context.Context, path string, standBy func()) (*Inheritable, error) {
	f, err := openInheritable(path)
	if err != nil {
		return nil, err
	}
	held, err := awaitFlock(ctx, f, standBy)
	if err != nil {
		return nil, fmt.Errorf("recordlock: lock %q: %w", path, err)
	}
	if !held {
		return nil, nil
	}
	return &Inheritable{f: f}, nil
}

// TryHoldInheritable is HoldInheritable with no wait: a nil lock with no error
// says it is held elsewhere.
func TryHoldInheritable(path string) (*Inheritable, error) {
	f, err := openInheritable(path)
	if err != nil {
		return nil, err
	}
	held, err := tryFlock(f)
	if held {
		return &Inheritable{f: f}, nil
	}
	_ = f.Close()
	if err != nil {
		return nil, fmt.Errorf("recordlock: lock %q: %w", path, err)
	}
	return nil, nil
}

// openInheritable opens the lock file at PATH, its directory made first.
func openInheritable(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("recordlock: creating the lock directory %s: %w", filepath.Dir(path), err)
	}
	f, err := OpenFile(path)
	if err != nil {
		return nil, fmt.Errorf("recordlock: open the lock file: %w", err)
	}
	return f, nil
}

// File is what a child is handed to hold the lock (exec.Cmd.ExtraFiles).
func (l *Inheritable) File() *os.File { return l.f }

// LetGo gives up this process's copy, which frees the lock unless a child was
// handed one. It never unlocks: that would free it under the child as well.
// Letting go again does nothing.
func (l *Inheritable) LetGo() { _ = l.f.Close() }
