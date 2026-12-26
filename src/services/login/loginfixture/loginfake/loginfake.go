// Package loginfake is a scripted pty manager for tests of the Login service's
// server and of its client. It is apart from loginfixture, which imports the
// server, so the server's own tests can take it without an import cycle.
package loginfake

import (
	"context"
	"slices"
	"sync"

	"zettel/services/login/internal/loginpty"
)

// Manager answers each verb with the error or output it is scripted with, and
// records what it was asked.
type Manager struct {
	OpenErr  error
	SendErr  error
	CloseErr error
	WatchErr error
	WatchOut chan loginpty.Output

	mu      sync.Mutex
	opened  []string
	closed  []string
	keys    []string
	resizes []loginpty.Resize
}

var _ loginpty.Manager = (*Manager)(nil)

// Open records dir.
func (f *Manager) Open(_ context.Context, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.opened = append(f.opened, dir)
	return f.OpenErr
}

// Watch answers the scripted output.
func (f *Manager) Watch(context.Context, string) (<-chan loginpty.Output, error) {
	if f.WatchErr != nil {
		return nil, f.WatchErr
	}
	return f.WatchOut, nil
}

// SendKeystrokes records "dir:data".
func (f *Manager) SendKeystrokes(_ context.Context, dir string, data []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, dir+":"+string(data))
	return f.SendErr
}

// SendResize records size.
func (f *Manager) SendResize(_ context.Context, _ string, size loginpty.Resize) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.resizes = append(f.resizes, size)
	return f.SendErr
}

// Close records dir.
func (f *Manager) Close(_ context.Context, dir string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = append(f.closed, dir)
	return f.CloseErr
}

// CloseAll does nothing.
func (f *Manager) CloseAll(context.Context) {}

// Opened answers the roots Open was asked for, in order.
func (f *Manager) Opened() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.opened)
}

// Closed answers the roots Close was asked for, in order.
func (f *Manager) Closed() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.closed)
}

// Keys answers each keystroke write as "dir:data", in order.
func (f *Manager) Keys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.keys)
}

// Resizes answers each geometry change, in order.
func (f *Manager) Resizes() []loginpty.Resize {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.resizes)
}
