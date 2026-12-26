package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"zettel/logging/clock"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/standdown"
)

// THE STATE DATABASE IS COMPACTED ONCE, AND KEPT SMALL FROM THEN ON. SQLite never
// shrinks a file by itself: a deleted row's pages stay in it as free pages. On
// 2026-12-23 the file held 3,355 MB for 108 MB of data.
//
//   - Compact rebuilds the file without its free pages, and turns on incremental
//     vacuuming, which SQLite can only do in such a rebuild. The file remembers
//     it, so no file needs a second one.
//   - ReturnFreePages then gives free pages back a few at a time.
//   - ResetLog gives back the disk an overgrown write-ahead log keeps.
//   - A file this build creates has incremental vacuuming on from the start
//     (vacuumIncrementally).
//
// Each runs on a connection of its own (passStore) and takes the store's whole
// turn to write (inTurn), so a write waits in line for it and is never refused by
// a locked file. WHEN they run is internal/statespace's.
//
// NO OTHER PROCESS IS DISTURBED. A reader in the write-ahead log's mode keeps the
// contents it began with until it is done, and then reads the new ones; SQLite
// prepares its statements again by itself, because a compaction changes the
// schema's number. A connection learns the new mode as it begins its next
// transaction. So the Watcher and the services that read the file go on through
// it, and all a standing reader does is keep the log from being emptied.

// The operations the compaction and what follows it are recorded under.
const (
	opCompact         = "daemon.wsm.compact"
	opReturnFreePages = "daemon.wsm.return_free_pages"
	opResetLog        = "daemon.wsm.reset_log"
)

// CompactionBound bounds one compaction, from its ask for the turn to its emptied
// log. Measured on 2026-12-24 on clones of the live file, 3,355 MB before and 113
// MB after: 1.4, 2.3, 2.9, 3.3 and 7.6 s at host load 30 to 44, and 2.2 to 3.6 s
// over eight earlier runs. What varies is the host's disk. The bound is 2.6 times
// the longest.
//
// THE BOUND IS LONGER THAN WHAT WAITS ON AN ORDINARY WRITE. Each of these gives up
// after 10 s: a unary call of Emacs's (zettel-workspace-connect-unary-timeout-seconds),
// one submission of the held-prompt ingress (heldingress.DefaultSubmitBound) and a
// report of the Watcher's (reportBound). The longest compaction measured is inside
// them; one that runs past 10 s fails the calls that wait for it.
//
// THE WORDS OF A PROMPT AMONG THEM ARE LATE, NOT LOST. Emacs writes it to the
// ingress, which submits it again under the same idempotency key. What it referred
// to is not in the ingress's entry (heldingress.Entry): the quote or card it was
// about, or the ask it answered. An update of a response and an edit of a held
// prompt are not written there at all: the user is told, keeps the words and sends
// them again.
const CompactionBound = 20 * time.Second

// emptyLogBound is the end of CompactionBound kept for the log's copy into the
// file, so a rebuild cut at its bound still leaves time for it. Everything past
// the rebuild took 0.7 and 1.4 s on 2026-12-24, at host load 33 and 40, on the
// same clones; the bound is 2.8 times the longer.
const emptyLogBound = 4 * time.Second

// flushedPragmas make the compaction's one commit, and its log's copy into the
// file, reach the disk itself. macOS answers an ordinary flush from the drive's
// cache, and a power cut could then take a part of the new contents.
const flushedPragmas = "&_pragma=synchronous(FULL)&_pragma=fullfsync(1)&_pragma=checkpoint_fullfsync(1)"

// emptyLogWaitMS is how long the compaction waits for the readers that keep the
// log from being emptied: three times what one operation may hold a connection
// (connHoldBudget). The daemon's writes wait meanwhile, so a reader that stands
// longer is not waited for (ResetLog empties the log later).
const emptyLogWaitMS = 150

