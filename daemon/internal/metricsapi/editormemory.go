package metricsapi

import (
	"fmt"

	zettelv1 "zettel/proto/zettel/v1"
)

// EditorMemory is one validated window of the editor's memory work.
type EditorMemory struct {
	Collections, AllocatedBytes uint64
	CollectionSeconds           float64
}

// ValidateEditorMemory checks one window Emacs reported. Every error wraps
// ErrInvalidLatency, the one refusal ReportLatencies answers for a malformed
// figure.
func ValidateEditorMemory(m *zettelv1.ReportedEditorMemory) (EditorMemory, error) {
	if sec := m.GetCollectionSeconds(); !validSeconds(sec) {
		return EditorMemory{}, fmt.Errorf("%w: the editor's collections took %v seconds", ErrInvalidLatency, sec)
	}
	return EditorMemory{
		Collections:       m.GetCollections(),
		CollectionSeconds: m.GetCollectionSeconds(),
		AllocatedBytes:    m.GetAllocatedBytes(),
	}, nil
}
