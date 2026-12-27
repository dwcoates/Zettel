package repofiles

import (
	"io/fs"
	"os"
	"path/filepath"
	"sync"

	"zettel/testrun/testenv"
)

// kept is what this process has read of the checkout.
var kept readings

// readings keeps every listing and file read of the checkout, by absolute
// path. A failed read is kept too: the checkout does not change while a unit
// runs, so a second read would fail the same way.
type readings struct {
	dirs, files sync.Map
}

// listDir is os.ReadDir, read once for a directory of the checkout.
func (r *readings) listDir(list testenv.IgnoredList, dir string) ([]os.DirEntry, error) {
	return once(&r.dirs, list, dir, os.ReadDir)
}

// readFile is os.ReadFile, read once for a file of the checkout.
func (r *readings) readFile(list testenv.IgnoredList, path string) ([]byte, error) {
	return once(&r.files, list, path, os.ReadFile)
}

// once answers read(path), keeping the answer in answers when path lies in the
// checkout. Scans asking for one path at the same time wait for one read.
func once[T any](answers *sync.Map, list testenv.IgnoredList, path string, read func(string) (T, error)) (T, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		var none T
		return none, err
	}
	if _, inside := insideCheckout(list, abs); !inside {
		return read(path)
	}
	answer, ok := answers.Load(abs)
	if !ok {
		answer, _ = answers.LoadOrStore(abs, sync.OnceValues(func() (T, error) { return read(abs) }))
	}
	return answer.(func() (T, error))()
}

// walk is filepath.WalkDir listing each directory through list, so a walk of
// a tree already walked lists nothing again.
func walk(root string, list func(dir string) ([]os.DirEntry, error), fn fs.WalkDirFunc) error {
	info, err := os.Lstat(root)
	if err != nil {
		err = fn(root, nil, err)
	} else {
		err = walkEntry(root, fs.FileInfoToDirEntry(info), list, fn)
	}
	if err == filepath.SkipDir || err == filepath.SkipAll {
		return nil
	}
	return err
}

// walkEntry visits path and, when it is a directory, everything beneath it, as
// filepath.WalkDir does: a directory that cannot be listed is handed to fn a
// second time with the failure.
func walkEntry(path string, d fs.DirEntry, list func(dir string) ([]os.DirEntry, error), fn fs.WalkDirFunc) error {
	if err := fn(path, d, nil); err != nil || !d.IsDir() {
		if err == filepath.SkipDir && d.IsDir() {
			return nil
		}
		return err
	}
	entries, err := list(path)
	if err != nil {
		if err = fn(path, d, err); err != nil {
			if err == filepath.SkipDir && d.IsDir() {
				return nil
			}
			return err
		}
	}
	for _, entry := range entries {
		if err := walkEntry(filepath.Join(path, entry.Name()), entry, list, fn); err != nil {
			if err == filepath.SkipDir {
				break
			}
			return err
		}
	}
	return nil
}