// freePagesStep is how many pages one step gives back, 1 MiB of them. Measured on
// 2026-12-23 and 24 at host load 27 to 35 over 40 to 80 steps: 0.4 to 1 ms at the
// median and 30 ms at the longest, where 512 pages took up to 49 ms.
const freePagesStep = 256

// freePagesStepBudget is how much of its turn a step spends giving pages back
// before it commits what it has: half of what an operation may hold the turn
// (connHoldBudget), which leaves the other half to the commit.
const freePagesStepBudget = connHoldBudget / 2

// FreeSpaceKept is how much free space the file keeps. SQLite fills free pages
// before it grows the file, so ordinary deletes and writes give nothing back.
const FreeSpaceKept = 16 << 20

// LogBytesKept is how large the write-ahead log's file may stay. Its ordinary
// high-water mark is 4 MiB, the 1000 pages at which a commit copies it.
const LogBytesKept = 16 << 20

// errNotAlone is the refusal to compact a file another daemon may have open.
var errNotAlone = errors.New("wsm: this daemon has not stated that it is alone on the state database")

// Compact rebuilds the file without its free pages, turns incremental vacuuming
// on, and empties the write-ahead log, answering the file's space before and
// after. Every write waits meanwhile; no read does.
//
// A COMPACTION THAT FAILS LEAVES THE FILE AS IT WAS: the new contents go to the
// log, and count only once its last record is written. Once they count, the
// compaction has succeeded, whatever happens to the log after that: a log that
// could not be emptied is recorded, and ResetLog empties it.
func (s *store) Compact(ctx context.Context) (before, after FileSpace, err error) {
	return s.compactThrough(ctx, unchanged)
}

// unchanged runs every statement on the connection itself. Compact and ResetLog
// take what stands in its place so a test can fail any one statement.
func unchanged(q connQuerier) connQuerier { return q }

// compactThrough is Compact with every statement on the compaction's connection
// run through what THROUGH makes of it.
func (s *store) compactThrough(ctx context.Context, through func(connQuerier) connQuerier) (before, after FileSpace, err error) {
	started := s.now()
	fields := dlog.Context{"path": s.path}
	if err := s.mayCompact(); err != nil {
		s.log.Error(opCompact, "refused to compact the state database", withError(fields, err))
		return FileSpace{}, FileSpace{}, err
	}
	if before, err = s.FileSpace(ctx); err != nil {
		return FileSpace{}, FileSpace{}, err // recorded by the read
	}
	pass, closePass, err := s.passStoreFlushing(ctx, opCompact, fields, flushedPragmas)
	if err != nil {
		return before, FileSpace{}, err // recorded by the open
	}
	defer closePass()
	fields = dlog.Merge(fields, before.fields())
	s.log.Info(opCompact, "compacting the state database; its writes wait until it is done", fields)
	bounded, cancel := clock.System{}.WithTimeout(ctx, CompactionBound)
	defer cancel()
	ended, err := pass.compactInTurn(bounded, fields, before, through)
	fields["took_ms"] = s.now().Sub(started).Milliseconds()
	if err != nil {
		// ONLY THE DAEMON'S OWN END IS AN ORDINARY ONE. The compaction's bound
		// ends its context too, and is a failure.
		if ctx.Err() != nil {
			s.log.Info(opCompact, "the daemon ended during the compaction; the state database is whole", withError(fields, err))
		} else {
			s.log.Error(opCompact, "the compaction failed; the state database is whole", withError(fields, err))
		}
		return before, FileSpace{}, fmt.Errorf("wsm: compact the state database: %w", err)
	}
	if ended.cut != nil {
		fields["cut_after_commit"] = ended.cut.Error()
	}
	if standdown.CutShort(ctx, ended.logErr) {
		s.log.Info(opCompact, "the daemon ended once the compaction had committed; the write-ahead log still holds the new contents", withError(fields, ended.logErr))
		return before, FileSpace{}, fmt.Errorf("wsm: compact the state database: %w", ended.logErr)
	}
	if ended.logErr != nil {
		s.log.Error(opCompact, "compacted the state database but could not empty its write-ahead log; a later look empties it", withError(fields, ended.logErr))
	}
	if after, err = s.FileSpace(ctx); err != nil {
		return before, FileSpace{}, err // recorded by the read
	}
	done := dlog.Merge(fields, dlog.Context{
		"file_bytes_after": after.Bytes(), "free_bytes_after": after.FreeBytes(), "live_bytes_after": after.LiveBytes(),
		"log_bytes_after": after.LogBytes, "incremental_after": after.Incremental, "log_emptied": ended.emptied,
	})
	if !after.Incremental {
		err := errors.New("wsm: the compaction left incremental vacuuming off")
		s.log.Error(opCompact, "the state database was compacted but will not give its free pages back", withError(done, err))
		return before, after, err
	}
	s.log.Info(opCompact, "compacted the state database", done)
	return before, after, nil
}

