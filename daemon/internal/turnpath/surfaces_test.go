package turnpath

import (
	"slices"
	"strconv"
	"testing"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/opentabs"
)

// loadingRecorder records every SetShimLoading and SetReviving.
type loadingRecorder struct{ marks, reviving []bool }

func (r *loadingRecorder) SetShimLoading(_ ids.WorkspaceID, loading bool) {
	r.marks = append(r.marks, loading)
}

func (r *loadingRecorder) SetReviving(_ ids.WorkspaceID, reviving bool) {
	r.reviving = append(r.reviving, reviving)
}

func TestShimLoadingFollowsTheBringUpsSteps(t *testing.T) {
	tests := []struct {
		name string
		step opentabs.StepKind
		want []bool
	}{
		{name: "a shim being started is loading", step: opentabs.StepStartingSession, want: []bool{true}},
		{name: "a parked session waking is loading", step: opentabs.StepWaking, want: []bool{true}},
		{name: "a session up ends it", step: opentabs.StepUp, want: []bool{false}},
		{name: "a failed start ends it", step: opentabs.StepFailed, want: []bool{false}},
		{name: "a cold gate ends it", step: opentabs.StepColdGate, want: []bool{false}},
		{name: "a step inside the bring-up says nothing", step: opentabs.StepServing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rec := &loadingRecorder{}

			// Act
			shimLoading(rec, rec, "ws-1", opentabs.Step{Kind: tt.step})

			// Assert
			if !slices.Equal(rec.marks, tt.want) || !slices.Equal(rec.reviving, tt.want) {
				t.Fatalf("loading marks = %v, reviving marks = %v, want %v for both", rec.marks, rec.reviving, tt.want)
			}
		})
	}
}

// onBothStatusSurfaces tells the footer first, then the roster, with the same
// workspace and value: the roster projects the footer's status.
func TestOnBothStatusSurfacesTellsTheFooterThenTheRoster(t *testing.T) {
	cases := []struct {
		name string
		on   bool
	}{
		{name: "a raise", on: true},
		{name: "a lowering", on: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var calls []string
			record := func(surface string) func(ids.WorkspaceID, bool) {
				return func(ws ids.WorkspaceID, on bool) {
					calls = append(calls, surface+":"+string(ws)+":"+strconv.FormatBool(on))
				}
			}
			set := onBothStatusSurfaces(record("footer"), record("roster"))

			// Act
			set("ws-1", tc.on)

			// Assert
			want := []string{"footer:ws-1:" + strconv.FormatBool(tc.on), "roster:ws-1:" + strconv.FormatBool(tc.on)}
			if !slices.Equal(calls, want) {
				t.Fatalf("calls = %v, want %v", calls, want)
			}
		})
	}
}
