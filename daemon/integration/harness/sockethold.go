package harness

import (
	"errors"
	"os"
	"sync/atomic"
	"testing"

	"zettel/logging/sockethold"
	"zettel/logging/sockethold/holdtest"
)

// SocketHolder is a socket holder for a test's daemons, standing in for the
// launchd job and the sockethold program production runs: it keeps the
// shared listener open for the whole test, across every daemon, and hands it
// to whichever daemon asks on its control socket.
type SocketHolder struct {
	// Control is the holder's control socket, passed to a daemon as --holder.
	Control string
	// Address is the shared listener's address, which daemon.addr advertises.
	Address string
	// clientsKilled is set before the harness kills a process that may be
	// asking this holder (killingClients).
	clientsKilled atomic.Bool
}

// killingClients tells the holder that the harness is about to SIGKILL a
// daemon it serves. It is called BEFORE the signal is sent, so no request that
// signal cuts short can be judged before the holder knows. A Daemon built
// without a holder has none to tell.
func (h *SocketHolder) killingClients() {
	if h != nil {
		h.clientsKilled.Store(true)
	}
}

// grantFailure answers G's failure when it is a fault of the test, nil when G
// was granted, or when its client left mid-exchange once the harness had begun
// killing daemons. A SIGKILL lands at any instruction, one between a daemon's
// connect and its request included (2026-12-26:
// TestAMergeRunningThroughAHandoverResumesInTheSuccessorAndLands passed, and
// its cleanup killed the last successor as it opened its accept stream). A
// client that leaves before any kill is one whose own exit cut its exchange,
// and stays a fault, as does every refusal at any time.
func (h *SocketHolder) grantFailure(g sockethold.Grant) error {
	if errors.Is(g.Err, sockethold.ErrClientGone) && h.clientsKilled.Load() {
		return nil
	}
	return g.Err
}

// StartSocketHolder starts a holder of one shared loopback listener, named
// "daemon" as the daemon's production holder names it, until the test ends.
// A request that fails fails the test (grantFailure): every daemon asks for
// "daemon".
//
// EVERY GRANT IS IN THE TEST'S LOG. The holder is the one process of a
// handover whose records the daemons' logs do not hold, and a connection
// handed back is decided here: sent on a standing stream or queued, and at
// a stream's end received or requeued. A gate that failed on a reset client
// (2026-12-15) could not say which, so each grant is logged as it ends.
func StartSocketHolder(t testing.TB) *SocketHolder {
	t.Helper()
	file, address := holdtest.TCP(t)
	h := &SocketHolder{Address: address}
	h.Control = holdtest.Start(t, map[string]*os.File{"daemon": file}, func(g sockethold.Grant) {
		switch {
		case h.grantFailure(g) != nil:
			t.Errorf("harness: the holder refused %q: %v", g.Name, g.Err)
		case g.Err != nil:
			t.Logf("harness: holder: a request of a daemon the harness was killing was cut short: %v", g.Err)
		case g.Verb == sockethold.VerbReturn:
			t.Logf("harness: holder: a connection of %q handed back was %s", g.Name, map[bool]string{true: "sent on the standing accept stream", false: "queued for the next accept stream"}[g.Delivered])
		case g.Verb == sockethold.VerbAccept:
			t.Logf("harness: holder: an accept stream of %q ended: sent %d, received %d, requeued %d", g.Name, g.Stream.Sent, g.Stream.Received, g.Stream.Requeued)
		}
	})
	return h
}
