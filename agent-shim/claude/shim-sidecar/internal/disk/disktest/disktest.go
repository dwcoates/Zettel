// Package disktest is the disk the suites hand a subject that keeps what it
// read: every question is counted, any of them can be refused, and any path's
// stat can be frozen, which is what a filesystem whose clock did not tick
// between two changes looks like.
package disktest

import (
	"io/fs"
	"testing"
	"time"

	"zettel/shim-claude-sidecar/internal/disk"
)

// Watched is the machine's own disk, watched. It is not safe for concurrent
// use, as its subjects are not.
type Watched struct {
	// Statted, Listed and Read are the paths asked about, in order, since the
	// last Forget. Read holds a file opened as well as one read whole, and
	// Followed the paths whose symlinks were resolved.
	Statted, Listed, Read, Followed []string
	// RefuseStat, RefuseList, RefuseRead and RefuseFollow answer a path's
	// question with this error instead.
	RefuseStat, RefuseList, RefuseRead, RefuseFollow map[string]error
	// Frozen answers a path's Stat with this instead of the disk's own.
	Frozen map[string]fs.FileInfo

	real disk.OS
}

// Watch is a Watched that refuses nothing.
func Watch() *Watched {
	return &Watched{
		RefuseStat: map[string]error{}, RefuseList: map[string]error{}, RefuseRead: map[string]error{}, RefuseFollow: map[string]error{},
		Frozen: map[string]fs.FileInfo{},
	}
}

// Settled is a clock far enough past anything a test writes that every stamp
// is trusted, so what a look finds it finds by a stamp that moved and by
// nothing else.
func Settled() time.Time { return time.Now().Add(time.Hour) }

// Freeze pins a path's stat to what it is now and answers a clock a
// millisecond past its last change, inside one tick of any filesystem.
func (w *Watched) Freeze(t testing.TB, path string) func() time.Time {
	t.Helper()
	info, err := w.real.Stat(path)
	if err != nil {
		t.Fatalf("freezing %s: %v", path, err)
	}
	w.Frozen[path] = info
	return func() time.Time { return info.ModTime().Add(time.Millisecond) }
}

// Forget starts the counts again.
func (w *Watched) Forget() { w.Statted, w.Listed, w.Read, w.Followed = nil, nil, nil, nil }

func (w *Watched) Stat(path string) (fs.FileInfo, error) {
	w.Statted = append(w.Statted, path)
	if err := refusal(w.RefuseStat, "stat", path); err != nil {
		return nil, err
	}
	if info := w.Frozen[path]; info != nil {
		return info, nil
	}
	return w.real.Stat(path)
}

func (w *Watched) ReadDir(path string) ([]fs.DirEntry, error) {
	w.Listed = append(w.Listed, path)
	if err := refusal(w.RefuseList, "open", path); err != nil {
		return nil, err
	}
	return w.real.ReadDir(path)
}

func (w *Watched) ReadNames(path string) ([]string, error) {
	w.Listed = append(w.Listed, path)
	if err := refusal(w.RefuseList, "open", path); err != nil {
		return nil, err
	}
	return w.real.ReadNames(path)
}

func (w *Watched) ReadFile(path string) ([]byte, error) {
	w.Read = append(w.Read, path)
	if err := refusal(w.RefuseRead, "open", path); err != nil {
		return nil, err
	}
	return w.real.ReadFile(path)
}

func (w *Watched) Open(path string) (fs.File, error) {
	w.Read = append(w.Read, path)
	if err := refusal(w.RefuseRead, "open", path); err != nil {
		return nil, err
	}
	return w.real.Open(path)
}

func (w *Watched) EvalSymlinks(path string) (string, error) {
	w.Followed = append(w.Followed, path)
	if err := refusal(w.RefuseFollow, "lstat", path); err != nil {
		return "", err
	}
	return w.real.EvalSymlinks(path)
}

// refusal is the error the operating system would have answered.
func refusal(refused map[string]error, op, path string) error {
	if err := refused[path]; err != nil {
		return &fs.PathError{Op: op, Path: path, Err: err}
	}
	return nil
}
