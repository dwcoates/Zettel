package sidebar

import (
	"testing"

	"zettel/daemon/internal/mergefacts"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	"zettel/shared/ids"
)

// aRecord is a merge record ID at REVISION, mediated by MEDIATOR when one is
// named.
func aRecord(id string, revision uint64, mediator string) *frontendv1.MergeRecord {
	record := &frontendv1.MergeRecord{Merge: &frontendv1.MergeRef{Id: id}, Revision: revision}
	if mediator != "" {
		record.Mediator = &frontendv1.MergeWorkspace{Ref: &workspacev1.WorkspaceRef{Id: mediator}}
	}
	return record
}

func TestMergeDrawnOf(t *testing.T) {
	record := aRecord("m1", 3, "")
	tests := []struct {
		name     string
		facts    mergefacts.MergeFacts
		standing string
		record   *frontendv1.MergeRecord
	}{
		{name: "no merge draws nothing", facts: mergefacts.MergeFacts{}},
		{name: "a merge in flight stands", facts: mergefacts.MergeFacts{State: "merging", Step: mergefacts.StepTesting, Record: record},
			standing: "merging", record: record},
		{name: "a failed merge is in flight no longer and keeps its record", facts: mergefacts.MergeFacts{State: "failed", Record: record},
			record: record},
		{name: "a waiting merge stands", facts: mergefacts.MergeFacts{State: "queued", Step: mergefacts.StepEnqueued, QueuePlace: 3},
			standing: "queued"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := mergeDrawnOf(tt.facts)

			// Assert
			if got.standing != tt.standing || got.record != tt.record || got.inFlight() != (tt.standing != "") {
				t.Fatalf("mergeDrawnOf(%+v) = %+v, want standing %q with record %v", tt.facts, got, tt.standing, tt.record)
			}
		})
	}
}

func TestMergeDrawnSame(t *testing.T) {
	drawn := mergeDrawn{standing: "merging", record: aRecord("m1", 3, "")}
	tests := []struct {
		name  string
		other mergeDrawn
		want  bool
	}{
		{name: "the same revision of the same record", other: mergeDrawn{standing: "merging", record: aRecord("m1", 3, "")}, want: true},
		{name: "a later revision", other: mergeDrawn{standing: "merging", record: aRecord("m1", 4, "")}},
		{name: "another record", other: mergeDrawn{standing: "merging", record: aRecord("m2", 3, "")}},
		{name: "no record", other: mergeDrawn{standing: "merging"}},
		{name: "no longer in flight", other: mergeDrawn{record: aRecord("m1", 3, "")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := drawn.same(tt.other)

			// Assert
			if got != tt.want {
				t.Fatalf("same(%+v) = %v, want %v", tt.other, got, tt.want)
			}
		})
	}
}

func TestABatchsStatusStandsOnItsMediatorsRowAlone(t *testing.T) {
	batch, own := aRecord("batch-w-m", 1, "w-m"), aRecord("m1", 1, "")
	tests := []struct {
		name  string
		drawn mergeDrawn
		ws    string
		want  *frontendv1.MergeRecord
	}{
		{name: "a merge of its own", drawn: mergeDrawn{record: own}, ws: "w-a", want: own},
		{name: "a batch's mediator", drawn: mergeDrawn{record: batch}, ws: "w-m", want: batch},
		{name: "a batch's member", drawn: mergeDrawn{record: batch}, ws: "w-a"},
		{name: "no record", ws: "w-a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.drawn.rowRecord(ids.WorkspaceID(tt.ws))

			// Assert
			if got != tt.want {
				t.Fatalf("rowRecord(%s) = %v, want %v", tt.ws, got, tt.want)
			}
		})
	}
}
