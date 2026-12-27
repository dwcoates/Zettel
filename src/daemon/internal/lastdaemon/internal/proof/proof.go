// Package proof holds the proofs' types and the one prover that makes them.
// It is internal so that production reaches it only through lastdaemon.New,
// which wires the kernel's life locks, and a test only through lastdaemontest,
// which takes a *testing.T. See package lastdaemon.
package proof

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrStillRunning marks a daemon that was asked about as ended and runs.
var ErrStillRunning = errors.New("the daemon still runs")

// ErrUnproven marks an act that needs a proof and was handed none: the zero
// Last or Ended, which only a caller that proved nothing can hold.
var ErrUnproven = errors.New("no proof was given that the daemon it touches has ended")

// Departed is either proof: whatever it covers was left by a daemon that no
// longer runs. Only Last and Ended implement it.
type Departed interface {
	// Proven reports whether this is a proof at all, which a zero value is not.
	Proven() bool
	departed()
}

// Last proves that the daemon it names is the last of its state root: every
// daemon older than it has ended, and none can open the state database again.
// The zero Last proves nothing.
type Last struct{ instance string }

// Proven implements Departed.
func (l Last) Proven() bool { return l.instance != "" }

// Instance names the daemon the proof is about, the one that looked, empty for
// the zero Last.
func (l Last) Instance() string { return l.instance }

func (Last) departed() {}

// Ended proves that one named daemon has ended, whatever others run. The zero
// Ended proves nothing.
type Ended struct{ instance string }

// Proven implements Departed.
func (e Ended) Proven() bool { return e.instance != "" }

// Instance names the daemon that ended, empty for the zero Ended.
func (e Ended) Instance() string { return e.instance }

func (Ended) departed() {}

// Locks reads the daemons' life locks.
type Locks interface {
	// Living answers the daemons other than the prover's own running now. A
	// lock that cannot be read is an error beside the ones known to run, never
	// read as free.
	Living() ([]string, error)
	// Running answers whether daemon INSTANCE runs now.
	Running(instance string) (bool, error)
	// Await returns once each of INSTANCES has ended.
	Await(ctx context.Context, instances []string) error
}

// File is the state database a look is for.
type File interface {
	// ConfirmOlderRefused answers nil once every build older than this one is
	// refused the file, so a daemon that opened it before is found by the look
	// that follows, and one that comes after is refused.
	ConfirmOlderRefused(ctx context.Context) error
}

// Found is what one look found. Its fields are its own, so the wait it offers
// is only ever for daemons a look named (AwaitLast).
type Found struct {
	prover *Prover
	living []string
	err    error
}

// Living is every other daemon known to run, sorted. When Err is set there may
// be more.
func (f Found) Living() []string { return slices.Clone(f.living) }

// Err says why the look proves nothing, nil when it read every lock.
func (f Found) Err() error { return f.err }

// Last is the proof, exactly when the look read every lock and found no other
// daemon running.
func (f Found) Last() Last {
	if f.prover == nil || f.err != nil || len(f.living) > 0 {
		return Last{}
	}
	return Last{instance: f.prover.self}
}

// AwaitLast waits for every daemon the look found to end, and proves that this
// one is then the last. A look that failed proves nothing however long it is
// waited on, and is answered as its own error.
//
// IT LOOKS NO SECOND TIME. The look came after the stamp, so it found every
// older daemon, and one that started since is newer: this daemon's own
// successor, which waits in the kernel for this one to end. Waiting for that
// one back would be a deadlock the kernel refuses.
func (f Found) AwaitLast(ctx context.Context) (Last, error) {
	switch {
	case f.prover == nil:
		return Last{}, ErrUnproven
	case f.err != nil:
		return Last{}, f.err
	}
	if len(f.living) > 0 {
		if err := f.prover.await(ctx, f.living); err != nil {
			return Last{}, err
		}
	}
	return Last{instance: f.prover.self}, nil
}

// Prover makes the proofs of one daemon, SELF, from the life locks beside its
// state.
type Prover struct {
	self  string
	locks Locks
}

// New answers the prover of daemon SELF over LOCKS.
func New(self string, locks Locks) (*Prover, error) {
	if strings.TrimSpace(self) == "" {
		return nil, errors.New("lastdaemon: a prover needs the instance of the daemon it speaks for")
	}
	if locks == nil {
		return nil, errors.New("lastdaemon: a prover needs the life locks")
	}
	return &Prover{self: self, locks: locks}, nil
}

// Self names the daemon this prover speaks for.
func (p *Prover) Self() string { return p.self }

// Look confirms FILE refuses older builds and then reads which other daemons
// run. A step that fails is the answer's Err, and no proof.
func (p *Prover) Look(ctx context.Context, file File) Found {
	if err := file.ConfirmOlderRefused(ctx); err != nil {
		return Found{prover: p, err: fmt.Errorf("lastdaemon: confirm that the state database refuses older builds: %w", err)}
	}
	living, err := p.locks.Living()
	living = slices.Clone(living)
	slices.Sort(living)
	if err != nil {
		err = fmt.Errorf("lastdaemon: read which other daemons run: %w", err)
	}
	return Found{prover: p, living: living, err: err}
}

// Ended proves that daemon INSTANCE has ended, by its own life lock, or says
// why it cannot: ErrStillRunning when it runs. A daemon takes its lock before
// it writes anything that names it, so an instance named anywhere that has no
// lock has ended.
func (p *Prover) Ended(instance string) (Ended, error) {
	if err := p.other(instance); err != nil {
		return Ended{}, err
	}
	running, err := p.locks.Running(instance)
	if err != nil {
		return Ended{}, fmt.Errorf("lastdaemon: read whether daemon %q runs: %w", instance, err)
	}
	if running {
		return Ended{}, fmt.Errorf("lastdaemon: daemon %q: %w", instance, ErrStillRunning)
	}
	return Ended{instance: instance}, nil
}

// AwaitEnded waits for daemon INSTANCE to end and proves that it has.
func (p *Prover) AwaitEnded(ctx context.Context, instance string) (Ended, error) {
	if err := p.other(instance); err != nil {
		return Ended{}, err
	}
	if err := p.await(ctx, []string{instance}); err != nil {
		return Ended{}, err
	}
	return Ended{instance: instance}, nil
}

func (p *Prover) await(ctx context.Context, instances []string) error {
	if err := p.locks.Await(ctx, instances); err != nil {
		return fmt.Errorf("lastdaemon: wait for daemons %s to end: %w", strings.Join(instances, ", "), err)
	}
	return nil
}

// other refuses a question about no daemon, or about this one.
func (p *Prover) other(instance string) error {
	if instance == "" || instance == p.self {
		return fmt.Errorf("lastdaemon: %q names no other daemon", instance)
	}
	return nil
}
