package wsm

import (
	"context"
	"database/sql"
	"fmt"

	"zettel/daemon/internal/dlog"
)

// A NEW FORM OF STORED DATA IS WRITTEN ONLY ONCE NO BUILD FROM BEFORE IT CAN
// READ THE FILE AGAIN. A handover lasts as long as a busy turn holds a
// workspace on the outgoing daemon, hours on some nights, and three daemons
// can run at once; what the successor writes in a form the older build has no
// descriptor for, that build refuses for as long as it runs. A layout step
// alone cannot say when that is over: it runs at the join, while the older
// daemon still serves.
//
// So the file states it. `layout.alone_through` is the newest layout at which
// a daemon has been the only one on the file. A build of an older layout
// refuses to open such a file (a downgrade is not a migration) and none was
// running when the statement was made, so none reads it after. A writer of a
// form layout N introduced reads the statement INSIDE its own transaction
// (readsOnlyFrom) and writes the older form until it reaches N.
//
// It is stated by a daemon that knows it is the last (RecordAlone), and that
// looked for others only AFTER it had stamped the file: a successor once its
// older daemons have ended, and an ordinary boot once every daemon it finds
// running has (rollout.StateAlone). No open states it, because an older daemon
// can open the file between a look made before the stamp and the stamp itself.
// A daemon that cannot tell states nothing, the older form stands, and the next
// daemon states it. A file this build creates holds no older form, so it is
// created with the statement.

// aloneThroughLayout is the layout that gave the file the statement.
const aloneThroughLayout = 269

// aloneThroughDDL gives the layout row the statement, NULL until a daemon has
// been alone on the file.
const aloneThroughDDL = `ALTER TABLE layout ADD COLUMN alone_through INTEGER;`

// opAlone is the operation the statement's records carry.
const opAlone = "daemon.wsm.alone"

// RecordAlone states that this daemon is the only one on the file: no build
// from before this one's layout runs on it, and none can open it again. The
// caller knows it to be so. The statement never goes down: a file that
// already states a newer layout keeps it. Once it stands, the Alone latch
// closes.
//
// IT STATES NO MORE THAN THE FILE'S STAMP REFUSES. An older build is turned away
// by the stamp's two numbers alone (refuseLayout), so on a file whose last steps
// are contracts that failed to run, the builds between the stamp and this one
// can still open it, and the statement stops at the stamp.
func (s *store) RecordAlone(ctx context.Context) error {
	fields := dlog.Context{"path": s.path, "layout": LayoutVersion}
	if s.ReadOnly() {
		s.log.Error(opAlone, "a read-only handle was asked to state that this daemon is alone on the file; nothing is stated", withError(fields, ErrReadOnly))
		return fmt.Errorf("wsm: state that this daemon is alone on %q: %w", s.path, ErrReadOnly)
	}
	// A MIGRATION LIST THAT ENDS BEFORE THE STATEMENT'S OWN LAYOUT has nowhere
	// to make it, which only a test's shortened list does (withStepsThrough).
	if LayoutVersion < aloneThroughLayout {
		return nil
	}
	through, refused := 0, 0
	err := s.read(ctx, opAlone, fields, func(ctx context.Context) (err error) {
		if through, err = aloneThrough(ctx, s.q(ctx)); err != nil {
			return err
		}
		stamp, err := s.layoutStamp(ctx)
		refused = min(LayoutVersion, stamp.AdditiveThrough)
		return err
	})
	if err != nil {
		return err
	}
	fields["stated"] = refused
	if through < refused {
		err := s.write(ctx, opAlone, fields, func(ctx context.Context, tx *sql.Tx) error {
			_, err := tx.ExecContext(ctx, `UPDATE layout SET alone_through = ? WHERE id = 1 AND COALESCE(alone_through, 0) < ?`, refused, refused)
			return err
		})
		if err != nil {
			return err
		}
		s.log.Info(opAlone, "this daemon is the only one on the state database; stored data takes the forms only its layout and newer ones read", dlog.Merge(fields, dlog.Context{"before": through}))
	}
	s.aloneOnce.Do(func() { close(s.alone) })
	return nil
}

// Alone answers the latch that closes once THIS handle has stated that its
// daemon is the only one on the file (RecordAlone). What moves stored data to
// a newer form waits on it. It never closes on a handle whose daemon could
// not tell.
func (s *store) Alone() <-chan struct{} { return s.alone }

// aloneThrough reads the statement through q, 0 when no daemon has made it.
func aloneThrough(ctx context.Context, q stampReader) (int, error) {
	var through sql.NullInt64
	if err := q.QueryRowContext(ctx, `SELECT alone_through FROM layout WHERE id = 1`).Scan(&through); err != nil {
		return 0, fmt.Errorf("wsm: read which builds can still read the state database: %w", err)
	}
	return int(through.Int64), nil
}

// readsOnlyFrom reports, as the transaction or connection q sees the file,
// whether no build from before LAYOUT can read it again: the question every
// writer of a form that layout introduced asks inside its own transaction.
func readsOnlyFrom(ctx context.Context, q stampReader, layout int) (bool, error) {
	through, err := aloneThrough(ctx, q)
	return through >= layout, err
}
