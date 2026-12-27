package db

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"

	sqlite3 "modernc.org/sqlite/lib"

	"zettel/shim-store/internal/logging"
)

// rewriteswap.go: the second file takes the live one's place while the store
// serves.
//
// THE LOCKS ARE TAKEN IN ONE ORDER, the one every other holder takes them in:
// the checkpoint's lock, the write slot, then the read leases. No code waits
// for either of the first two while it holds a lease (readpool.go), so the swap
// waits for nothing that waits for it.
//
// THE OLD FILE IS LEFT WITH NO WAL, NOT ONLY WITH A COPIED ONE. It is taken out
// of WAL mode, which copies the log in and deletes it, under SQLite's exclusive
// lock. So no other process can start a new log under the name before the new
// file has it, and the new file is never opened beside a log that is not its own.
//
// AND THE LOCK IS KEPT AFTER THE SWAP, on the old file under its second name. A
// process that opened the old file before the swap and reads it only afterwards
// would look for its log BY NAME and find the new file's: it would mix the two,
// and a write or a checkpoint of its own could take frames out of the new log.
// The lock refuses it, and it finds the new file when it opens the name again
// (replacedFile).

// The steps of a swap, as its log and its tests name them.
const (
	swapStepLastPart  = "last_part"
	swapStepFlush     = "flush"
	swapStepStopReads = "stop_reads"
	swapStepLeaveWAL  = "leave_wal"
	swapStepKeepOld   = "keep_old"
	swapStepRename    = "rename"
	swapStepNamed     = "named"
	swapStepOpen      = "open"
)

// errStoreUnusable is a store that can no longer serve its database: the
// process has to end, and the next start opens the file that is there.
var errStoreUnusable = errors.New("the store can no longer serve its database and must be started again")

// notNow is a swap that did not happen because of something that passes: a read
// that would not end, or another process holding the file. Reads and writes go
// on, and it is tried again (RewritePolicy.Tries).
type notNow struct{ cause error }

func (e *notNow) Error() string { return "the swap could not be made now: " + e.cause.Error() }
func (e *notNow) Unwrap() error { return e.cause }

// step names the step of the swap that comes next, for a test to fail it or to
// read what is on disk there.
func (d *DB) step(name string) error {
	if d.rewriteStep == nil {
		return nil
	}
	return d.rewriteStep(name)
}

