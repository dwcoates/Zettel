package dlog

import (
	"zettel/daemon/internal/keyedmutex"
)

// turns are the locks that order the work done on ONE workspace's log files,
// one lock per name, so slow work on one workspace makes only that workspace
// wait. surfaces.mu, which every record of every workspace takes, is held for
// map lookups and installs alone.
//
// There are two sets (surfaces.dirTurns, surfaces.idTurns):
//
//   - A DIRECTORY'S TURN, by sink key, is held by whatever opens a sink of the
//     directory, evicts it, detaches it or attaches it. So one caller opens a
//     sink and every other caller of that directory waits for it and finds it
//     open, and a DetachDir that has returned has no open left running behind
//     it.
//   - A WORKSPACE'S TURN, by minted id, is held by whatever opens a sink of the
//     workspace or discards its logs. So one target is minted for one sink name
//     even when two directories name one workspace, and a discard never meets
//     an open that is re-pointing a link it is about to remove.
//
// THE ORDER IS directory, workspace, surfaces.mu. An open holds the first two
// together and takes mu briefly inside them; nothing takes a turn with mu held.
//
// A turn is never forgotten: there is one per workspace this runtime logged
// for, exactly as surfaces.keys and surfaces.targets hold one entry each.
type turns = keyedmutex.Set[string]

// take waits for NAME's turn in SET, one of the surfaces' two, and answers the
// function that ends it. It must not be called with mu held.
func (s *surfaces) take(set *turns, name string) (end func()) {
	turn := set.For(name)
	if s.onTurn != nil {
		s.onTurn(name)
	}
	turn.Lock()
	return turn.Unlock
}

// awaitTurns waits until every turn taken so far has ended. Close calls it once
// the surfaces are closed: work that takes a turn afterwards finds them closed
// before it touches a file.
func (s *surfaces) awaitTurns() {
	for _, set := range []*turns{&s.dirTurns, &s.idTurns} {
		for _, name := range set.Keys() {
			s.take(set, name)()
		}
	}
}
