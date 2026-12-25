// Package daemonpeers answers the OTHER live daemons of this state root: the
// elders that already ran when this daemon booted and still serve workspaces,
// and the successor of a handover this daemon has under way.
//
// EVERY DAEMON KNOWS ITS ELDERS FROM ITS BOOT AND ITS SUCCESSOR FROM ITS OWN
// HANDOVER. A daemon started after this one that is not this one's successor
// (its successor's own, or one Emacs started once a successor died) names this
// one among its elders, and reaches it from there; this one never calls it.
package daemonpeers

import (
	"slices"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// ForwardedHeader marks a call one daemon made of another. The daemon it
// reaches answers it from its own state alone and never sends it on again.
const ForwardedHeader = "Zettel-Forwarded"

// CallBound bounds one call to another daemon that is answered from memory: a
// loopback unary. Its worst is a call to a daemon busy with its own takeover:
// measured 2026-12-24T03:33, three minutes after a deploy with three test runs
// going, one took 85ms (cmd/zettel's acceptHandedBound). The bound is about
// two and a half times that.
const CallBound = 210 * time.Millisecond

// opPeers is the operation this package's records carry.
const opPeers = "daemon.daemonpeers.addresses"

// Deps are what the peers are read from. Every field is REQUIRED but Elders,
// which is empty for a daemon that booted alone.
type Deps struct {
	// Elders are the instances that ran when this daemon booted
	// (daemonaddr.LiveOthers).
	Elders []string
	// InstanceAddress answers the private address of daemon INSTANCE and
	// whether it runs.
	InstanceAddress func(instance ids.InstanceID) (address string, alive bool, err error)
	// SuccessorAddress answers the private address of this daemon's own
	// successor, empty while no handover is in flight.
	SuccessorAddress func() string
	// Log is where an elder that could not be judged is recorded.
	Log dlog.Logger
}

// Peers is the other live daemons.
type Peers struct {
	deps Deps

	mu sync.Mutex
	// running are the elders not yet seen gone. An instance never comes back,
	// so one that ended is dropped for good.
	running []string
}

// New builds the peers.
func New(deps Deps) *Peers {
	if deps.InstanceAddress == nil || deps.SuccessorAddress == nil || deps.Log == nil {
		panic("daemonpeers: New requires an instance address lookup, a successor address source and a logger")
	}
	return &Peers{deps: deps, running: slices.Clone(deps.Elders)}
}

// Elders answers the instances that ran when this daemon booted, whether or
// not each still does.
func (p *Peers) Elders() []string { return slices.Clone(p.deps.Elders) }

// Addresses answers the private address of every other live daemon: the
// elders that still run, then the successor. An elder that cannot be judged
// is recorded at ERROR and left out of this answer alone.
func (p *Peers) Addresses() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]string, 0, len(p.running)+1)
	p.running = slices.DeleteFunc(p.running, func(instance string) bool {
		address, alive, err := p.deps.InstanceAddress(ids.InstanceID(instance))
		if err != nil {
			p.deps.Log.Error(opPeers, "could not judge whether an older daemon still runs; it is left out", dlog.Context{
				"instance": instance, "cause": err.Error(),
			})
			return false
		}
		if alive {
			out = append(out, address)
		}
		return !alive
	})
	if successor := p.deps.SuccessorAddress(); successor != "" {
		out = append(out, successor)
	}
	return out
}