// swap puts the second file in the live one's place, and answers how long
// writes and reads were held. The caller has just run a part that found few
// changed rows and flushed the file, so what is left to do here is small.
//
// A failure before the rename leaves the store serving the old file. One after
// it is errStoreUnusable, because there is no way back.
func (s *secondFile) swap(ctx context.Context) (err error) {
	d := s.d
	unlock := d.lockCheckpoints()
	defer unlock()
	if err := d.copyWaiting(ctx); err != nil {
		return err
	}
	// It starts at a moment without a read, so that running out the bound below
	// is rare. When none comes it goes on: the bound is what decides.
	if err := d.read.waitIdle(ctx, s.policy.ReadDrain); err != nil && !errors.Is(err, errReadsStillRunning) {
		return err
	}
	if err := d.acquireSlot(ctx, WriteBulk); err != nil {
		return err
	}
	writesHeld := d.mono()
	defer func() {
		// The checkpoint job is woken for the new file's log, unless there is no
		// file to read it from.
		if errors.Is(err, errStoreUnusable) {
			d.writes.release()
		} else {
			d.releaseWrite()
		}
		s.report.WritesHeld = max(s.report.WritesHeld, d.mono().Sub(writesHeld))
	}()

	if err := d.step(swapStepLastPart); err != nil {
		return err
	}
	changed, err := s.openPart(ctx)
	if err != nil {
		return err
	}
	if err := s.finishPart(ctx, changed, nil); err != nil {
		return err
	}
	if err := d.step(swapStepFlush); err != nil {
		return err
	}
	if err := s.detach(ctx); err != nil {
		return err
	}
	if err := s.flush(); err != nil {
		return err
	}
	// THE OLD FILE TOO, IN FULL, because its WAL is deleted next. SQLite flushes
	// only what that last copy of the WAL writes, and often nothing is left for
	// it: what the copies since the last sync wrote is not on the drive yet.
	if err := d.files.flush(d.dbFile); err != nil {
		return storagef(err, "flushing the old file before its WAL goes")
	}

	if err := d.step(swapStepStopReads); err != nil {
		return err
	}
	readsHeld := d.mono()
	defer func() { s.report.ReadsHeld = max(s.report.ReadsHeld, d.mono().Sub(readsHeld)) }()
	if err := d.read.stop(ctx, s.policy.ReadDrain); err != nil {
		if errors.Is(err, errReadsStillRunning) {
			return s.later(ctx, err)
		}
		return err
	}
	// FROM HERE THE CALLER'S CANCELLATION CUTS NOTHING SHORT. What is left is
	// bounded, and a store that stops halfway would have to undo it.
	ctx = context.WithoutCancel(ctx)
	old := &oldFile{}
	replaced, err := s.replaceFile(ctx, old)
	if replaced {
		if err == nil {
			err = d.openNewFile(ctx, old)
		}
		if err != nil {
			return d.unusable(old, err)
		}
		return nil
	}
	if restoreErr := d.serveOldFile(ctx, old); restoreErr != nil {
		return d.unusable(old, errors.Join(err, restoreErr))
	}
	var passes *notNow
	if errors.As(err, &passes) {
		return s.later(ctx, passes.cause)
	}
	return err
}

// unusable gives up on serving the database, and answers errStoreUnusable for
// cause. READS AND WRITES ARE ANSWERED WITH AN ERROR until the process ends,
// where they would otherwise wait for a connection that never comes back.
func (d *DB) unusable(old *oldFile, cause error) error {
	d.read.serve(nil)
	return fmt.Errorf("%w: %w", errStoreUnusable, errors.Join(cause, old.close(), d.sql.Close()))
}

// later attaches the live file again after a swap that did not happen, so that
// parts can keep the second file up to date until the next try.
func (s *secondFile) later(ctx context.Context, cause error) error {
	if err := s.attach(ctx); err != nil {
		return err
	}
	return &notNow{cause: cause}
}

// replaceFile gives the second file the live one's name. It answers whether it
// did, which is true for a failure after the rename as well.
func (s *secondFile) replaceFile(ctx context.Context, old *oldFile) (replaced bool, err error) {
	d := s.d
	if err := errors.Join(d.read.current().Close(), d.ckpt.Close()); err != nil {
		return false, storagef(err, "closing the read pool and the checkpoint connection for the swap")
	}
	if err := d.step(swapStepLeaveWAL); err != nil {
		return false, err
	}
	if old.conn, err = d.sql.Conn(ctx); err != nil {
		return false, storagef(err, "reaching the write connection for the swap")
	}
	if err := old.leaveWAL(ctx); err != nil {
		return false, err
	}
	// THE STORE'S -shm DESCRIPTOR GOES NOW: every connection has left the file it
	// is on, so its close drops no lock of SQLite's (see readWAL). The next
	// reading opens the new one.
	if err := d.closeWALIndex(); err != nil {
		return false, err
	}
	if err := d.removeFinishedJournal(); err != nil {
		return false, err
	}
	if err := d.step(swapStepKeepOld); err != nil {
		return false, err
	}
	if err := s.close(); err != nil {
		return false, err
	}
	for _, file := range []string{d.path, s.path} {
		for _, sibling := range sqliteSiblings {
			if _, err := os.Lstat(file + sibling); !errors.Is(err, os.ErrNotExist) {
				return false, storagef(errors.Join(errSiblingLeft, err), "%q", file+sibling)
			}
		}
	}
	kept := d.path + keptFileSuffix
	if err := d.files.link(d.path, kept); err != nil {
		return false, storagef(err, "keeping the old file as %q", kept)
	}
	if err := d.files.flushDir(d.path); err != nil {
		return false, errors.Join(storagef(err, "keeping the old file as %q", kept), d.files.remove(kept))
	}
	if err := d.step(swapStepRename); err != nil {
		return false, errors.Join(err, d.files.remove(kept))
	}
	if err := d.files.rename(s.path, d.path); err != nil {
		return false, errors.Join(storagef(err, "giving the second file the live name"), d.files.remove(kept))
	}
	if err := d.step(swapStepNamed); err != nil {
		return true, err
	}
	// The new name is on disk before the new file can get a log: a power cut
	// that kept the log and lost the name would put the log beside the old file.
	if err := d.files.flushDir(d.path); err != nil {
		return true, storagef(err, "making the new file's name last")
	}
	return true, nil
}

