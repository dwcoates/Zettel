package wsm

import (
	"context"
	"database/sql"
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sqlrows"
)

// zettelSessionDDL is Zettel's SESSION (owner ruling, 2026-10-06) as
// a fresh file declares it: when it began and what began it, durable so a
// daemon restart under the same Emacs keeps it.
//
// It is a SINGLETON (CHECK (id = 1)): there is one session at a time, and a
// new one replaces the row whole. `began` is the arm of
// frontend.v1.TopbarZettelSession.began, spelled.
//
// A FILE OLDER THAN LAYOUT 26 REACHES THIS SHAPE BY TWO STEPS: layout 21
// created the table with the vendor traffic counted since the session began
// (zettelSessionLayout21DDL), and layout 26 dropped those two columns
// (zettelSessionDropTrafficDDL) when the traffic measurement was removed.
// TestAMigratedSessionTableMatchesAFreshOne keeps the two routes to one shape.
const zettelSessionDDL = `
CREATE TABLE zettel_session (
  id             INTEGER PRIMARY KEY CHECK (id = 1),
  started_at     INTEGER NOT NULL,
  began          TEXT NOT NULL CHECK (began IN ('login', 'editor_start'))
);
`

// zettelSessionLayout21DDL is the layout-21 step exactly as it shipped:
// the session table with the vendor traffic counted since it began. Layout 26
// drops the traffic again (zettelSessionDropTrafficDDL); the text is kept
// because a file older than layout 21 still migrates through it.
const zettelSessionLayout21DDL = `
CREATE TABLE zettel_session (
  id             INTEGER PRIMARY KEY CHECK (id = 1),
  started_at     INTEGER NOT NULL,
  began          TEXT NOT NULL CHECK (began IN ('login', 'editor_start')),
  bytes_received INTEGER NOT NULL CHECK (bytes_received >= 0),
  bytes_sent     INTEGER NOT NULL CHECK (bytes_sent >= 0)
);
`

// zettelSessionDropTrafficDDL is the layout-26 step: the session's vendor
// traffic is REMOVED (owner ruling, 2026-10-06: the traffic measurement is
// dropped in its entirety). Its sampler held one kernel network-statistics
// control socket per vendor process, opened without close-on-exec, so every
// daemon generation leaked them into its successor and children, where
// nobody read them; they filled and are the inferred cause of the kernel's
// network buffer (mbuf) exhaustion that froze the owner's keyboard.
//
// The step is BREAKING: the build before it reads and writes both columns.
// Dropping them is lossless in the only sense that matters: nothing in this
// build reads a byte count, and no fresh file declares them.
const zettelSessionDropTrafficDDL = `
ALTER TABLE zettel_session DROP COLUMN bytes_sent;
ALTER TABLE zettel_session DROP COLUMN bytes_received;
`

// ZettelSession loads the session, reporting false when none has begun.
func (s *store) ZettelSession(ctx context.Context) (ZettelSession, bool, error) {
	var (
		out   ZettelSession
		found bool
	)
	err := s.read(ctx, "daemon.wsm.zettel_session", dlog.Context{}, func(ctx context.Context) error {
		var (
			startedAt int64
			began     string
		)
		err := s.q(ctx).QueryRowContext(ctx,
			`SELECT started_at, began FROM zettel_session WHERE id = 1`).
			Scan(&startedAt, &began)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return nil
		case err != nil:
			return err
		}
		out = ZettelSession{
			StartedAt: sqlrows.FromNanos(startedAt),
			Began:     SessionBegan(began),
		}
		if err := out.Validate(); err != nil {
			return &DecodeError{Table: "zettel_session", Row: "1", Err: err}
		}
		found = true
		return nil
	})
	return out, found, err
}

// PutZettelSession replaces the session whole.
func (s *store) PutZettelSession(ctx context.Context, session ZettelSession) error {
	const op = "daemon.wsm.put_zettel_session"
	fields := session.LogContext()
	if err := session.Validate(); err != nil {
		s.log.Error(op, "refused a session the table cannot hold", withError(fields, err))
		return err
	}
	return s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx,
			`INSERT INTO zettel_session (id, started_at, began) VALUES (1, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET started_at = excluded.started_at, began = excluded.began`,
			sqlrows.Nanos(session.StartedAt), string(session.Began))
		return err
	})
}
