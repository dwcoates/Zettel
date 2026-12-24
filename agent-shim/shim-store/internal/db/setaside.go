package db

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
// rest. A link also refuses a name that is taken (errNameTaken), where a rename
// would replace the file. Like a rename, it copies nothing.
//
// THE LOG IS OFTEN IN THE DATABASE ALREADY: the attempt to open it closed its
// connection, and SQLite's last close copies the log into the file and deletes it.
// Of a log that is damaged too, it copies the frames before the damage.
func (f asideFiles) setAside(path, aside string) (bytes int64, err error) {
	var linked []string
	undo := func(cause error) error {
		for _, suffix := range linked {
			if err := f.remove(aside + suffix); err != nil {
				cause = errors.Join(cause, fmt.Errorf("taking the new name back: %w", err))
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

func (f asideFiles) flushDirectory(path string) error {
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	return errors.Join(f.flush(directory), directory.Close())
}