// removeFinishedJournal deletes the rollback journal of the write that took the
// old file out of WAL mode. SQLite deletes a journal to finish a write, but not
// while it keeps the lock across writes (oldFile.leaveWAL): then it finishes one
// by zeroing the journal's header and leaves the file. The new file must never
// be opened beside it, so it goes here, under the same exclusive lock, and the
// flush of the directory before the rename makes that last.
//
// A JOURNAL WHOSE HEADER IS NOT ZEROED IS UNFINISHED: it belongs to the old file
// and is left for SQLite.
func (d *DB) removeFinishedJournal() error {
	journal := d.path + "-journal"
	body, err := os.Open(journal)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return storagef(err, "reading the old file's journal")
	}
	header := make([]byte, journalMagicSize)
	read, err := io.ReadFull(body, header)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return errors.Join(storagef(err, "reading the old file's journal"), body.Close())
	}
	if err := body.Close(); err != nil {
		return storagef(err, "closing the old file's journal")
	}
	if !bytes.Equal(header[:read], make([]byte, read)) {
		return storagef(errSiblingLeft, "%q is of a write that did not finish", journal)
	}
	if err := d.files.remove(journal); err != nil {
		return storagef(err, "deleting the old file's finished journal")
	}
	return nil
}

// journalMagicSize is how much of a rollback journal says whether it is
// finished: its magic number, which SQLite zeroes with the rest of the header
// (https://www.sqlite.org/fileformat2.html, "The Rollback Journal").
const journalMagicSize = 8

// errSiblingLeft is a file beside either database that the swap must not find.
var errSiblingLeft = errors.New("a file SQLite keeps beside a database is still there at the swap")

// oldFile is the live file while the swap holds it.
type oldFile struct {
	// conn is the write connection, out of its pool for as long as the swap
	// holds the file.
	conn *sql.Conn
	// refused is true when another process held the file, so that nothing about
	// it changed.
	refused bool
}

// close hands the write connection back to its pool, if the swap has it.
func (o *oldFile) close() error {
	conn := o.conn
	if conn == nil {
		return nil
	}
	o.conn = nil
	if err := conn.Close(); err != nil {
		return storagef(err, "letting go of the write connection after the swap")
	}
	return nil
}

func (o *oldFile) exec(ctx context.Context, statement string) error {
	if _, err := o.conn.ExecContext(ctx, statement); err != nil {
		return storagef(err, "the old file refused %q", statement)
	}
	return nil
}

// setJournalMode asks for a journal mode and answers the one the file is in.
func (o *oldFile) setJournalMode(ctx context.Context, mode string) (got string, err error) {
	if err := o.conn.QueryRowContext(ctx, `PRAGMA journal_mode=`+mode).Scan(&got); err != nil {
		return "", storagef(err, "putting the old file in %s mode", mode)
	}
	return got, nil
}

