package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"zettel/shim-store/internal/logging"
)

// setaside.go: a database this binary cannot serve is renamed, never deleted,
// so that its records can still be read or repaired. Which failures of an open
// lead here is OpenWithOptions' to say.

// setAsideInfix is what a database set aside has after its name, before the
// time. NOTHING DELETES SUCH A FILE BY ITSELF: a person does, once they have
// what they need from it.
const setAsideInfix = ".set-aside-"

// setAsideTime writes the time so that names sort by it and need no escaping.
const setAsideTime = "20060102T150405.000Z"

// setAsideSuffixes are a database's files, the database first. A log or a
// journal is found by the database's name, so each keeps its own ending.
var setAsideSuffixes = []string{"", "-wal", "-shm", "-journal"}

// oldNamesGo is the order in which they lose their old names. The log's index goes
// before the database: SQLite makes it anew from the log, while one left behind
// would be shared by the new database and the one set aside.
var oldNamesGo = []string{"-shm", "", "-wal", "-journal"}

// asideFiles are the file operations of setting a database aside, as fields so a
// test can make one fail.
type asideFiles struct {
	link   func(oldname, newname string) error
	remove func(string) error
	// flush makes a directory's names survive a power cut.
	flush func(*os.File) error
}

// asideFilesFor are the operations of a store. A store that skips SQLite's
// forced flushes, which only a test run may ask for, skips this one too.
func asideFilesFor(opts Options) asideFiles {
	files := asideFiles{link: os.Link, remove: os.Remove, flush: (*os.File).Sync}
	if opts.unsynced {
		files.flush = func(*os.File) error { return nil }
	}
	return files
}

// setAsideDatabase takes the database at path out of the way for cause, and
// records where it is now. An error means that the path is not free, and is
// recorded here too.
func setAsideDatabase(log *logging.Logger, path string, nowMs int64, cause error, files asideFiles) error {
	named := path + setAsideInfix + time.UnixMilli(nowMs).UTC().Format(setAsideTime)
	aside := named
	try := func() (int64, error) {
		// Before anything moves, so that a store killed halfway has said where the
		// database went.
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path},
			"setting the database aside as {set_aside}", logging.Values{"set_aside": aside})
		return files.setAside(path, aside)
	}
	bytes, err := try()
	// The next free name is taken, never a name in use.
	for n := 2; errors.Is(err, errNameTaken); n++ {
		aside = fmt.Sprintf("%s-%d", named, n)
		bytes, err = try()
	}
	if err != nil {
		failed := errors.Join(cause, err)
		log.Log(logging.Fields{Operation: "store.db.open", DatabasePath: path, Level: "error", ErrorCause: failed.Error()},
			"the database cannot be used, and setting it aside as {set_aside} failed, so the store does not start: {cause}",
			logging.Values{"set_aside": aside, "cause": failed.Error()})
		return failed
	}
	// AN ERROR, ALWAYS. A newer version, a schema of somebody else's and a damaged
	// file are none of them a convention, and what they hold is no longer served.
	log.Log(logging.Fields{Operation: "store.db.schema", DatabasePath: path, Table: "schema_meta", Level: "error", ErrorCause: cause.Error()},
		"the database cannot be used by this binary, so it is set aside as {set_aside} ({bytes} bytes) and a new one is created; nothing deletes that file by itself: {cause}",
		logging.Values{"set_aside": aside, "bytes": bytes, "cause": cause.Error()})
	return nil
}

// errNameTaken is a name for the database set aside that a file has already.
// Nothing was changed.
var errNameTaken = errors.New("the name is taken")