// mayCompact answers why this handle must not compact the file, nil when it may.
func (s *store) mayCompact() error {
	if s.ReadOnly() {
		return ErrReadOnly
	}
	select {
	case <-s.alone:
		return nil
	default:
		return errNotAlone
	}
}

// compacted is how a compaction whose new contents are committed ended.
type compacted struct {
	// cut is what the rebuild answered when it was cut after its commit.
	cut error
	// emptied reports that the log is empty, and logErr is what kept it from
	// being emptied, nil when only a reader did.
	emptied bool
	logErr  error
}

// compactInTurn runs the compaction's statements on this pass's connection,
// holding the store's whole turn to write. An error says the file is as it was,
// with the space it had BEFORE. ctx carries the compaction's bound.
//
// A REBUILD CUT LATE HAS COMMITTED ALL THE SAME: SQLite's last phase, its commit,
// heeds no interrupt, and the driver then answers the cut in place of the
// success. So the file says which it was, by the mode the rebuild turned on.
//
// THE LOG IS COPIED BEFORE THE TURN ENDS: it holds the whole new file, and the
// next commit of the daemon's would otherwise copy it, on the connection its
// other operations wait for.
func (s *store) compactInTurn(ctx context.Context, fields dlog.Context, before FileSpace, through func(connQuerier) connQuerier) (ended compacted, err error) {
	asked := s.now()
	err = s.inTurn(ctx, opCompact, fields, func(time.Time) error {
		_, err := s.takeConn(ctx, s.writer(s.current.Load()), asked, OperationWrite, opCompact, fields, func(ctx context.Context) error {
			q := through(s.q(ctx))
			deadline, _ := ctx.Deadline()
			rebuilding, cancel := clock.System{}.WithDeadline(ctx, deadline.Add(-emptyLogBound))
			defer cancel()
			if err := rebuildIncremental(rebuilding, q); err != nil {
				if before.Incremental || !vacuumsIncrementally(ctx, q) {
					return err
				}
				ended.cut = err
			}
			// A database in memory has no log.
			if s.keeper == nil {
				ended.emptied, ended.logErr = emptyLog(ctx, q, emptyLogWaitMS)
			}
			return nil
		})
		return err
	})
	return ended, err
}

// vacuumsIncrementally reports whether the file q is a connection to vacuums
// incrementally now, though ctx may have ended. A file that cannot be asked
// answers false: what ended the rebuild is then all that is known.
func vacuumsIncrementally(ctx context.Context, q connQuerier) bool {
	asking, cancel := clock.System{}.WithTimeout(context.WithoutCancel(ctx), connHoldBudget)
	defer cancel()
	space, err := fileSpace(asking, q)
	return err == nil && space.Incremental
}

// rebuildIncremental rebuilds the database q is a connection to, with incremental
// vacuuming on. THE MODE COMES FIRST AND ON THE SAME CONNECTION: on a database
// that has pages it changes nothing until a VACUUM builds the new ones.
func rebuildIncremental(ctx context.Context, q connQuerier) error {
	if _, err := q.ExecContext(ctx, `PRAGMA auto_vacuum = INCREMENTAL`); err != nil {
		return fmt.Errorf("wsm: ask for incremental vacuuming: %w", errors.Join(err, ctx.Err()))
	}
	if _, err := q.ExecContext(ctx, `VACUUM`); err != nil {
		return fmt.Errorf("wsm: rebuild the state database: %w", errors.Join(err, ctx.Err()))
	}
	return nil
}

