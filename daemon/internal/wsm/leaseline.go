package wsm

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/daemon/internal/sqlrows"
	"zettel/logging/logsite"
)

// LEASES ASKED FOR TOGETHER ARE TAKEN IN ONE TRANSACTION.
//
// A handover holds the intake of every workspace at once, some fifty of them,
// each by a lease of its own taken when that workspace's dispatch has drained
// (handover.Intake.Quiesce). One transaction each made the last of them wait for
// all the others. So an acquisition joins a line, and whatever stands in it once
// a transaction has the connection is decided in that transaction. Nothing waits
// for others to come: one acquisition alone has a transaction of its own.
//
// Fifty-two leases on the live store's disk held the connection 0.34 ms at the
// median and 0.66 ms at most in one transaction, against 5.1 ms in all and
// 2.3 ms for the longest one taken in turn (2026-12-26).
//
// WHAT AN ACQUISITION IS TOLD IS WHAT THE FILE HOLDS. It is answered only once
// its transaction has committed or failed. A lease refused (held already, or its
// workspace finished or gone) wrote nothing and keeps none of the others from
// being taken; any other failure takes none of them, and each is told so. Two
// asked for one workspace are decided in the order they came.

// leaseRequest is one acquisition in line.
type leaseRequest struct {
	want   Lease
	fields dlog.Context
	// got and err are the answer, read once done is closed.
	got  Lease
	err  error
	done chan struct{}
}

// leaseLine is the acquisitions no transaction has taken yet.
type leaseLine struct {
	mu      sync.Mutex
	waiting []*leaseRequest
	// served is whether a goroutine is taking what waits.
	served bool
	// giveUp ends the wait of the transaction that is to take what waits. It
	// is nil once that one has, so nothing cuts a transaction short that
	// others are in.
	giveUp context.CancelFunc
}

// join puts R in line, answering whether its caller is to have the line served.
func (l *leaseLine) join(r *leaseRequest) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.waiting = append(l.waiting, r)
	serve := !l.served
	l.served = true
	return serve
}

// begin answers the context the next transaction waits under and what it is for,
// and false when nothing waits, which ends the serving.
func (l *leaseLine) begin() (context.Context, context.CancelFunc, dlog.Context, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.waiting) == 0 {
		l.served = false
		return nil, nil, nil, false
	}
	fields := l.waiting[0].fields
	if len(l.waiting) > 1 {
		workspaces := make([]string, len(l.waiting))
		for i, r := range l.waiting {
			workspaces[i] = string(r.want.Workspace)
		}
		fields = dlog.Context{"workspaces": strings.Join(workspaces, ",")}
	}
	// The wait is nobody's alone, so it ends when everybody has left it.
	ctx, giveUp := context.WithCancel(context.Background())
	l.giveUp = giveUp
	return ctx, giveUp, fields, true
}

// take takes everything that waits, for the transaction that waited under CTX.
// It answers CTX's error, taking nothing, when everybody that one was for has
// left: a request that has come since is the next one's. What is taken is answered from then on by the
// transaction alone.
func (l *leaseLine) take(ctx context.Context) ([]*leaseRequest, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	taken := l.waiting
	l.waiting, l.giveUp = nil, nil
	return taken, nil
}

// leave takes R out of line, answering false when a transaction has it already.
func (l *leaseLine) leave(r *leaseRequest) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	at := slices.Index(l.waiting, r)
	if at < 0 {
		return false
	}
	l.waiting = slices.Delete(l.waiting, at, at+1)
	if len(l.waiting) == 0 && l.giveUp != nil {
		l.giveUp()
	}
	return true
}

// acquireInLine takes WANT in the next transaction that takes leases. A caller
// that gives up while it waits leaves with nothing taken; once a transaction has
// its request it waits for that one's end, because only the end says whether the
// lease is held.
func (s *store) acquireInLine(ctx context.Context, op string, want Lease, fields dlog.Context) (Lease, error) {
	if err := s.refuseInsideOperation(ctx, op, fields); err != nil {
		return Lease{}, err
	}
	if err := ctx.Err(); err != nil {
		return Lease{}, s.leftLeaseLine(op, err, fields)
	}
	r := &leaseRequest{want: want, fields: fields, done: make(chan struct{})}
	if s.leaseLine.join(r) {
		inflight.Go(s.serveLeaseLine)
	}
	select {
	case <-r.done:
	case <-ctx.Done():
		if s.leaseLine.leave(r) {
			return Lease{}, s.leftLeaseLine(op, ctx.Err(), fields)
		}
		<-r.done
	}
	return r.got, r.err
}

