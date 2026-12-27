package runtimemetrics

import (
	"errors"
	"math"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"
)

func pageStallOf(c *zettelv1.PageStallCulprit) *zettelv1.ReportedPageStall {
	return &zettelv1.ReportedPageStall{Seconds: 0.2, Culprit: c}
}

func pageStream(method string) *zettelv1.PageStallCulprit {
	return &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Stream{Stream: &zettelv1.PageStallStream{RpcMethod: method}}}
}

func pageUnary(method string) *zettelv1.PageStallCulprit {
	return &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Unary{Unary: &zettelv1.PageStallUnary{RpcMethod: method}}}
}

func TestValidatePageStall(t *testing.T) {
	tests := []struct {
		name    string
		culprit *zettelv1.PageStallCulprit
		want    StallCulprit
	}{
		{name: "a stream is labeled by its rpc method", culprit: pageStream("WatchPage"), want: StallCulprit{Source: "stream", Function: "WatchPage"}},
		{name: "a stream of no Zettel method is labeled other", culprit: pageStream("NoSuchMethod"), want: StallCulprit{Source: "stream", Function: "other"}},
		{name: "a unary is labeled by its rpc method", culprit: pageUnary("ReportLatencies"), want: StallCulprit{Source: "unary", Function: "ReportLatencies"}},
		{name: "a unary of an empty method is labeled other", culprit: pageUnary(""), want: StallCulprit{Source: "unary", Function: "other"}},
		{name: "a frame", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Frame{Frame: &zettelv1.PageStallFrame{}}}, want: StallCulprit{Source: "frame"}},
		{name: "a timer", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Timer{Timer: &zettelv1.PageStallTimer{}}}, want: StallCulprit{Source: "timer"}},
		{name: "an observer", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Observer{Observer: &zettelv1.PageStallObserver{}}}, want: StallCulprit{Source: "observer"}},
		{name: "an editor call", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Editor{Editor: &zettelv1.PageStallEditor{}}}, want: StallCulprit{Source: "editor"}},
		{name: "the page's boot", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Boot{Boot: &zettelv1.PageStallBoot{}}}, want: StallCulprit{Source: "boot"}},
		{name: "rendering", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Rendering{Rendering: &zettelv1.PageStallRendering{}}}, want: StallCulprit{Source: "rendering"}},
		{name: "unattributed", culprit: &zettelv1.PageStallCulprit{Work: &zettelv1.PageStallCulprit_Unattributed{Unattributed: &zettelv1.PageStallUnattributed{}}}, want: StallCulprit{Source: "unattributed"}},
		{name: "a set but unassigned culprit is unknown", culprit: &zettelv1.PageStallCulprit{}, want: StallCulprit{Source: "unknown"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			kind, culprit, err := ValidatePageStall(pageStallOf(tt.culprit))

			// Assert
			if err != nil || kind.Name != "page_stall" || culprit != tt.want {
				t.Fatalf("ValidatePageStall = (%v, %+v, %v), want (page_stall, %+v)", kind.Name, culprit, err, tt.want)
			}
		})
	}
}

func TestValidatePageStallRefusesAMalformedStall(t *testing.T) {
	tests := []struct {
		name  string
		stall *zettelv1.ReportedPageStall
	}{
		{name: "no culprit", stall: &zettelv1.ReportedPageStall{Seconds: 0.2}},
		{name: "a negative duration", stall: &zettelv1.ReportedPageStall{Seconds: -1, Culprit: pageStream("WatchPage")}},
		{name: "a NaN duration", stall: &zettelv1.ReportedPageStall{Seconds: math.NaN(), Culprit: pageStream("WatchPage")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, _, err := ValidatePageStall(tt.stall)

			// Assert
			if !errors.Is(err, ErrInvalidLatency) {
				t.Fatalf("err = %v, want ErrInvalidLatency", err)
			}
		})
	}
}

func TestAPageStallIsServedAsItsWorkspacesLatencyAndByCulprit(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	kind := ReportedKinds[zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PAGE_STALL]
	culprit := StallCulprit{Source: StallSourceStream, Function: "WatchPage"}

	// Act
	s.ObservePageStall("ws-1", kind, culprit, 0.15)
	s.ObservePageStall("ws-2", kind, culprit, 0.25)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_latency_seconds_count{latency="page_stall",workspace="ws-1"} 1`,
		`zettel_latency_seconds_count{latency="page_stall",workspace="ws-2"} 1`,
		`zettel_page_stall_culprit_seconds_bucket{function="WatchPage",source="stream",le="0.2"} 1`,
		`zettel_page_stall_culprit_seconds_count{function="WatchPage",source="stream"} 2`,
		`zettel_page_stall_culprit_seconds_sum{function="WatchPage",source="stream"} 0.4`,
	)
}

func TestAPageStallOnTheOffSurfaceRecordsNothing(t *testing.T) {
	// Arrange
	var s *Surface

	// Act / Assert: the off surface takes the call.
	s.ObservePageStall("ws-1", ReportedKinds[zettelv1.ReportedLatencyKind_REPORTED_LATENCY_KIND_PAGE_STALL], StallCulprit{Source: StallSourceFrame}, 0.2)
}
