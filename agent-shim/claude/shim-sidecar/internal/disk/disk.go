// Package disk is the questions this process asks the filesystem about what it
// keeps between looks, behind one seam: production asks OS, and a suite hands
// its subject a disktest.Watched, which counts the questions and can refuse
// one without a real file table filling up.
package disk

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
)

// FS is every question asked.
type FS interface {
	// Stat follows symlinks, as os.Stat does.
	Stat(path string) (fs.FileInfo, error)
	// ReadDir lists a directory sorted by name. An entry's type comes from the
	// listing itself.
	ReadDir(path string) ([]fs.DirEntry, error)
	// ReadNames lists a directory's names alone, sorted: no entry of it is
	// stat'ed or opened, whatever the filesystem.
	ReadNames(path string) ([]string, error)
	ReadFile(path string) ([]byte, error)
	Open(path string) (fs.File, error)
	// EvalSymlinks answers the path with every symlink on it resolved, as
	// filepath.EvalSymlinks does.
	EvalSymlinks(path string) (string, error)
}

// OS answers from the machine's own filesystem.
type OS struct{}

func (OS) Stat(path string) (fs.FileInfo, error)      { return os.Stat(path) }
func (OS) ReadDir(path string) ([]fs.DirEntry, error) { return os.ReadDir(path) }
func (OS) ReadFile(path string) ([]byte, error)       { return os.ReadFile(path) }
func (OS) Open(path string) (fs.File, error)          { return os.Open(path) }
func (OS) EvalSymlinks(path string) (string, error)   { return filepath.EvalSymlinks(path) }

func (OS) ReadNames(path string) ([]string, error) {
	dir, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	return names, nil
}

// Gone reports an error that says nothing is at the path, an ancestor that is
// no directory included. Every other error says only that the question could
// not be answered, which is never read as an absence.
func Gone(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

// NoDir reports that a Stat's answer says no directory is at the path: nothing
// is there, or something that is no directory. A stat that failed for any other
// reason says neither.
func NoDir(info fs.FileInfo, err error) bool {
	return Gone(err) || err == nil && !info.IsDir()
}
