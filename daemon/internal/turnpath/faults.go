package turnpath

import (
	"sync"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/health"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/footer"
	"zettel/daemon/internal/resolve/sidebar"
	"zettel/daemon/internal/wsm"
)

// faultSurfaces is the health package's fault sink: every fault is drawn on
// the footer, and the loud ones are in the standing loud faults every Emacs
// is told. It
// translates the health verdict into each resolver's own vocabulary and adds
// nothing: the partition and the lines are health's, the drawing theirs.
type faultSurfaces struct {
	footer  footer.Resolver
	sidebar sidebar.Resolver
	loud    *health.LoudFaults
	// feed takes the network fault's edges, so a connection-failed card
	// leaves the feed when the connection is back. It is attached once the
	// feed is built (attachFeed), which it is before any session watcher, the
	// only source of a network fault, exists.
	feed networkFaultFeed

	mu sync.Mutex
	// onLoud are the open faults told to Emacs as loud, so a close retracts
	// exactly those.
	onLoud map[ids.FaultID]bool
	// onFeed are the open network faults told to the feed, so only their
	// close reaches it. THE FEED CLOSES FAULTS OF ITS OWN WHILE HOLDING ITS
	// LOCK (a turn start closes its edge's faults), so passing it every
	// close would re-enter that lock; a network fault closes only on the
	// shim diagnostics' edge, never from inside the feed.
	onFeed map[ids.FaultID]bool
}

// faultsObserved is the state client whose faults reach the sinks
// (health.ObserveFaults).
type faultsObserved struct {
	*health.FaultObserver
	wsm.Beneath
}

func observeFaults(db wsm.DB, sink health.FaultSink, log dlog.Surfaces) (wsm.DB, error) {
	observer, err := health.ObserveFaults(db, sink, log)
	if err != nil {
		return nil, err
	}
	return faultsObserved{observer, wsm.Beneath{DB: db}}, nil
}

// faultSinks tells every sink of each fault, in order: the one fault hook
// (health.ObserveFaults) feeds more than one owner.
type faultSinks []health.FaultSink

func (sinks faultSinks) FaultOpened(ws ids.WorkspaceID, line health.FaultLine) {
	for _, sink := range sinks {
		sink.FaultOpened(ws, line)
	}
}

func (sinks faultSinks) FaultClosed(ws ids.WorkspaceID, id ids.FaultID) {
	for _, sink := range sinks {
		sink.FaultClosed(ws, id)
	}
}

func newFaultSurfaces(f footer.Resolver, s sidebar.Resolver, loud *health.LoudFaults) *faultSurfaces {
	return &faultSurfaces{footer: f, sidebar: s, loud: loud, onLoud: map[ids.FaultID]bool{}, onFeed: map[ids.FaultID]bool{}}
}

// networkFaultFeed is the slice of the feed the network fault's edges reach
// (feed.Resolver).
type networkFaultFeed interface {
	NetworkFaultOpened(ws ids.WorkspaceID, id string)
	NetworkFaultClosed(ws ids.WorkspaceID, id string)
}

// attachFeed hands the surfaces the feed, which is built after the store the
// surfaces observe. A feed that is nil is a wiring defect.
func (f *faultSurfaces) attachFeed(feed networkFaultFeed) {
	if feed == nil {
		panic("turnpath: the fault surfaces were attached to no feed")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.feed = feed
}

// networkFeed answers the attached feed. A network fault reaching the
// surfaces before the feed is attached is a wiring defect: only a session
// watcher raises one, and every watcher is built after the feed.
func (f *faultSurfaces) networkFeed() networkFaultFeed {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.feed == nil {
		panic("zettel: a network fault reached the fault surfaces before the feed was attached")
	}
	return f.feed
}

// FaultOpened puts a standing fault on the workspace's strip, or on every
// strip when the fault is daemon-scoped, and tells every Emacs when it is
// loud.
func (f *faultSurfaces) FaultOpened(ws ids.WorkspaceID, line health.FaultLine) {
	f.footer.OpenFault(ws, footer.Fault{
		ID:        string(line.ID),
		Kind:      line.Kind,
		Status:    string(line.Cell.Status),
		SubStatus: line.Cell.SubStatus,
		Cause:     line.Cell.Cause,
		Detail:    line.Detail,
		At:        line.At,
	})
	// THE ROSTER TAKES THE NETWORK FAULT FROM THE SAME DOOR, so the footer's
	// network_fault and the roster's never stand on different facts. Every
	// other domain reaches the roster by its own edges (the link, the
	// vendor-start run).
	if line.Cell.Status == health.FaultStatusNetworkFault && ws != "" {
		f.sidebar.NetworkFaultOpened(ws, string(line.ID))
		feed := f.networkFeed()
		f.mu.Lock()
		f.onFeed[line.ID] = true
		f.mu.Unlock()
		feed.NetworkFaultOpened(ws, string(line.ID))
	}
	// ONLY A DAEMON-SCOPED FAULT is loud: health.FaultLoudLine states no
	// line for any other.
	if line.Loud == "" || ws != "" {
		return
	}
	f.mu.Lock()
	f.onLoud[line.ID] = true
	f.mu.Unlock()
	f.loud.Opened(line)
}

// FaultClosed retracts it again, from Emacs's loud faults too when it was
// told there.
func (f *faultSurfaces) FaultClosed(ws ids.WorkspaceID, id ids.FaultID) {
	f.footer.CloseFault(ws, string(id))
	if ws != "" {
		f.sidebar.FaultClosed(ws, string(id))
		f.mu.Lock()
		told := f.onFeed[id]
		delete(f.onFeed, id)
		f.mu.Unlock()
		if told {
			f.networkFeed().NetworkFaultClosed(ws, string(id))
		}
	}
	f.mu.Lock()
	loud := f.onLoud[id]
	delete(f.onLoud, id)
	f.mu.Unlock()
	if loud {
		f.loud.Closed(id)
	}
}
