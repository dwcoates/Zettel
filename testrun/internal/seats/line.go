package seats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// A RANK'S LINE MOVES IN THE ORDER ITS TAKERS CAME. Waiting takers used to
// block on one lock, and the kernel hands a lock to whichever of its waiters it
// likes: at 22:11 on 2026-12-23 runs that had just come took seats past one that
// had waited since 21:49. So each taker holds a ticket, a file of its own locked
// for as long as it stands in line, numbered after every ticket held when it
// came. It waits on the ticket at the head of the line, looking again each time
// that one is let go, until none before its own is held.
//
//   - A TICKET IS MADE, READ AND REMOVED ONLY UNDER THE POOL'S TURNSTILE, so no
//     number is held twice and no reader finds a ticket half gone. A waiting
//     taker opens the ticket it waits on there too, so it can never come to wait
//     on a later one of the same number.
//   - A TAKER THAT LEAVES FROM THE MIDDLE CHANGES NOBODY'S ORDER: each of the
//     others still waits for every ticket before its own.
//   - A WAITING TAKER KNOWS HOW MANY STAND BEFORE IT, as of the last time the
//     line moved (Wait.Ahead), since every one of them wakes as the head leaves.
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
	held, err := p.tickets(me.Rank)
	if err != nil {
		return nil, err
	}
	t := &ticket{pool: p}
	if len(held) > 0 {
		t.n = held[len(held)-1] + 1
	}
	if t.f, err = p.lock(p.ticketPath(me.Rank, t.n), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("take ticket %d for the %s seats: %w", t.n, p.What, err)
	}
	// The ticket names who holds it, for a person reading a line that does not
	// move.
	if err := writeHolder(t.f, me); err != nil {
		return nil, errors.Join(err, t.drop())
	}
	return t, nil
}

// tickets is every held ticket of rank's line, in its order. It removes every
// ticket it finds that nobody holds. The caller holds the turnstile.
func (p Pool) tickets(rank int) ([]int, error) {
	entries, err := os.ReadDir(p.Dir)
	if err != nil {
		return nil, fmt.Errorf("read the line for the %s seats: %w", p.What, err)
	}
	var line []int
	for _, e := range entries {
		number, isTicket := strings.CutPrefix(e.Name(), p.ticketPrefix(rank))
		if !isTicket {
			continue
		}
		n, err := strconv.Atoi(number)
		if err != nil || n < 0 {
			return nil, fmt.Errorf("the line for the %s seats holds %s, which is no ticket", p.What, filepath.Join(p.Dir, e.Name()))
		}
		held, err := p.ticketHeld(rank, n)
		if err != nil {
			return nil, err
		}
		if held {
			line = append(line, n)
		}
	}
	slices.Sort(line)
	return line, nil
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
	return false, (&ticket{pool: p, n: i, f: f}).drop()
}

// awaitHead waits until no ticket before t is held, stating the wait when it
// begins and each time the line has moved.
func (p Pool) awaitHead(t *ticket, a Admission) error {
	for {
		head, ahead, err := p.ticketsBefore(a.Me.Rank, t.n)
		if err != nil || ahead == 0 {
			return err
		}
		wait, err := p.heldNow(InLine)
		if err == nil {
			wait.Ahead = ahead
			err = a.Waiting(wait)
		}
		if err != nil {
			return errors.Join(err, head.Close())
		}
		if err := untilCut(a.Cut, p, func() error { return awaitTicket(head) }); err != nil {
			return err
		}
	}
}

// ticketsBefore answers how many held tickets of rank's line stand before n, and
// the head of them, open and not locked, for awaitTicket.
func (p Pool) ticketsBefore(rank, n int) (*os.File, int, error) {
	turnstile, err := p.lock(p.turnstilePath(), syscall.LOCK_EX)
	if err != nil {
		return nil, 0, err
	}
	var head *os.File
	line, err := p.tickets(rank)
	before, _ := slices.BinarySearch(line, n)
	if err == nil && before > 0 {
		if head, err = os.Open(p.ticketPath(rank, line[0])); err != nil {
			err = fmt.Errorf("open the ticket at the head of the line for the %s seats: %w", p.What, err)
		}
	}
	if closeErr := turnstile.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("let the %s seats' turnstile go: %w", p.What, closeErr))
		if head != nil {
			err = errors.Join(err, head.Close())
		}
	}
	if err != nil {
		return nil, 0, err
	}
	return head, before, nil
}

// awaitTicket blocks until the ticket open as f is let go, and closes f.
func awaitTicket(f *os.File) error {
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return errors.Join(fmt.Errorf("wait for ticket %s: %w", f.Name(), err), f.Close())
	}
	return f.Close()
}

// LeaveError is a line a taker could not leave cleanly. A taker that was cut
// joins it to ErrCut, so a caller that takes a cut for no failure must still
// tell this one.
type LeaveError struct{ Err error }

func (e *LeaveError) Error() string { return "leave the line: " + e.Err.Error() }

func (e *LeaveError) Unwrap() error { return e.Err }

// leave gives the ticket up. Its lock is let go whatever else fails, so a taker
// that cannot take the turnstile still holds up nobody. A failure is a
// *LeaveError.
func (t *ticket) leave() error {
	turnstile, err := t.pool.lock(t.pool.turnstilePath(), syscall.LOCK_EX)
	if err != nil {
		return &LeaveError{Err: errors.Join(err, t.f.Close())}
	}
	err = t.drop()
	if closeErr := turnstile.Close(); closeErr != nil {
		err = errors.Join(err, fmt.Errorf("let the %s seats' turnstile go: %w", t.pool.What, closeErr))
	}
	if err != nil {
		return &LeaveError{Err: err}
	}
	return nil
}

// drop removes the ticket's file and lets its lock go. The caller holds the
// turnstile.
func (t *ticket) drop() error {
	var errs []error
	if err := os.Remove(t.f.Name()); err != nil {
		errs = append(errs, fmt.Errorf("remove the %s seats' ticket: %w", t.pool.What, err))
	}
	if err := t.f.Close(); err != nil {
		errs = append(errs, fmt.Errorf("let the %s seats' ticket %s go: %w", t.pool.What, t.f.Name(), err))
	}
	return errors.Join(errs...)
}
