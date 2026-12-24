package seats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// A RANK'S LINE MOVES IN THE ORDER ITS TAKERS CAME. Waiting takers used to
// block on one lock, and the kernel hands a lock to whichever of its waiters it
// likes: at 22:11 on 2026-12-23 runs that had just come took seats past one that
// had waited since 21:49. So each taker holds a ticket, a file of its own locked
// for as long as it stands in line, numbered after every ticket held when it
// came. It waits on the ticket just before its own, and only on that one, until
// none before its own is held.
//
//   - A NUMBER IS NEVER HELD TWICE. A ticket is numbered, made and locked under
//     the pool's turnstile, and a ticket left by a taker that died is removed
//     only there.
//   - A TAKER THAT LEAVES FROM THE MIDDLE CHANGES NOBODY'S ORDER. Whoever waited
//     on its ticket looks again for the one before its own, and waits on that.
//   - A TAKER THAT DIES HOLDS UP NOBODY, since the kernel lets its ticket's lock
//     go.

// ticket is one taker's place in its rank's line.
type ticket struct {
	pool Pool
	n    int
	f    *os.File
}

// ticketPrefix begins the name of every ticket of rank's line.
func (p Pool) ticketPrefix(rank int) string {
	return fmt.Sprintf("%s.ticket-%d.", p.Prefix, rank)
}

// ticketPath is the file of ticket n of rank's line.
func (p Pool) ticketPath(rank, n int) string {
	return filepath.Join(p.Dir, p.ticketPrefix(rank)+strconv.Itoa(n))
}

// joinLine takes the next ticket of me's rank's line.
func (p Pool) joinLine(me Holder) (*ticket, error) {
	turnstile, err := p.lock(p.turnstilePath(), syscall.LOCK_EX)
	if err != nil {
		return nil, err
	}
	t, err := p.nextTicket(me)
	if closeErr := turnstile.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("let the %s seats' turnstile go: %w", p.What, closeErr))
	}
	if err != nil && t != nil {
		return nil, errors.Join(err, t.leave())
	}
	return t, err
}

// nextTicket makes the ticket after every one held. The caller holds the
// turnstile.
func (p Pool) nextTicket(me Holder) (*ticket, error) {
	last, err := p.lastTicketBelow(me.Rank, -1)
	if err != nil {
		return nil, err
	}
	t := &ticket{pool: p, n: last + 1}
	// No taker holds this file. At most the abandoned wait of a cut taker does,
	// for the moment awaitTicket takes to close it.
	if t.f, err = p.lock(p.ticketPath(me.Rank, t.n), syscall.LOCK_EX); err != nil {
		return nil, fmt.Errorf("take ticket %d for the %s seats: %w", t.n, p.What, err)
	}
	// The ticket names who holds it, for a person reading a line that does not
	// move.
	if err := writeHolder(t.f, me); err != nil {
		return nil, errors.Join(err, t.leave())
	}
	return t, nil
}

// lastTicketBelow answers the highest held ticket of rank's line below n, or of
// the whole line when n is negative; -1 when there is none. It removes every
// ticket it finds that nobody holds. The caller holds the turnstile.
func (p Pool) lastTicketBelow(rank, n int) (int, error) {
	entries, err := os.ReadDir(p.Dir)
	if err != nil {
		return 0, fmt.Errorf("read the line for the %s seats: %w", p.What, err)
	}
	last := -1
	for _, e := range entries {
		number, isTicket := strings.CutPrefix(e.Name(), p.ticketPrefix(rank))
		if !isTicket {
			continue
		}
		i, err := strconv.Atoi(number)
		if err != nil || i < 0 {
			return 0, fmt.Errorf("the line for the %s seats holds %s, which is no ticket", p.What, filepath.Join(p.Dir, e.Name()))
		}
		if n >= 0 && i >= n {
			continue
		}
		held, err := p.ticketHeld(rank, i)
		if err != nil {
			return 0, err
		}
		if held {
			last = max(last, i)
		}
	}
	return last, nil
}

// ticketHeld answers whether a taker stands in line with ticket i of rank, and
// removes the ticket when none does.
func (p Pool) ticketHeld(rank, i int) (bool, error) {
	path := p.ticketPath(rank, i)
	f, err := p.lock(path, syscall.LOCK_EX|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	return false, (&ticket{pool: p, n: i, f: f}).leave()
}

// awaitHead waits until no ticket before t is held, stating the wait first.
func (p Pool) awaitHead(t *ticket, a Admission) error {
	stated := false
	for {
		before, err := p.ticketBefore(a.Me.Rank, t.n)
		if err != nil || before < 0 {
			return err
		}
		if !stated {
			wait, err := p.heldNow(InLine)
			if err != nil {
				return err
			}
			if err := a.Waiting(wait); err != nil {
				return err
			}
			stated = true
		}
		if err := untilCut(a.Cut, p, func() error { return p.awaitTicket(a.Me.Rank, before) }); err != nil {
			return err
		}
	}
}

// ticketBefore answers the ticket t's holder waits on: the highest one held
// before n, or -1 when n is the head of its rank's line.
func (p Pool) ticketBefore(rank, n int) (int, error) {
	turnstile, err := p.lock(p.turnstilePath(), syscall.LOCK_EX)
	if err != nil {
		return 0, err
	}
	before, err := p.lastTicketBelow(rank, n)
	if closeErr := turnstile.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("let the %s seats' turnstile go: %w", p.What, closeErr))
	}
	return before, err
}

// awaitTicket blocks until ticket n of rank's line is let go. One already gone
// from the directory was let go.
func (p Pool) awaitTicket(rank, n int) error {
	path := p.ticketPath(rank, n)
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("open ticket %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return errors.Join(fmt.Errorf("wait for ticket %s: %w", path, err), f.Close())
	}
	return f.Close()
}

// leave gives the ticket up: its file first, while its lock is still held, so
// the file removed is always the ticket's own.
func (t *ticket) leave() error {
	var errs []error
	if err := os.Remove(t.f.Name()); err != nil {
		errs = append(errs, fmt.Errorf("remove the %s seats' ticket: %w", t.pool.What, err))
	}
	if err := t.f.Close(); err != nil {
		errs = append(errs, fmt.Errorf("let the %s seats' ticket %s go: %w", t.pool.What, t.f.Name(), err))
	}
	return errors.Join(errs...)
}
