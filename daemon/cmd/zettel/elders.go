package main

import (
	"context"
	"errors"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/lastdaemon"
	"zettel/daemon/internal/wsm"
)

// eldersOperation is the records' operation about the older daemons a boot
// found, or could not rule out.
const eldersOperation = "daemon.cmd.elders"

// elders is how this daemon stands to the ones older than it: settled once, as
// the state database is opened, and handed to every component whole, so no two
// of them can disagree on whether this daemon joins.
type elders struct {
	// Last proves this daemon is the last of its state root. Without a proof
	// the boot is a join: another daemon's rows, leases, merges, turns and
	// shims are left alone until its takeover proves each one ended.
	Last lastdaemon.Last
	// Incumbent is the private address of the daemon this one joins: the one
	// that spawned it, or the newest older one it found running. Empty when
	// it joins none, or none that it can name.
	Incumbent string
	// Beside marks a daemon that nobody spawned to take over and that is not
	// proven the last: an ordinary boot beside an older daemon, which serves
	// what that one does not.
	Beside bool
}

// joins reports whether this daemon boots by joining: it is not proven the
// last one.
func (e elders) joins() bool { return !e.Last.Proven() }

// eldersOf reads FOUND, what an ordinary boot's look answered. NEWEST answers
// the address of the newest of the daemons the look named
// (daemonaddr.NewestAddress).
//
// A LOOK THAT FAILED IS NO PROOF, so the boot stands beside whatever it could
// not read, at ERROR.
func eldersOf(found lastdaemon.Found, newest func(instances []string) (string, error), log dlog.Logger) elders {
	if last := found.Last(); last.Proven() {
		return elders{Last: last}
	}
	living := found.Living()
	if err := found.Err(); err != nil {
		log.Error(eldersOperation, "could not read which other daemons run on this state root; this one boots beside them, and what only the last daemon may do waits", dlog.Context{
			"known_running": living, "error": err.Error()})
	}
	e := elders{Beside: true}
	if len(living) > 0 {
		address, err := newest(living)
		switch {
		case errors.Is(err, daemonaddr.ErrNoInstanceAddress):
			log.Info(eldersOperation, "no older daemon records a private address, so no call can be sent on to one", dlog.Context{
				"running": living})
		case err != nil:
			log.Error(eldersOperation, "the older daemons' private addresses could not be read, so no call can be sent on to one", dlog.Context{
				"running": living, "error": err.Error()})
		default:
			e.Incumbent = address
		}
	}
	log.Info(eldersOperation, "this daemon boots beside older ones; it serves what they do not, and does what only the last daemon may once they have ended", dlog.Context{
		"running": living, "incumbent": e.Incumbent})
	return e
}

// stateAlone says in the state database that this daemon is alone on it, when
// its boot proved so. A daemon that joins says so from its takeover instead
// (rollout, lastDaemonsDuties).
func stateAlone(ctx context.Context, db wsm.AloneRecorder, last lastdaemon.Last, log dlog.Logger) {
	if last.Proven() {
		wsm.StateAlone(ctx, db, last, log, eldersOperation, nil)
	}
}
