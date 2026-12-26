package runtimemetrics

import (
	"zettel/daemon/internal/ids"
)

// PageStallCulpritName is the histogram of the pages' main-thread stalls by
// the kind of work that held the thread longest across each: its count and
// sum are the stalls each culprit caused and how long they lasted.
const PageStallCulpritName = "zettel_page_stall_culprit_seconds"

// ObservePageStall records one stall of ws's page, already validated: as the
// workspace's `page_stall' latency, and by its culprit. The off surface
// records nothing.
func (s *Surface) ObservePageStall(ws ids.WorkspaceID, kind LatencyKind, culprit StallCulprit, seconds float64) {
	if s == nil {
		return
	}
	s.latencies.observe(ws, kind, seconds)
	s.latencies.observePageCulprit(culprit, kind.Buckets, seconds)
}
