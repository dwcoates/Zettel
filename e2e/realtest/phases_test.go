package realtest

import (
	"encoding/json"
	"maps"
	"reflect"
	"testing"
	"time"
)

func startupRecord(t *testing.T, template, milestones string) record {
	t.Helper()
	context, err := json.Marshal(map[string]string{"milestones": milestones})
	if err != nil {
		t.Fatalf("marshal the context: %v", err)
	}
	return record{Template: template, Context: context}
}

func TestStartupMilestonesReadTheReport(t *testing.T) {
	report := reliedRecord("startup-report")
	tests := []struct {
		name    string
		records []record
		want    map[PhaseName]time.Duration
	}{
		{
			name:    "every milestone of one report",
			records: []record{startupRecord(t, report, ":init=1.500 :daemon-linked=9.750")},
			want:    map[PhaseName]time.Duration{PhaseInit: 1500 * time.Millisecond, PhaseDaemonLinked: 9750 * time.Millisecond},
		},
		{
			name: "a later report adds a milestone and keeps the first time of one already named",
			records: []record{
				startupRecord(t, report, ":init=1.000"),
				startupRecord(t, report, ":init=2.000 :first-tab=3.000"),
			},
			want: map[PhaseName]time.Duration{PhaseInit: time.Second, PhaseFirstTab: 3 * time.Second},
		},
		{
			name:    "another record's milestones are not the report",
			records: []record{startupRecord(t, "elisp.something.else", ":init=1.000")},
			want:    map[PhaseName]time.Duration{},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := startupMilestones(test.records)

			if !maps.Equal(got, test.want) {
				t.Errorf("startupMilestones() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestMeasureStartupNotesEveryMissingMilestone(t *testing.T) {
	got := measureStartup(map[PhaseName]time.Duration{PhaseInit: time.Second})

	var measured, noted []PhaseName
	for _, m := range got {
		if m.Note == "" {
			measured = append(measured, m.Phase)
		} else {
			noted = append(noted, m.Phase)
		}
	}
	if !reflect.DeepEqual(measured, []PhaseName{PhaseInit}) {
		t.Errorf("measured = %v, want only %s", measured, PhaseInit)
	}
	if want := []PhaseName{PhaseDaemonLinked, PhaseFirstTab, PhaseAllTabs, PhaseFirstPage}; !reflect.DeepEqual(noted, want) {
		t.Errorf("noted as missing = %v, want %v", noted, want)
	}
}
