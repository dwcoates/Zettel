package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"zettel/logging/clock"
)

// readpool.go: every read runs under a LEASE on the read pool, so the file
// underneath the pool can be changed while the store serves (rewriteswap.go).
//
// WHAT A LEASE IS. A read takes one before it asks the pool for a connection
// and gives it back when its rows or its transaction have ended. While any
// lease is out the pool keeps its file. The rewrite's swap stops new leases,
// waits for the ones that are out, and then puts a pool on the new file in
// place: a read that arrives meanwhile waits, starts on the new file, and sees
// no error.
//
// A LEASE IS NEVER HELD ACROSS A WAIT FOR ANOTHER ONE, OR FOR THE WRITER. The
// swap holds the write slot while it waits for the leases, so a read that
// waited for the slot, or for a second lease, would stand still with it for the
// whole of the swap's bound. TestAReadLeaseIsNeverHeldAcrossAWait holds it
// against the package's source.

// errReadsStillRunning is a stop whose bound ran out with leases still out.
var errReadsStillRunning = errors.New("reads were still in flight when the bound on waiting for them ran out")

// ErrReadsStopped is a read whose caller gave up while a rewrite put another file
// under the read pool. The database is well, and the next read is served.
var ErrReadsStopped = errors.New("the read waited for the database file to be replaced")

// readPool is the store's read pool behind its leases.
type readPool struct {
	mu   sync.Mutex
	pool *sql.DB
	// out is how many leases are held.
	out int
	// stopped is non-nil while no lease is given; it is closed when they are
	// given again, so every waiting read wakes at once.
	stopped chan struct{}
	// idle holds one channel per waiter for the instant no lease is out.
	idle []chan struct{}
}

func newReadPool(pool *sql.DB) *readPool { return &readPool{pool: pool} }

// lease waits until reads are served and answers the pool with the release its
// holder owes. The release may be called more than once; only the first counts.
func (p *readPool) lease(ctx context.Context) (*sql.DB, func(), error) {
	for {
		p.mu.Lock()
		if p.stopped == nil {
			p.out++
			pool := p.pool
			p.mu.Unlock()
			return pool, sync.OnceFunc(p.giveBack), nil
		}
		served := p.stopped
		p.mu.Unlock()
		select {
		case <-served:
		case <-ctx.Done():
			return nil, nil, fmt.Errorf("%w: %w", ErrReadsStopped, ctx.Err())
		}
	}
}

func (p *readPool) giveBack() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.out--
	if p.out > 0 {
		return
	}
	for _, waiter := range p.idle {
		close(waiter)
	}
	p.idle = nil
}

// waitIdle returns at an instant no lease is out, or with the bound's or the
// caller's end. It stops nothing: a read may begin the moment it returns.
func (p *readPool) waitIdle(ctx context.Context, bound time.Duration) error {
	p.mu.Lock()
	if p.out == 0 {
		p.mu.Unlock()
		return nil
	}
	waiter := make(chan struct{})
	p.idle = append(p.idle, waiter)
	p.mu.Unlock()
	bounded, cancel := clock.System{}.WithTimeoutCause(ctx, bound, errReadsStillRunning)
	defer cancel()
	select {
	case <-waiter:
		return nil
	case <-bounded.Done():
		return context.Cause(bounded)
	}
}

// stop gives no more leases and waits for the ones that are out, at most bound.
// When it fails, reads are served again before it returns.
func (p *readPool) stop(ctx context.Context, bound time.Duration) error {
	p.mu.Lock()
	if p.stopped != nil {
		p.mu.Unlock()
		panic("shim-store db: the read pool is already stopped")
	}
	p.stopped = make(chan struct{})
	p.mu.Unlock()
	if err := p.waitIdle(ctx, bound); err != nil {
		p.serve(nil)
		return err
	}
	return nil
}

// serve gives leases again, on pool when it is not nil and otherwise on the
// one the reads were stopped on.
func (p *readPool) serve(pool *sql.DB) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if pool != nil {
		p.pool = pool
	}
	close(p.stopped)
	p.stopped = nil
}

// leases is how many leases are out.
func (p *readPool) leases() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.out
}

// current is the pool itself, for its statistics and its close.
func (p *readPool) current() *sql.DB {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.pool
}

// leasedRows are a query's rows holding the read's lease until Close. Close is
// owed on every path, as it is for the rows themselves.
type leasedRows struct {
	*sql.Rows
	release func()
}

// Close closes the rows, which returns their connection, then the lease.
func (r *leasedRows) Close() error {
	defer r.release()
	return r.Rows.Close()
}

// QueryContext runs a query under a lease its rows hold until they are closed.
func (p *readPool) QueryContext(ctx context.Context, query string, args ...any) (*leasedRows, error) {
	pool, release, err := p.lease(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := pool.QueryContext(ctx, query, args...)
	if err != nil {
		release()
		return nil, err
	}
	return &leasedRows{Rows: rows, release: release}, nil
}

// queryRow runs a query of at most one row under a lease and scans it into
// dest. No row is sql.ErrNoRows, as sql.Row answers it.
func (p *readPool) queryRow(ctx context.Context, dest []any, query string, args ...any) error {
	pool, release, err := p.lease(ctx)
	if err != nil {
		return err
	}
	defer release()
	return pool.QueryRowContext(ctx, query, args...).Scan(dest...)
}

// begin opens a read transaction under a lease. The release is owed after the
// transaction has ended, exactly as beginWrite's is.
func (p *readPool) begin(ctx context.Context) (*sql.Tx, func(), error) {
	pool, release, err := p.lease(ctx)
	if err != nil {
		return nil, nil, err
	}
	tx, err := pool.BeginTx(context.WithoutCancel(ctx), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		release()
		return nil, nil, err
	}
	return tx, release, nil
}
