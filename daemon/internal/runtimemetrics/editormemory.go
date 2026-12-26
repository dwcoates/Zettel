package runtimemetrics

// The editor's memory counters, each fed by the windows Emacs reports
// (zettel.v1.ReportedEditorMemory): how many garbage collections ran, how
// long they took together, and how many bytes the editor allocated. A
// collection's mean length over a range is the seconds counter's increase
// over the collections counter's.
const (
	EditorGCCollectionsName  = "zettel_editor_gc_collections_total"
	EditorGCSecondsName      = "zettel_editor_gc_seconds_total"
	EditorAllocatedBytesName = "zettel_editor_allocated_bytes_total"
)

// ObserveEditorMemory adds one validated window to the editor's memory
// counters. The off surface records nothing.
func (s *Surface) ObserveEditorMemory(m EditorMemory) {
	if s == nil {
		return
	}
	s.latencies.observeMemory(m)
}

// observeMemory adds one window to the counters.
func (l *latencies) observeMemory(m EditorMemory) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.memory.Collections += m.Collections
	l.memory.CollectionSeconds += m.CollectionSeconds
	l.memory.AllocatedBytes += m.AllocatedBytes
}
