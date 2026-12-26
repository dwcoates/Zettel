package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"zettel/shim-store/internal/logging"
)

// rewritefiles.go: the files a rewrite of the database keeps beside it, and
// the few operations on them the swap is built from (rewrite.go).

const (
	// rewriteSuffix names the second file while it is written.
	rewriteSuffix = ".rewrite"
	// rewriteAttemptSuffix names the marker of a rewrite that has begun and has
	// neither finished nor been stopped in order. Its modification time is when
	// that rewrite began, and it holds nothing.
	rewriteAttemptSuffix = ".rewrite-attempt"
	// keptFileSuffix names the file as it was before the last rewrite.
	keptFileSuffix = ".before-rewrite"
)

// sqliteSiblings are the files SQLite keeps beside a database.
var sqliteSiblings = []string{"-wal", "-shm", "-journal"}

// rewriteFiles are the file operations of a rewrite, as fields so a test can
// make one fail or read the order they came in.
type rewriteFiles struct {
	// flush makes what is written to a file, or a directory's entries, survive a
	// power cut.
	flush func(*os.File) error
	// sync is the flush of the database file beside the writer (syncDatabaseFile).
	sync func(*os.File) error
	link func(oldname, newname string) error
	// rename puts the second file under the live one's name.
	rename func(oldpath, newpath string) error
	remove func(string) error
	// free is how many bytes the volume holding a directory has left for this
	// process.
	free func(dir string) (int64, error)
}

// fullFlush is (*os.File).Sync, which on macOS asks for F_FULLFSYNC: an
// ordinary fsync there leaves the bytes in the drive's own cache.
var fullFlush = (*os.File).Sync

// realRewriteFiles are the operations of a store. A store that skips SQLite's
// forced flushes, which only a test run may ask for, skips these too.
func realRewriteFiles(unsynced bool) rewriteFiles {
	files := rewriteFiles{flush: fullFlush, sync: fullFlush, link: os.Link, rename: os.Rename, remove: os.Remove, free: freeBytes}
	if unsynced {
		files.flush = func(*os.File) error { return nil }
		files.sync = files.flush
	}
	return files
}

// freeBytes answers how much of dir's volume an unprivileged process may fill.
func freeBytes(dir string) (int64, error) {
	var stat syscall.Statfs_t
	if err := syscall.Statfs(dir, &stat); err != nil {
		return 0, fmt.Errorf("reading the free space of the volume holding %q: %w", dir, err)
	}
	return int64(stat.Bavail) * int64(stat.Bsize), nil //nolint:unconvert // the fields' types differ by platform
}

// flushDir makes the names in path's directory survive a power cut.
func (f rewriteFiles) flushDir(path string) error {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return fmt.Errorf("opening the directory of %q to flush it: %w", path, err)
	}
	if err := f.flush(dir); err != nil {
		return errors.Join(fmt.Errorf("flushing the directory of %q: %w", path, err), dir.Close())
	}
	return dir.Close()
}

// removeIfThere removes a file that may be gone already.
func (f rewriteFiles) removeIfThere(path string) error {
	if err := f.remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// fileAge is how long ago path was last written, by now, and whether there is
// such a file.
func fileAge(path string, now int64) (time.Duration, bool, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return time.Duration(now-info.ModTime().UnixMilli()) * time.Millisecond, true, nil
}

// errSecondFileAlone is a missing or empty database beside the second file of a rewrite
// that did not finish. That file may be whole or half written, and only a person
// can say whether the database is somewhere else.
var errSecondFileAlone = errors.New("the second file of an unfinished rewrite may hold only a part of the records: put the database back, or remove that file too to start with an empty database")

// clearRewriteLeftovers removes what a rewrite left behind when the store
// before this one died in it: the second file, which never got the live name,
// and the live file's second name, when the store died between giving it and
// the rename.
//
// THE CALLER HOLDS THE STORE'S LOCK ON THE DATABASE, or another store could be
// writing the file this removes. A file kept from a finished rewrite is another
// file than the live one and is left alone.
func clearRewriteLeftovers(path string, log *logging.Logger, files rewriteFiles) error {
	base := logging.Fields{Operation: RewriteOperation, DatabasePath: path}
	fail := func(name string, err error) error {
		failed := base
		failed.Level, failed.ErrorCause, failed.Path = "error", err.Error(), name
		log.Log(failed, "clearing what an unfinished rewrite left behind failed: {cause}", logging.Values{"cause": err.Error()})
		return storagef(err, "clearing %q, left by an unfinished rewrite", name)
	}
	look := func(at func(string) (os.FileInfo, error), name string) (os.FileInfo, error) {
		info, err := at(name)
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, fail(name, err)
		}
		return info, nil
	}
	kept, second := path+keptFileSuffix, path+rewriteSuffix
	liveInfo, err := look(os.Lstat, path)
	if err != nil {
		return err
	}
	keptInfo, err := look(os.Lstat, kept)
	if err != nil {
		return err
	}
	// THE LIVE NAME COMES FIRST. No step of a swap leaves it without a whole file, so
	// somebody removed the database. Then the second file may be the one whole copy
	// left, and an empty database made in the live one's place would look healthy
	// when the kept file is deleted. So nothing is deleted.
	database, err := look(os.Stat, path) // what a link at the live name leads to
	if err != nil {
		return err
	}
	if database == nil || database.Size() <= emptyDatabaseBytes {
		if keptInfo != nil {
			return fail(path, fmt.Errorf("the database is missing or empty, and %q is there: %w", kept, errRecordsKept))
		}
		secondInfo, err := look(os.Lstat, second)
		if err != nil {
			return err
		}
		if secondInfo != nil {
			return fail(path, fmt.Errorf("the database is missing or empty, and %q is there: %w", second, errSecondFileAlone))
		}
	}
	for _, name := range append([]string{""}, sqliteSiblings...) {
		leftover := second + name
		info, err := look(os.Lstat, leftover)
		if err != nil {
			return err
		}
		if info == nil {
			continue
		}
		if err := files.remove(leftover); err != nil {
			return fail(leftover, err)
		}
		found := base
		found.Path = leftover
		log.Log(found, "removed the {bytes} bytes a rewrite of the database left unfinished", logging.Values{"bytes": info.Size()})
	}
	if keptInfo == nil || !os.SameFile(keptInfo, liveInfo) {
		return nil
	}
	if err := files.remove(kept); err != nil {
		return fail(kept, err)
	}
	found := base
	found.Path = kept
	log.Log(found, "removed the live database's second name: the rewrite that gave it ended before the swap", nil)
	return nil
}