// setAside gives the files of the database at path the name aside, and answers
// how many bytes they hold.
//
// EVERY FILE HAS ITS NEW NAME BEFORE ANY LOSES ITS OLD ONE, which a rename of
// each in turn does not give. A database and its log are one database, and SQLite
// deletes a log it finds beside a missing one. So a start that dies between two
// steps leaves the whole set under one of the names, and the next start does the
// rest (clearSetAsideNames, checkLog). A link also refuses a name that is taken
// (errNameTaken), where a rename would replace the file. Like a rename, it copies
// nothing.
//
// THE LOG IS OFTEN IN THE DATABASE ALREADY: the attempt to open it closed its
// connection, and SQLite's last close copies the log into the file and deletes it.
// Of a log that is damaged too, it copies the frames before the damage.
func (f asideFiles) setAside(path, aside string) (bytes int64, err error) {
	var linked []string
	undo := func(cause error) error {
		// The database's own new name goes last, because the next start finds what is
		// left by it (clearSetAsideNames).
		for _, suffix := range slices.Backward(linked) {
			if err := f.remove(aside + suffix); err != nil {
				return errors.Join(cause, fmt.Errorf("taking the new name back: %w", err))
			}
		}
		return cause
	}
	for _, suffix := range setAsideSuffixes {
		info, err := os.Lstat(path + suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			err = f.link(path+suffix, aside+suffix)
		}
		if errors.Is(err, os.ErrExist) {
			if err := undo(nil); err != nil {
				return 0, storagef(err, "setting %q aside under another name", path)
			}
			return 0, errNameTaken
		}
		if err != nil {
			return 0, undo(storagef(err, "setting %q aside", path+suffix))
		}
		linked = append(linked, suffix)
		bytes += info.Size()
	}
	if err := f.flushDirectory(path); err != nil {
		return 0, undo(storagef(err, "making the names of the database set aside last"))
	}
	moved := false
	for _, suffix := range oldNamesGo {
		if !slices.Contains(linked, suffix) {
			continue
		}
		err := f.remove(path + suffix)
		if err != nil && !moved {
			return 0, undo(storagef(err, "removing the old name %q", path+suffix))
		}
		if err != nil {
			// The database has left its place, so its files stay where they are now.
			return 0, storagef(err, "the database is set aside as %q, but %q is still in the way", aside, path+suffix)
		}
		moved = moved || suffix == ""
	}
	return bytes, nil
}

// errLogOfAlias is a log or journal beside a second name of the live database that
// is not the live one's.
var errLogOfAlias = errors.New("it stands beside a second name of the live database and is not beside the live one: if it is that database's own, give it the live name with the same ending, and if not, keep it but move it away")

// clearSetAsideNames takes away the names of a setting-aside that did not finish,
// so that nothing named set aside is the live database. A person who opened that
// name to repair it would write to the live file beside another log.
//
// NO FILE LOSES ITS LAST NAME HERE. A name goes only when the live files have the
// same file under theirs. A person who puts a database back with a link leaves the
// same names, so a log that is not the live one's stops the start, and a live name
// that is a symbolic link is no second name of anything. The log's index is the
// exception. It holds no record, SQLite makes it anew from the log, and its old name
// is the first to go (oldNamesGo), so it may be there under the new name alone.
//
// It runs with no connection open. A database that is really set aside is another
// file than the live one and is left alone.
func clearSetAsideNames(path string, log *logging.Logger, remove func(string) error) error {
	base := logging.Fields{Operation: "store.db.open", DatabasePath: path}
	fail := func(err error) error {
		failed := base
		failed.Level, failed.ErrorCause = "error", err.Error()
		log.Log(failed, "clearing the names of an unfinished setting-aside failed, so the store does not start: {cause}", logging.Values{"cause": err.Error()})
		return err
	}
	live, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fail(storagef(err, "looking for the database"))
	}
	aside, err := setAsideFiles(path)
	if err != nil {
		return fail(err)
	}
	for _, file := range aside {
		if !os.SameFile(file, live) {
			continue
		}
		name := filepath.Join(filepath.Dir(path), file.Name())
		var second []string
		for _, suffix := range setAsideSuffixes {
			there, err := isSecondName(name+suffix, path+suffix)
			if suffix == "-shm" && errors.Is(err, errLogOfAlias) {
				there, err = true, nil
			}
			if err != nil {
				return fail(err)
			}
			if there {
				second = append(second, name+suffix)
			}
		}
		// The database's goes last, because the next start finds the others by it.
		for _, taken := range slices.Backward(second) {
			if err := remove(taken); err != nil {
				return fail(storagef(err, "removing %q", taken))
			}
		}
		log.Log(base, "removed the name {set_aside} of the live database: setting it aside did not finish", logging.Values{"set_aside": name})
	}
	return nil
}

// isSecondName reports whether the file named second is there, and is the one
// named live. Another file is errLogOfAlias.
func isSecondName(second, live string) (bool, error) {
	info, err := os.Lstat(second)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, storagef(err, "looking at %q", second)
	}
	liveInfo, err := os.Lstat(live)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, storagef(err, "looking at %q", live)
	}
	if err != nil || !os.SameFile(info, liveInfo) {
		return false, storagef(errLogOfAlias, "%q", second)
	}
	return true, nil
}

// setAsideFiles are the files beside the database at path that were set aside.
func setAsideFiles(path string) ([]os.FileInfo, error) {
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		return nil, storagef(err, "looking for databases set aside")
	}
	var found []os.FileInfo
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), filepath.Base(path)+setAsideInfix) {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue // a person deleted it just now
		}
		if err != nil {
			return nil, storagef(err, "looking at %q", entry.Name())
		}
		found = append(found, info)
	}
	return found, nil
}

func (f asideFiles) flushDirectory(path string) error {
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(f.flush(directory), directory.Close())
}
