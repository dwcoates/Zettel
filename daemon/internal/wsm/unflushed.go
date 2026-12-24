package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/logging/logsite"
)

// A BACKGROUND PASS WAITS FOR NO DISK WHILE IT HOLDS THE ONE CONNECTION. A
// commit flushes the write-ahead log to disk, and the commit that fills the log
// also copies it into the database and flushes that; both waits are the host's
// and have no bound. Measured on 2026-12-23 over the 209 stored runs with test
// output, on a host at load 13 to 32: with SQLite's own flushes the longest
// commit of a pass took 39 to 264 ms, always a flush; with none it took 39 ms
// at most in six passes, and its statements 24 ms.
//
// So a pass's commits are not flushed (writeUnflushed), and the log is copied
// into the database once, after the pass, on a connection of its own
// (withoutCheckpoints). A power cut can then undo the last moves it made and
// nothing else: the log is read back in order, so every ordinary commit still
// flushes itself with all before it, a pass's completion record included, and a
// pass repeats a move that was undone.

// syncNormal is PRAGMA synchronous's NORMAL: in the write-ahead log's mode a
// commit is not flushed, and stays consistent.
const syncNormal = 1

// writeUnflushed is write for a commit a power cut may undo: one whose work a
// later start repeats.
func (s *store) writeUnflushed(ctx context.Context, op string, fields dlog.Context, fn func(context.Context, *sql.Tx) error) error {
	return s.writeHolding(ctx, op, fields, func(ctx context.Context) error {
		return s.unflushed(ctx, op, fields, func() error { return s.writeTx(ctx, op, fields, fn) })
	})
}

// unflushed runs RUN with the held connection's commits not flushed, and gives
// it back as it was. A handle that flushes less already is left alone.
func (s *store) unflushed(ctx context.Context, op string, fields dlog.Context, run func() error) error {
	level, err := s.pragma(ctx, s.q(ctx), `PRAGMA synchronous`)
	if err != nil {
		s.writeEnded(err, op, logsite.Msg("could not read whether the connection flushes its commits; nothing was written"), withError(fields, err))
		return fmt.Errorf("wsm: read whether commits are flushed: %w", err)
	}
	if level <= syncNormal {
		return run()
	}
	if _, err := s.pragma(ctx, s.q(ctx), fmt.Sprintf(`PRAGMA synchronous = %d`, syncNormal)); err != nil {
		s.writeEnded(err, op, logsite.Msg("could not leave the connection's commits unflushed; nothing was written"), withError(fields, err))
		return fmt.Errorf("wsm: leave commits unflushed: %w", err)
	}
	err = run()
	// EVERY OTHER WRITE IS FLUSHED, whatever ended this one.
	if _, restore := s.pragma(context.WithoutCancel(ctx), s.q(ctx), fmt.Sprintf(`PRAGMA synchronous = %d`, level)); restore != nil {
		s.log.Error(op, "could not have the connection flush its commits again; a power cut can undo later writes", withError(fields, restore))
		err = errors.Join(err, fmt.Errorf("wsm: flush commits again: %w", restore))
	}
	return err
}

// withoutCheckpoints runs PASS with no commit on the store's connection copying
// the write-ahead log into the database, then has a connection of its own copy
// what PASS wrote. A checkpoint blocks neither readers nor the writer. A pass
// the daemon's exit cut leaves the log to the close of the database.
func (s *store) withoutCheckpoints(ctx context.Context, op string, fields dlog.Context, pass func() error) error {
	pages, err := s.checkpointEvery(ctx, op, fields, `PRAGMA wal_autocheckpoint`)
	if err != nil {
		return err
	}
	if _, err := s.checkpointEvery(ctx, op, fields, `PRAGMA wal_autocheckpoint = 0`); err != nil {
		return err
	}
	err = pass()
	if ctx.Err() == nil {
		s.checkpointApart(ctx, op, fields)
	}
	_, restore := s.checkpointEvery(context.WithoutCancel(ctx), op, fields, fmt.Sprintf(`PRAGMA wal_autocheckpoint = %d`, pages))
	return errors.Join(err, restore)
}

// checkpointEvery runs PRAGMA, wal_autocheckpoint read or set, and answers the
// pages of log it stands at.
func (s *store) checkpointEvery(ctx context.Context, op string, fields dlog.Context, pragma string) (pages int, err error) {
	err = s.read(ctx, op, fields, func(ctx context.Context) (err error) {
		pages, err = s.pragma(ctx, s.q(ctx), pragma)
		return err
	})
	return pages, err
}

// runPragma runs PRAGMA, which reads or sets one number, on q and answers the
// number it says stands, 0 from one that says nothing as it sets.
func runPragma(ctx context.Context, q connQuerier, pragma string) (value int, err error) {
	if err := q.QueryRowContext(ctx, pragma).Scan(&value); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("wsm: %s: %w", pragma, err)
	}
	return value, nil
}

// checkpointApart copies the write-ahead log into the database on a connection
// of its own. One that fails is recorded and loses nothing: the log holds what
// it did not copy, and the store's next checkpoint takes it up.
func (s *store) checkpointApart(ctx context.Context, op string, fields dlog.Context) {
	if s.keeper != nil {
		return // a database in memory has no log
	}
	if err := s.checkpoint(ctx); err != nil {
		ctxend.Log(err, s.log, dlog.LevelInfo, op, logsite.Msg("the daemon ended before the write-ahead log was copied into the database"),
			logsite.Msg("could not copy the write-ahead log into the database apart from the store's connection; its next checkpoint does"), withError(fields, err))
	}
}

// checkpoint runs one checkpoint on a connection opened for it.
func (s *store) checkpoint(ctx context.Context) (err error) {
	db, err := sql.Open("sqlite", writingDSNFor(s.path, s.unsynced))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, db.Close()) }()
	_, err = db.ExecContext(ctx, `PRAGMA wal_checkpoint(PASSIVE)`)
	return err
}
