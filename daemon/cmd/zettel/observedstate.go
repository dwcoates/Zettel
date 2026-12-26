package main

import (
	"zettel/daemon/internal/cachelapse"
	"zettel/daemon/internal/desktopnotify"
	"zettel/daemon/internal/runtimemetrics"
	"zettel/daemon/internal/wsedges"
	"zettel/daemon/internal/wsm"
	"zettel/shared/dlog"
)

// THE STATE CLIENT BEHIND EACH OBSERVER OF ITS WRITES. An observer's package
// names only the writes it watches; here each is put in front of the whole
// client (wsm.Beneath), so every component built on the answer writes through
// it.

// forgetsObserved is the state client whose forgets take a workspace's metrics
// with it.
type forgetsObserved struct {
	*runtimemetrics.ForgetObserver
	wsm.Beneath
}

func observeForgets(db wsm.DB, surface *runtimemetrics.Surface) wsm.DB {
	return forgetsObserved{surface.ObserveForgets(db), wsm.Beneath{DB: db}}
}

// edgesReported is the state client whose writes tell the lifecycle hub the
// edges they make.
type edgesReported struct {
	*wsedges.Reporter
	wsm.Beneath
}

// reportEdges builds the lifecycle hub over OBSERVERS, with the client that
// reports to it.
func reportEdges(db wsm.DB, observers wsedges.Observers, log dlog.Logger) (*wsedges.Hub, edgesReported, error) {
	hub, reporter, err := wsedges.New(db, observers, log)
	if err != nil {
		return nil, edgesReported{}, err
	}
	return hub, edgesReported{reporter, wsm.Beneath{DB: db}}, nil
}

// bannersDropped is the state client whose closes and forgets let go of the
// workspace's held banner.
type bannersDropped struct {
	*desktopnotify.EndObserver
	wsm.Beneath
}

func dropBannersOnEnd(db wsm.DB, banners desktopnotify.BannerDropper) wsm.DB {
	return bannersDropped{desktopnotify.DropBannersOnEnd(db, banners), wsm.Beneath{DB: db}}
}

// closuresObserved is the state client whose closes and reopens reach the
// cache keeper.
type closuresObserved struct {
	*cachelapse.ClosureObserver
	wsm.Beneath
}

func observeClosures(db wsm.DB, sink cachelapse.ClosureSink) wsm.DB {
	return closuresObserved{cachelapse.ObserveClosures(db, sink), wsm.Beneath{DB: db}}
}

// mergeQueuesObserved is the state client whose merge queue writes reach the
// cache keeper.
type mergeQueuesObserved struct {
	*cachelapse.MergeQueueObserver
	wsm.Beneath
}

func observeMergeQueues(db wsm.DB, sink cachelapse.MergeQueueSink) wsm.DB {
	return mergeQueuesObserved{cachelapse.ObserveMergeQueues(db, sink), wsm.Beneath{DB: db}}
}
