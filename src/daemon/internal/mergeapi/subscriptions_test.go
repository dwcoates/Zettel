package mergeapi

import (
	"testing"
)

func TestQueueChangeKindNamesAndLeaves(t *testing.T) {
	tests := []struct {
		kind       QueueChangeKind
		wantName   string
		wantLeaves bool
	}{
		{QueueChangeEnqueued, "enqueued", false},
		{QueueChangeRequeued, "requeued", false},
		{QueueChangeStarted, "started", false},
		{QueueChangeStepped, "stepped", false},
		{QueueChangeLanded, "landed", true},
		{QueueChangeFailed, "failed", true},
		{QueueChangeDequeued, "dequeued", true},
		{QueueChangeReordered, "reordered", false},
		{QueueChangePaused, "paused", false},
		{QueueChangeResumed, "resumed", false},
		{QueueChangeKind(0), "QueueChangeKind(0)", false},
	}
	for _, tt := range tests {
		t.Run(tt.wantName, func(t *testing.T) {
			// Act.
			name, leaves := tt.kind.String(), tt.kind.Leaves()

			// Assert.
			if name != tt.wantName || leaves != tt.wantLeaves {
				t.Fatalf("%d = %q leaves %v, want %q leaves %v", int(tt.kind), name, leaves, tt.wantName, tt.wantLeaves)
			}
		})
	}
}