// emptyLog copies the whole write-ahead log into the file and cuts the log to
// nothing, waiting WAITMS for the readers in its way. It answers false when one
// still stood, having copied what that reader allowed.
func emptyLog(ctx context.Context, q connQuerier, waitMS int) (bool, error) {
	if _, err := q.ExecContext(ctx, fmt.Sprintf(`PRAGMA busy_timeout = %d`, waitMS)); err != nil {
		return false, fmt.Errorf("wsm: bound the wait for the write-ahead log's readers: %w", errors.Join(err, ctx.Err()))
	}
	var busy, logged, copied int
	if err := q.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logged, &copied); err != nil {
		return false, fmt.Errorf("wsm: empty the write-ahead log: %w", errors.Join(err, ctx.Err()))
	}
	return busy == 0, nil
}

// ReturnFreePages gives the file's free pages back to the disk until no more
// than FreeSpaceKept is free, freePagesStep of them at a time, and answers how
// many it gave back. Between two steps the daemon's writes take their turn.
func (s *store) ReturnFreePages(ctx context.Context) (freed int64, err error) {
	return s.returnFreePages(ctx, FreeSpaceKept)
}

// returnFreePages is ReturnFreePages keeping KEEP bytes free.
func (s *store) returnFreePages(ctx context.Context, keep int64) (freed int64, err error) {
	started := s.now()
	fields := dlog.Context{"path": s.path, "keep_bytes": keep}
	if s.ReadOnly() {
		s.log.Error(opReturnFreePages, "a read-only handle was asked to give free pages back", withError(fields, ErrReadOnly))
		return 0, ErrReadOnly
	}
	pass, closePass, err := s.passStore(ctx, opReturnFreePages, fields)
	if err != nil {
		return 0, err // recorded by the open
	}
	defer closePass()
	var steps, uncopied int64
	for {
		step, pageSize, err := pass.returnSomeFreePages(ctx, fields, keep)
		if err != nil {
			s.log.Info(opReturnFreePages, "ended before every free page past what the file keeps was given back",
				withError(dlog.Merge(fields, dlog.Context{"freed_pages": freed, "steps": steps}), err))
			return freed, err // recorded by the write
		}
		if step > 0 {
			freed, steps, uncopied = freed+step, steps+1, uncopied+step*pageSize
		}
		if uncopied >= copyLogAt || (step == 0 && uncopied > 0) {
			if err := pass.copyLog(ctx, opReturnFreePages, fields); err != nil {
				return freed, err // recorded by the read
			}
			uncopied = 0
		}
		if step == 0 {
			break
		}
	}
	if freed > 0 {
		s.log.Info(opReturnFreePages, "gave the state database's free pages back to the disk",
			dlog.Merge(fields, dlog.Context{"freed_pages": freed, "steps": steps, "took_ms": s.now().Sub(started).Milliseconds()}))
	}
	return freed, nil
}

// returnSomeFreePages gives back up to freePagesStep pages in one transaction,
// fewer once that has taken freePagesStepBudget, and answers how many, 0 when no
// more than KEEP bytes are free.
//
// THE PRAGMA IS A QUERY, READ TO ITS END: it answers one row for each page it
// gives back, and works no further than it is read. Run as a statement it gives
// back one page and reports success.
func (s *store) returnSomeFreePages(ctx context.Context, fields dlog.Context, keep int64) (freed, pageSize int64, err error) {
	err = s.write(ctx, opReturnFreePages, fields, func(ctx context.Context, tx *sql.Tx) error {
		began := s.now()
		space, err := fileSpace(ctx, tx)
		if err != nil {
			return err
		}
		pageSize = space.PageSize
		asked := min(freePagesStep, space.FreePages-keep/space.PageSize)
		if asked <= 0 {
			return nil
		}
		if freed, err = vacuumPages(ctx, tx, asked, func() bool { return s.now().Sub(began) < freePagesStepBudget }); err != nil {
			return err
		}
		if freed == 0 {
			return fmt.Errorf("wsm: asked for %d of the state database's %d free pages and got none back", asked, space.FreePages)
		}
		return nil
	})
	if err != nil {
		return 0, pageSize, err
	}
	return freed, pageSize, nil
}

