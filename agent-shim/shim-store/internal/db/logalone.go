package db

import (
	"errors"
	"io"
	"os"
	"strings"

	"zettel/shim-store/internal/logging"
)

// logalone.go: a log that holds records and stands without its database, or beside
// another one. SQLITE FINDS A LOG BY ITS NAME ALONE. It deletes one beside a
// missing or empty database, and replays one of another database into the file it
// finds. So a start looks before SQLite does.

// walHeaderBytes is what a log holds before its first frame
// (https://www.sqlite.org/fileformat2.html, "The WAL File Format").
const walHeaderBytes = 32

// emptyDatabaseBytes is the largest file SQLite takes for an empty database: it
// reads a size of one byte as none (unixFileSize in its os_unix.c).
const emptyDatabaseBytes = 1

// errLogWithoutDatabase is a missing or empty database beside a log with frames.
// No store leaves that, nor does a power cut: a database's first page is on the
// drive before its log has a frame (makeWALModeLast).
var errLogWithoutDatabase = errors.New("the database is missing or empty, and its log still holds records: put the database it belongs to back, or move the log away")

// errLogOfAnother is a log with frames beside a database that has left WAL mode,
// as the file kept from before a rewrite has (rewriteswap.go). SQLite deletes the
// log before it writes that mode, and the store has the change to WAL mode on the
// drive before the log has a frame (makeWALModeLast).
var errLogOfAnother = errors.New("the database keeps no log, so the one beside it is probably another database's: keep that log, but move it away, or it is written into this database")

// checkLog refuses a start that would lose the log at path+"-wal", or replay it
// into a database that is not its own. It records what it refuses, and changes
// nothing then.
//
// ONE LONE LOG IS NO LOSS: a database that was being set aside when the store died
// can leave its log under both names (setaside.go). The old name is removed.
func checkLog(path string, log *logging.Logger, remove func(string) error) error {
	wal := path + "-wal"
	base := logging.Fields{Operation: "store.db.open", DatabasePath: path, Path: wal}
	fail := func(err error) error {
		failed := base
		failed.Level, failed.ErrorCause = "error", err.Error()
		log.Log(failed, "the store does not start, so that no record is lost through the log beside its database: {cause}", logging.Values{"cause": err.Error()})
		return err
	}
	records, err := os.Lstat(wal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fail(storagef(err, "looking for the database's log"))
	}
	if records.Size() <= walHeaderBytes {
		return nil
	}
	database, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fail(storagef(err, "looking for the database"))
	}
	if err == nil && database.Size() > emptyDatabaseBytes {
		left, err := leftWALMode(path)
		if err != nil {
			return fail(err)
		}
		if left {
			return fail(storagef(errLogOfAnother, "%q", wal))
		}
		return nil
	}
	aside, err := setAsideFiles(path)
	if err != nil {
		return fail(err)
	}
	for _, file := range aside {
		if !strings.HasSuffix(file.Name(), "-wal") || !os.SameFile(file, records) {
			continue
		}
		if err := remove(wal); err != nil {
			return fail(storagef(err, "removing the old name of a log that is set aside"))
		}
		log.Log(base, "removed the old name of the log set aside as {set_aside}: the store died while it set that database aside", logging.Values{"set_aside": file.Name()})
		return nil
	}
	return fail(storagef(errLogWithoutDatabase, "%q", wal))
}

// databaseMagic begins every SQLite database, and the two bytes after the page
// size that follows it are its write and read versions: 2 in WAL mode, 1 outside
// it (https://www.sqlite.org/fileformat2.html, "The Database Header").
const databaseMagic = "SQLite format 3\x00"

// leftWALMode reports whether the file is a database that is not in WAL mode. A
// file that is no database is not one: what becomes of it is the open's to say.
func leftWALMode(path string) (bool, error) {
	file, err := os.Open(path)
	if err != nil {
		return false, storagef(err, "reading the database's header")
	}
	header := make([]byte, len(databaseMagic)+4)
	_, err = io.ReadFull(file, header)
	short := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
	if short {
		err = nil
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return false, storagef(err, "reading the database's header")
	}
	versions := header[len(databaseMagic)+2:]
	return !short && string(header[:len(databaseMagic)]) == databaseMagic && versions[0] == 1 && versions[1] == 1, nil
}
