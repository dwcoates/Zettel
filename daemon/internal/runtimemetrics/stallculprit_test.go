package runtimemetrics

import (
	"testing"

	zettelv1 "zettel/proto/zettel/v1"
)

func TestAnEditorStallIsServedAsALatencyAndByCulprit(t *testing.T) {
	// Arrange
	s, _ := openSurface(t)
	kind := EditorKinds[zettelv1.EditorLatencyKind_EDITOR_LATENCY_KIND_STALL]
	culprit := StallCulprit{Source: StallSourceProcessFilter, Function: "WatchHostWorkspace"}

	// Act
	s.ObserveEditorStall(kind, culprit, 0.15)
	s.ObserveEditorStall(kind, culprit, 0.25)
	body := scrape(t, s)

	// Assert
	mustContain(t, body,
		`zettel_latency_seconds_count{latency="editor_stall",workspace=""} 2`,
		`zettel_editor_stall_culprit_seconds_bucket{function="WatchHostWorkspace",source="process_filter",le="0.2"} 1`,
		`zettel_editor_stall_culprit_seconds_count{function="WatchHostWorkspace",source="process_filter"} 2`,
		`zettel_editor_stall_culprit_seconds_sum{function="WatchHostWorkspace",source="process_filter"} 0.4`,
	)
}
