package wsm

import (
	"context"
	"fmt"
	"io"
	"math"
	"time"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

// A BACKGROUND PASS HAS A CONNECTION OF ITS OWN, so the daemon's writing connection
// never waits for it. Every write of the daemon queues for that
// connection, and a pass that shared it made each of them wait out its commits'
// disk flushes and the copies of the write-ahead log into the database, which
// have no bound: 39 to 264 ms at the longest, measured on 2026-12-23 over the
// 209 stored runs with test output, on a host at load 13 to 32.
//
// What a pass can still make the daemon wait for is the database's write lock,
// and only when the daemon writes: a reader of the write-ahead log waits for no
// writer. THE TWO TAKE TURNS (inTurn), so a write waits for one transaction of a
// pass and never a second: SQLite alone has a refused writer sleep and ask
// again, and a pass can take the lock anew in every sleep. A write takes its
// turn before the daemon's connection, so no readOnWriter waits behind one that
// waits.
//
// THE DAEMON'S WRITES SHARE THEIR TURN, and queue for its connection together
// as they would with no pass. The pool hands a freed connection to any one of
// its waiters, so writes let through one at a time would each start again
// behind the rest.
//
// That one transaction is kept from the disk as far as SQLite lets it be:
//
//   - Its commit is not flushed. A power cut can then undo the last commits of a
//     pass and nothing else: the log is read back in order, so every commit of
//     the daemon's own still flushes itself with all before it. So a pass makes
//     on this connection only what a later start repeats.
//   - Its commit copies nothing from the log into the database. The pass does
//     that between two transactions (copyLog), out of its turn, which blocks no
//     reader and no writer.
//   - The first commit after a copy starts the log over, and SQLite flushes the
//     log's new header there whatever the setting, with next to nothing else to
//     write. So the pass copies the log once much has gathered in it
//     (copyLogAt) and not after each transaction.

// The pragmas of a pass's connection leave its commits unflushed (consistent,
// in the write-ahead log's mode, but the last of them undone by a power cut) and
// without a copy of the log into the database.
const (
	unflushedPragma = "&_pragma=synchronous(NORMAL)"
	uncopiedPragma  = "&_pragma=wal_autocheckpoint(0)"
)

// copyLogAt is how much a pass writes before it copies the log: half of the 1000
// pages of 4 KiB at which a commit of the daemon's copies the log itself.
const copyLogAt = 2 << 20

// wholeTurn is the turn a pass takes, alone; a write of the daemon's takes a
// sharedTurn of it.
const (
	wholeTurn  = math.MaxInt64
	sharedTurn = 1
)

// inTurn runs RUN once it is this store's turn to write the file. Turns are
// taken in the order they were asked for, so a write that comes while a pass
// waits goes after it, and every write that waited out a pass goes before its
// next. A turn ends with RUN however that ends, and RUN is told when it began. A
// wait its caller gave up answers ctx's error, RUN never having run.
func (s *store) inTurn(ctx context.Context, op string, fields dlog.Context, run func(taken time.Time) error) error {
	share := int64(sharedTurn)
	if s.apart {
		share = wholeTurn
	}
	if err := s.writeTurn.Acquire(ctx, share); err != nil {
		return err
	}
	taken := s.now()
	defer func() {
		s.writeTurn.Release(share)
		if held := s.now().Sub(taken); s.apart && held >= connHoldBudget {
			s.log.Info(op, "a background pass held its turn to write the state database past the budget; every write of the daemon waited behind it",
				dlog.Merge(fields, dlog.Context{"held_ms": held.Milliseconds(), "budget_ms": connHoldBudget.Milliseconds()}))
		}
	}()
	return run(taken)
}

// waitedForAPass answers FIELDS with how long a write waited for its turn, when
// that is a millisecond or more. The records of a long wait name what held the
// connection meanwhile (connUse), and a pass holds another.
func waitedForAPass(fields dlog.Context, waited time.Duration) dlog.Context {
	if waited < time.Millisecond {
		return fields
	}
	return dlog.Merge(fields, dlog.Context{"waited_for_a_pass_ms": waited.Milliseconds()})
}

// passStore opens a second writing store on the file, for one background pass
// under operation OP, and what closes it. A database in memory belongs to this
// handle alone (Changes), and has no log and no disk to wait for, so a pass over
// one runs on the handle itself.
func (s *store) passStore(ctx context.Context, op string, fields dlog.Context) (*store, func(), error) {
	return s.passStoreFlushing(ctx, op, fields, unflushedPragma)
}

// passStoreFlushing is passStore with FLUSHING, the pragmas that say how far the
// pass's commits are flushed. A handle opened without flushes has none.
func (s *store) passStoreFlushing(ctx context.Context, op string, fields dlog.Context, flushing string) (*store, func(), error) {
	if s.keeper != nil {
		return s, func() {}, nil
	}
	dsn := writingDSNFor(s.path, s.unsynced) + uncopiedPragma
	if !s.unsynced {
		dsn += flushing
	}
	pass, err := openStore(ctx, s.path, dsn, false, []Option{WithLogger(s.log), WithTemporaryGuard(s.temporary)})
	if err != nil {
		ctxend.Log(err, s.log, dlog.LevelInfo, op, logsite.Msg("the daemon ended before a background pass had its connection to the state database"),
			logsite.Msg("could not open a background pass's own connection to the state database; the pass does not run"), withError(fields, err))
		return nil, nil, fmt.Errorf("wsm: open a connection for a background pass: %w", err)
	}
	pass.writeTurn, pass.apart, pass.now = s.writeTurn, true, s.now
	return pass, func() { s.closePassStore(pass, op, fields) }, nil
}

// copyLog copies the write-ahead log into the database, as far as no reader
// still needs the pages it would replace. A database in memory has no log.
func (s *store) copyLog(ctx context.Context, op string, fields dlog.Context) error {
	if s.keeper != nil {
		return nil
	}
	return s.readOnWriter(ctx, op, fields, func(ctx context.Context) error {
		var busy, logged, copied int
		if err := s.q(ctx).QueryRowContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`).Scan(&busy, &logged, &copied); err != nil {
			return fmt.Errorf("wsm: copy the write-ahead log into the database: %w", err)
		}
		s.log.Debug(op, "copied the write-ahead log into the database", dlog.Merge(fields, dlog.Context{"pages": logged, "copied": copied, "busy": busy != 0}))
		return nil
	})
}

// closePassStore closes a background pass's connection. One that fails is
// recorded, and changes nothing the pass wrote.
func (s *store) closePassStore(pass io.Closer, op string, fields dlog.Context) {
	if err := pass.Close(); err != nil {
		s.log.Error(op, "could not close a background pass's connection to the state database", withError(fields, err))
	}
}
