package runtimemetrics

import (
	"fmt"

	"zettel/daemon/internal/ids"

	zettelv1 "zettel/proto/zettel/v1"

	"google.golang.org/protobuf/reflect/protoreflect"
)

// PageStallCulpritName is the histogram of the pages' main-thread stalls by
// the kind of work that held the thread longest across each: its count and
// sum are the stalls each culprit caused and how long they lasted.
const PageStallCulpritName = "zettel_page_stall_culprit_seconds"

// The `source' label's closed vocabulary: the arm of
// zettel.v1.PageStallCulprit.work, spelled as the page's own `page.stall'
// record spells it, plus the editor's StallSourceTimer,
// StallSourceUnattributed and StallSourceUnknown, which mean the same here.
const (
	StallSourceStream    = "stream"
	StallSourceUnary     = "unary"
	StallSourceFrame     = "frame"
	StallSourceObserver  = "observer"
	StallSourceEditor    = "editor"
	StallSourceBoot      = "boot"
	StallSourceRendering = "rendering"
)

// ValidatePageStall checks one stall a page reported, answering the
// `page_stall' latency it records and its culprit's labels. Every error wraps
// ErrInvalidLatency.
func ValidatePageStall(s *zettelv1.ReportedPageStall) (LatencyKind, StallCulprit, error) {
	kind := ReportedKinds[zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PAGE_STALL]
	if sec := s.GetSeconds(); !validSeconds(sec) {
		return LatencyKind{}, StallCulprit{}, fmt.Errorf("%w: %s took %v seconds", ErrInvalidLatency, kind.Name, sec)
	}
	c := s.GetCulprit()
	if c == nil {
		return LatencyKind{}, StallCulprit{}, fmt.Errorf("%w: a page's stall names no culprit", ErrInvalidLatency)
	}
	return kind, pageStallCulprit(c), nil
}

// pageStallCulprit answers C's labels.
func pageStallCulprit(c *zettelv1.PageStallCulprit) StallCulprit {
	switch w := c.GetWork().(type) {
	case *zettelv1.PageStallCulprit_Stream:
		return StallCulprit{Source: StallSourceStream, Function: pageStallMethod(w.Stream.GetRpcMethod())}
	case *zettelv1.PageStallCulprit_Unary:
		return StallCulprit{Source: StallSourceUnary, Function: pageStallMethod(w.Unary.GetRpcMethod())}
	case *zettelv1.PageStallCulprit_Frame:
		return StallCulprit{Source: StallSourceFrame}
	case *zettelv1.PageStallCulprit_Timer:
		return StallCulprit{Source: StallSourceTimer}
	case *zettelv1.PageStallCulprit_Observer:
		return StallCulprit{Source: StallSourceObserver}
	case *zettelv1.PageStallCulprit_Editor:
		return StallCulprit{Source: StallSourceEditor}
	case *zettelv1.PageStallCulprit_Boot:
		return StallCulprit{Source: StallSourceBoot}
	case *zettelv1.PageStallCulprit_Rendering:
		return StallCulprit{Source: StallSourceRendering}
	case *zettelv1.PageStallCulprit_Unattributed:
		return StallCulprit{Source: StallSourceUnattributed}
	default:
		// Set but unassigned: a kind of work this schema revision does not name.
		return StallCulprit{Source: StallSourceUnknown}
	}
}

// pageStallMethod answers the label of a page's rpc: its method when it is
// service Zettel's, else StallFunctionOther, which bounds the label. A page
// and a daemon are loaded apart, so a page may name a method this daemon's
// schema does not hold; its stall is as real, and is recorded.
func pageStallMethod(m string) string {
	if zettelMethods.ByName(protoreflect.Name(m)) == nil {
		return StallFunctionOther
	}
	return m
}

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
