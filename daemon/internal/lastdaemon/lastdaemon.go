// Package lastdaemon proves which daemons have ended.
//
// SEVERAL DAEMONS CAN SERVE ONE STATE ROOT AT ONCE: an outgoing daemon gives up
// the boot claim at its handover and goes on serving what is busy on it, for
// hours on some nights. When its successor then ends alone (a crash, a stalled
// boot, a stop of that daemon), the next daemon to start takes the free claim
// and joins nothing. It used to conclude that it was alone, and removed shapes
// the older daemon still read, cleared its serving rows, released its leases
// and recovered its merges under it.
//
// SO WHAT TOUCHES ANOTHER DAEMON'S STATE TAKES A PROOF AS ITS ARGUMENT, and
// only this package makes one:
//
//   - Last: this daemon is the last of its state root. A contract or constraint
//     layout step, the statement that it is alone on the state database, the
//     release of every other daemon's serving rows and leases, and the whole
//     cold-boot reconciliation take it.
//   - Ended: one named daemon has ended, whatever others still run. The release
//     of that daemon's serving rows takes it.
//
// Both are values with no exported field and no constructor but the prover's,
// so no path can reach those acts without having looked. A zero value proves
// nothing, and every act that takes a proof refuses one.
//
// THE LOOK FOLLOWS THE STAMP. A daemon takes its life lock before it opens the
// state database (daemonaddr.HoldLife), and the prover confirms the file
// refuses older builds before it reads the locks (File). An older daemon that
// opened the file before the stamp is therefore found, and one that comes
// after it is refused.
//
// A DAEMON OF THIS BUILD OR A NEWER ONE is not refused, and there are two kinds.
// This one's own successor is started after the look, and the handover guards
// what it owns. A successor of a daemon that DIED may be running already, still
// waiting for the boot claim this daemon took. The look finds that one, and is
// right to: it may win the claim next. This daemon then waits for it to end
// while it waits for this one's claim. The kernel refuses a wait that would
// close that circle, which is a failed wait: recorded at ERROR, no proof made,
// and the work left to the next daemon. When the other's wait for the claim is
// the one refused, that daemon records it and never takes over, and this one
// waits until it is stopped. Either way nothing is done without the proof.
//
// A LOOK THAT FAILS IS NO PROOF. The caller records it at ERROR and leaves the
// work for later.
package lastdaemon

import (
	"context"
	"fmt"
	"os"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/lastdaemon/internal/proof"
)

// The proofs, what they are made from, and what refuses their absence.
type (
	// Last proves this daemon is the last of its state root.
	Last = proof.Last
	// Ended proves one named daemon has ended.
	Ended = proof.Ended
	// Departed is either proof.
	Departed = proof.Departed
	// File is the state database a look is for.
	File = proof.File
	// Found is what one look found.
	Found = proof.Found
	// Prover makes one daemon's proofs.
	Prover = proof.Prover
)

var (
	// ErrStillRunning marks a daemon asked about as ended that runs.
	ErrStillRunning = proof.ErrStillRunning
	// ErrUnproven marks an act that was handed no proof.
	ErrUnproven = proof.ErrUnproven
)

// New answers the prover of daemon SELF, which holds its own life lock beside
// ADDRPATH. REAPED is told each death a look or a wait finds, once
// (daemonaddr.LiveOthers, daemonaddr.AwaitGone).
func New(addrPath, self string, reaped func(daemonaddr.Death)) (*Prover, error) {
	return proof.New(self, lifeLocks{addrPath: addrPath, self: self, reaped: reaped})
}

// lifeLocks reads the life locks beside addrPath.
type lifeLocks struct {
	addrPath, self string
	reaped         func(daemonaddr.Death)
}

// standing answers nil while this daemon's own life lock stands. A lock that is
// not there reads as a daemon that ended, so a directory of locks that was
// removed, or never made, would prove every daemon gone; this daemon's own
// lock, held for its whole life, is what shows the directory is the one.
func (l lifeLocks) standing() error {
	path := daemonaddr.LifePath(l.addrPath, l.self)
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("this daemon's own life lock %q is not there, so the locks beside it say nothing: %w", path, err)
	}
	return nil
}

func (l lifeLocks) Living() ([]string, error) {
	if err := l.standing(); err != nil {
		return nil, err
	}
	living, deaths, err := daemonaddr.LiveOthers(l.addrPath, l.self)
	for _, death := range deaths {
		l.reaped(death)
	}
	return living, err
}

func (l lifeLocks) Running(instance string) (bool, error) {
	if err := l.standing(); err != nil {
		return false, err
	}
	return daemonaddr.Alive(l.addrPath, instance)
}

func (l lifeLocks) Await(ctx context.Context, instances []string) error {
	if err := l.standing(); err != nil {
		return err
	}
	return daemonaddr.AwaitGone(ctx, l.addrPath, instances, l.reaped)
}