// vacuumPages gives back up to PAGES free pages inside tx, for as long as GOON
// answers true, and answers how many it gave back.
func vacuumPages(ctx context.Context, tx *sql.Tx, pages int64, goOn func() bool) (freed int64, err error) {
	rows, err := tx.QueryContext(ctx, fmt.Sprintf(`PRAGMA incremental_vacuum(%d)`, pages))
	if err != nil {
		return 0, fmt.Errorf("wsm: give free pages back: %w", err)
	}
	defer func() { err = errors.Join(err, rows.Close()) }()
	for rows.Next() {
		if freed++; !goOn() {
			break
		}
	}
	if err := rows.Err(); err != nil {
		return freed, fmt.Errorf("wsm: give free pages back: %w", err)
	}
	return freed, nil
}

// ResetLog empties a write-ahead log whose file has grown past LogBytesKept, and
// answers whether the log is within it now. SQLite starts a copied log over but
// never cuts its file, so one large transaction keeps its disk for good.
//
// THE LOG IS COPIED FIRST, OUT OF THE TURN, so the turn covers only the cut. A
// reader in its way is not waited for: the next look tries again. ITS COPY IS
// FLUSHED TO THE DISK ITSELF, as the compaction's own is, because the log may
// hold the whole new file a compaction had to leave there.
func (s *store) ResetLog(ctx context.Context) (reset bool, err error) {
	return s.resetLog(ctx, LogBytesKept, unchanged)
}

// resetLog is ResetLog for a log past KEEP bytes, with the statements of the cut
// run through what THROUGH makes of the connection.
func (s *store) resetLog(ctx context.Context, keep int64, through func(connQuerier) connQuerier) (reset bool, err error) {
	fields := dlog.Context{"path": s.path, "keep_bytes": keep}
	if s.ReadOnly() {
		s.log.Error(opResetLog, "a read-only handle was asked to empty the write-ahead log", withError(fields, ErrReadOnly))
		return false, ErrReadOnly
	}
	size, err := s.logBytes()
	if err != nil {
		s.log.Error(opResetLog, "could not tell how large the write-ahead log is", withError(fields, err))
		return false, err
	}
	if size <= keep {
		return true, nil
	}
	fields["log_bytes"] = size
	pass, closePass, err := s.passStoreFlushing(ctx, opResetLog, fields, flushedPragmas)
	if err != nil {
		return false, err // recorded by the open
	}
	defer closePass()
	if err := pass.copyLog(ctx, opResetLog, fields); err != nil {
		return false, err // recorded by the read
	}
	asked := pass.now()
	err = pass.inTurn(ctx, opResetLog, fields, func(time.Time) error {
		_, err := pass.takeConn(ctx, pass.writer(pass.current.Load()), asked, OperationWrite, opResetLog, fields, func(ctx context.Context) (err error) {
			reset, err = emptyLog(ctx, through(pass.q(ctx)), 0)
			return err
		})
		return err
	})
	if err != nil {
		if ctx.Err() != nil {
			s.log.Info(opResetLog, "the daemon ended before the write-ahead log was emptied", withError(fields, err))
		} else {
			s.log.Error(opResetLog, "could not empty the write-ahead log", withError(fields, err))
		}
		return false, err
	}
	if !reset {
		s.log.Info(opResetLog, "a reader still uses the write-ahead log; it is emptied at a later look", fields)
		return false, nil
	}
	s.log.Info(opResetLog, "emptied the write-ahead log", fields)
	return true, nil
}