// leaveWAL takes the file out of WAL mode and keeps it locked. It needs every
// other connection to have left the file, in this process and in any other, and
// does not wait for one.
//
// THE LOCKING MODE IS SET FIRST, so the exclusive lock that ends the WAL is
// never let go. Without it another process could open the file between the two.
// The write that ends the WAL then leaves its journal (removeFinishedJournal).
//
// WHAT IT COPIES OF THE WAL IS FLUSHED IN FULL, because the WAL is deleted right
// after it: a power cut that kept the deletion and lost the copy would lose
// writes. The swap has flushed what was copied before.
func (o *oldFile) leaveWAL(ctx context.Context) error {
	for _, statement := range []string{`PRAGMA busy_timeout=0`, `PRAGMA checkpoint_fullfsync=ON`, `PRAGMA locking_mode=EXCLUSIVE`} {
		if err := o.exec(ctx, statement); err != nil {
			return err
		}
	}
	mode, err := o.setJournalMode(ctx, "DELETE")
	if code, _ := sqliteCode(err); code == sqlite3.SQLITE_BUSY {
		o.refused = true
		return &notNow{cause: err}
	}
	if err != nil {
		return err
	}
	if mode != "delete" {
		return storagef(errStillWAL, "it is in %s mode", mode)
	}
	// It is kept for days (replacedFile), so its cache and its map go.
	for _, statement := range []string{`BEGIN EXCLUSIVE`, `PRAGMA cache_size=0`, `PRAGMA mmap_size=0`, `PRAGMA shrink_memory`} {
		if err := o.exec(ctx, statement); err != nil {
			return err
		}
	}
	return nil
}

// resume makes the connection what it was before leaveWAL was refused.
func (o *oldFile) resume(ctx context.Context) error {
	for _, statement := range []string{`PRAGMA locking_mode=NORMAL`, `PRAGMA checkpoint_fullfsync=OFF`, fmt.Sprintf(`PRAGMA busy_timeout=%d`, busyTimeoutMs)} {
		if err := o.exec(ctx, statement); err != nil {
			return err
		}
	}
	var mode string
	if err := o.conn.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil {
		return storagef(err, "reading the old file's journal mode")
	}
	if mode != "wal" {
		return storagef(errNotWAL, "it is in %s mode", mode)
	}
	return nil
}

// errNotWAL is an old file that left WAL mode though the change was refused.
var errNotWAL = errors.New("the old file is no longer in WAL mode")

// errStillWAL is a file that did not leave WAL mode and gave no error.
var errStillWAL = errors.New("the old file did not leave WAL mode")

// serveOldFile puts the store back on the old file after a swap that did not
// happen. After a swap another process refused, the write connection is the one
// it was and its changes are still recorded, so the swap can be tried again.
//
// A CONNECTION THAT GOT PAST THE LOCK IS CLOSED, NEVER REPAIRED. How far it got
// decides which locks, settings and descriptors it holds, and SQLite takes some
// of them back only at a close. With every connection and both of the store's
// own descriptors gone, opening the file again puts it in WAL mode as a start
// does.
func (d *DB) serveOldFile(ctx context.Context, old *oldFile) error {
	switch {
	case old.conn == nil:
		return d.openReaders()
	case old.refused:
		if err := errors.Join(old.resume(ctx), old.close()); err != nil {
			return err
		}
		return d.openReaders()
	}
	if err := errors.Join(old.conn.Raw(unhook), old.close(), d.sql.Close(), d.closeWALIndex(), d.closeDatabaseFile()); err != nil {
		return storagef(err, "closing the old file to open it again")
	}
	if err := d.openWriter(); err != nil {
		return err
	}
	return d.openReaders()
}

// openWriter opens the write connection on the live path, which puts the file
// there in WAL mode.
func (d *DB) openWriter() error {
	pool, err := openPool(d.dsns.write, 1, fmt.Sprintf("the database %q", d.path))
	if err != nil {
		return err
	}
	d.sql = pool
	return d.makeWALModeLast()
}