// leftLeaseLine records an acquisition whose caller gave up before a
// transaction had it, and answers its error.
func (s *store) leftLeaseLine(op string, cause error, fields dlog.Context) error {
	err := fmt.Errorf("wsm: wait to take a lease: %w", cause)
	s.writeEnded(cause, op, logsite.Msg("gave up waiting to take a lease"), withError(fields, err))
	return err
}

// serveLeaseLine takes what stands in line, one transaction after another, until
// nothing does.
func (s *store) serveLeaseLine() {
	for {
		ctx, giveUp, fields, ok := s.leaseLine.begin()
		if !ok {
			return
		}
		s.takeLeasesInLine(ctx, fields)
		giveUp()
	}
}

// takeLeasesInLine decides everything that stands in line when its transaction
// has the connection, and answers each request.
func (s *store) takeLeasesInLine(ctx context.Context, fields dlog.Context) {
	const op = opAcquireLease
	var (
		taken   []*leaseRequest
		refused []error
	)
	waited := ctx
	err := s.write(ctx, op, fields, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		if taken, err = s.leaseLine.take(waited); err != nil {
			return err
		}
		for _, r := range taken {
			r.got, r.err = insertLease(ctx, tx, r.want)
			switch {
			case r.err == nil:
			case isLeaseRefusal(r.err):
				refused = append(refused, r.err)
			default:
				return fmt.Errorf("wsm: take the lease of workspace %s: %w", r.want.Workspace, r.err)
			}
		}
		if len(refused) == len(taken) {
			// Nothing was written, so there is nothing to commit.
			return errors.Join(refused...)
		}
		return nil
	})
	allRefused := len(taken) > 0 && len(refused) == len(taken)
	if taken == nil {
		// The transaction never began: those it was for are told why, unless they
		// all left.
		var left error
		if taken, left = s.leaseLine.take(waited); left != nil {
			return
		}
	}
	for _, r := range taken {
		switch {
		case allRefused:
		case err != nil:
			s.log.Debug(op, "the transaction taking the lease failed; it was not taken", withError(r.fields, err))
			r.got, r.err = Lease{}, err
		case r.err != nil:
			s.log.Debug(op, "the lease was refused; the others asked for with it were taken", withError(r.fields, r.err))
		}
		close(r.done)
	}
}

// isLeaseRefusal reports whether ERR is the store answering that a lease is not
// to be had: it is held, or its workspace is finished or gone.
func isLeaseRefusal(err error) bool {
	var held *LeaseHeldError
	return errors.As(err, &held) || errors.Is(err, ErrFinished) || errors.Is(err, ErrNotFound)
}

// insertLease takes WANT in TX, answering it as it was written, or refuses it,
// having written nothing.
func insertLease(ctx context.Context, tx *sql.Tx, want Lease) (Lease, error) {
	// A WORKSPACE FORGOTTEN MEANWHILE IS ANSWERED, NOT FAILED: the store
	// says in the same transaction that the workspace is gone
	// (ErrNotFound), where the insert below would fail its foreign key, so
	// a caller racing the forget (a shim bounce, 2026-11-20 e2e
	// QueryEofEndsTheTurnAsQueryDied) states the end at its own level.
	// A FINISHED WORKSPACE IS NEVER OCCUPIED BY A HOLDER THAT STARTS OR
	// ENDS ITS SESSION (ErrFinished): a relaunch that read the record
	// open and takes its hold after the finish wrote the record is
	// refused here, in the one transaction that decides it, rather than
	// starting a session for a worktree the finish removed; a second
	// finish has nothing to end. A stand-down's or the drain's hold is
	// still taken: a closed workspace whose shim is still up is stood
	// down under one (drain.sweep), and a merge's hold outlives the
	// workspace it lands.
	if want.Holder.OccupiesOpenOnly() {
		if err := requireOpenWorkspaceRow(ctx, tx, want.Workspace); err != nil {
			return Lease{}, err
		}
	} else if err := requireWorkspaceRow(ctx, tx, want.Workspace); err != nil {
		return Lease{}, err
	}
	current, err := scanLease(tx.QueryRowContext(ctx, `SELECT `+leaseColumns+` FROM leases WHERE workspace_id = ?`, want.Workspace))
	switch {
	case err == nil:
		return Lease{}, &LeaseHeldError{Workspace: want.Workspace, Lease: current.ID, Holder: current.Holder, Policy: current.Policy}
	case !errors.Is(err, sql.ErrNoRows):
		return Lease{}, err
	}
	want.AcquiredAt = time.Now().UTC()
	if _, err := tx.ExecContext(ctx, `INSERT INTO leases (`+leaseColumns+`) VALUES (?, ?, ?, ?, ?)`,
		want.ID, want.Workspace, int(want.Holder), int(want.Policy), sqlrows.Nanos(want.AcquiredAt)); err != nil {
		return Lease{}, err
	}
	return want, nil
}
