package runtimemetrics

// EditorStallCulpritName is the histogram of the editor's command-loop
// stalls by the work that held the loop longest across each: its count and
// sum are the stalls each culprit caused and how long they lasted.
const EditorStallCulpritName = "zettel_editor_stall_culprit_seconds"

// ObserveEditorStall records one stall, already validated: as the
// `editor_stall' latency under the empty workspace, and by its culprit. The
// off surface records nothing.
func (s *Surface) ObserveEditorStall(kind LatencyKind, culprit StallCulprit, seconds float64) {
	if s == nil {
		return
	}
	s.latencies.observe("", kind, seconds)
	s.latencies.observeCulprit(culprit, kind.Buckets, seconds)
}