// makeWALModeLast flushes the database file and the names beside it in full. It
// runs when the write connection has opened, which puts the file in WAL mode, and
// before anything is written.
//
// NO LOG HAS A FRAME BEFORE THE MODE IS ON THE DRIVE. SQLite's own flush of that
// change leaves it in the drive's cache on macOS. A power cut could then keep the
// frames of later commits and lose the mode, and a start refuses such a log as
// another database's (checkLog). IT RUNS AT EVERY START, because the store before
// may have died between the two. A database in memory has neither file nor log.
//
// IT COSTS ABOUT 10 ms, for the file and the directory together: 10 ms inside a
// swap whose reads waited 79 ms, and 8 to 59 ms at 20 starts of a store that had
// closed in order. A start on 590 MB that nothing had flushed took 114 ms
// (synthetic databases, 2026-12-24, an M4 Max at a load of 27 to 50).
func (d *DB) makeWALModeLast() error {
	if d.dsns.inMemory {
		return nil
	}
	if err := d.openDatabaseFile(); err != nil {
		return storagef(err, "making the WAL mode last")
	}
	if err := d.files.flush(d.dbFile); err != nil {
		return storagef(err, "making the WAL mode last")
	}
	if err := d.files.flushDir(d.path); err != nil {
		return storagef(err, "making the WAL mode last")
	}
	return nil
}

// replacedFile is the file a swap put aside: its last connection, which holds
// SQLite's exclusive lock on it, and the store's own descriptor on it, whose
// close would drop that lock.
type replacedFile struct {
	conn *sql.Conn
	pool *sql.DB
	file *os.File
}

// releaseReplaced lets go of the file the last swap put aside, if this process
// made one: once the kept file is deleted, and when the store closes.
func (d *DB) releaseReplaced() error {
	held := d.replaced
	if held == nil {
		return nil
	}
	d.replaced = nil
	if err := errors.Join(held.conn.Close(), held.pool.Close(), held.file.Close()); err != nil {
		d.log.Log(logging.Fields{Operation: RewriteOperation, DatabasePath: d.path, Level: "error", ErrorCause: err.Error()},
			"letting go of the file from before the last rewrite failed: {cause}", logging.Values{"cause": err.Error()})
		return storagef(err, "letting go of the file from before the last rewrite")
	}
	return nil
}

// openNewFile opens the store's pools on the file that now has the live name.
func (d *DB) openNewFile(ctx context.Context, old *oldFile) error {
	if err := d.step(swapStepOpen); err != nil {
		return err
	}
	if err := old.conn.Raw(unhook); err != nil {
		return storagef(err, "ending the recording of changes after the swap")
	}
	// ITS JOURNAL IS LET GO OF NOW. At its close SQLite would delete a journal by
	// name, and beside the live name that is the new file's.
	mode, err := old.setJournalMode(ctx, "OFF")
	if err != nil {
		return err
	}
	if mode != "off" {
		return storagef(errJournalHeld, "it is in %s mode", mode)
	}
	d.replaced = &replacedFile{conn: old.conn, pool: d.sql, file: d.dbFile}
	old.conn, d.dbFile = nil, nil
	if err := d.openWriter(); err != nil {
		return err
	}
	version, _, err := d.inspectSchema(ctx)
	if err != nil {
		return err
	}
	if version != SchemaVersion {
		return storagef(errFilesDiffer, "the rewritten database is stamped with version %d, want %d", version, SchemaVersion)
	}
	return d.openReaders()
}

// errJournalHeld is an old file whose connection would not give up its journal.
var errJournalHeld = errors.New("the old file's connection still has a journal")

// openReaders opens the read pool and the checkpoint connection on the live
// path and gives reads their leases again.
func (d *DB) openReaders() error {
	read, ckpt, err := openReadPools(d.dsns, d.path)
	if err != nil {
		return err
	}
	d.ckpt = ckpt
	d.read.serve(read)
	return nil
}
