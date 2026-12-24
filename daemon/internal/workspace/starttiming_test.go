package workspace

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/bringup"
	"zettel/daemon/internal/restarttiming"
	"zettel/daemon/internal/restarttiming/restarttimingtest"
	"zettel/daemon/internal/shimclient"
	shimv1 "zettel/proto/shim/v1"
)

// sessionSteps flattens REC's session-start observations to
// "phase/cause/outcome", in the order they were made.
func sessionSteps(rec *restarttimingtest.Recorder) []string {
	var out []string
	for _, o := range rec.Of(restarttiming.SessionStart) {
		out = append(out, fmt.Sprintf("%s/%s/%s", o.Phase(), o.Cause(), o.Outcome()))
	}
	return out
}

func TestStartKindNamesTheStart(t *testing.T) {
	tests := []struct {
		name              string
		fresh, hibernated bool
		want              restarttiming.SessionKind
	}{
		{"a fresh conversation", true, false, restarttiming.SessionFresh},
		{"a hibernated conversation", false, true, restarttiming.SessionWake},
		{"a resumed conversation", false, false, restarttiming.SessionResume},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := startKind(tt.fresh, tt.hibernated); got != tt.want {
				t.Fatalf("startKind(%v, %v) = %s, want %s", tt.fresh, tt.hibernated, got, tt.want)
			}
		})
	}
}

func TestSessionTimingRecordsAStepFromItsStart(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want []string
	}{
		{"a step that succeeded", nil, []string{"vendor/resume/ok"}},
		{"a step that failed", errors.New("refused"), []string{"vendor/resume/failed"}},
		{"a step cut short by an ordered stand-down", shimclient.ErrStandDownOrdered, nil},
		{"a step refused by a standing-down supervisor", shimclient.ErrStandingDown, nil},
		{"a step of a workspace no longer served here", fmt.Errorf("start: %w", bringup.ErrNotServed), nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			var rec restarttimingtest.Recorder
			from := time.Date(2026, 10, 20, 12, 0, 0, 0, time.UTC)
			timing := sessionTiming{recorder: &rec, now: func() time.Time { return from.Add(3 * time.Second) }, ws: "w1", kind: restarttiming.SessionResume}

			// Act.
			timing.since(restarttiming.SessionVendor, from, tt.err)

			// Assert.
			if got := sessionSteps(&rec); fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("steps = %v, want %v", got, tt.want)
			}
			if obs := rec.Of(restarttiming.SessionStart); len(obs) == 1 && (obs[0].Seconds() != 3 || obs[0].Workspace() != "w1") {
				t.Fatalf("observation = %+v, want 3s on w1", obs[0])
			}
		})
	}
}

func TestSessionTimingAsRenamesTheKindOnly(t *testing.T) {
	// Arrange.
	timing := sessionTiming{ws: "w1", kind: restarttiming.SessionResume}

	// Act.
	adopted := timing.as(restarttiming.SessionAdopted)

	// Assert.
	if adopted.kind != restarttiming.SessionAdopted || adopted.ws != "w1" || timing.kind != restarttiming.SessionResume {
		t.Fatalf("as = %+v from %+v, want only the copy's kind changed", adopted, timing)
	}
}

func TestAnAttemptIsOneObservationOfEachPhaseItRan(t *testing.T) {
	type ask struct {
		took     time.Duration
		response *shimv1.StartSessionResponse
		err      error
	}
	failed := errors.New("the vendor refused")
	tests := []struct {
		name string
		// The attempt makes its summaries and its StartSessions in turn, with
		// time of the daemon's own around each.
		summaries, starts []ask
		want              []string
	}{
		{name: "a start alone", starts: []ask{{took: 3 * time.Second}}, want: []string{"vendor=3/ok"}},
		{name: "a summary and a start", summaries: []ask{{took: 20 * time.Second}}, starts: []ask{{took: 3 * time.Second}},
			want: []string{"compaction=20/ok", "vendor=3/ok"}},
		{name: "a start asked again, its summary again",
			summaries: []ask{{took: 20 * time.Second}, {took: 5 * time.Second}}, starts: []ask{{took: time.Second}, {took: 3 * time.Second}},
			want: []string{"compaction=25/ok", "vendor=4/ok"}},
		{name: "a start that failed after its summary", summaries: []ask{{took: 20 * time.Second}}, starts: []ask{{took: 3 * time.Second, err: failed}},
			want: []string{"compaction=20/ok", "vendor=3/failed"}},
		{name: "a summary that failed after a start was answered cold",
			summaries: []ask{{took: 20 * time.Second}, {took: 5 * time.Second, err: failed}}, starts: []ask{{took: 3 * time.Second, response: coldResponse()}},
			want: []string{"compaction=25/failed", "vendor=3/ok"}},
		{name: "a summary that failed before any start", summaries: []ask{{took: 20 * time.Second, err: failed}}, want: []string{"compaction=20/failed"}},
		{name: "one that failed before asking anything"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			var rec restarttimingtest.Recorder
			at := fixedNow
			timing := sessionTiming{recorder: &rec, now: func() time.Time { return at }, ws: "w1", kind: restarttiming.SessionResume, compacted: new(bool)}
			attempt := timing.attempt()

			// Act.
			for i := range max(len(tt.summaries), len(tt.starts)) {
				at = at.Add(time.Minute)
				if i < len(tt.summaries) {
					from := at
					at = at.Add(tt.summaries[i].took)
					attempt.summarized(from, tt.summaries[i].err)
				}
				at = at.Add(time.Minute)
				if i < len(tt.starts) {
					from := at
					at = at.Add(tt.starts[i].took)
					attempt.answered(from, tt.starts[i].response, tt.starts[i].err)
				}
				at = at.Add(time.Minute)
			}
			attempt.record()

			// Assert.
			var got []string
			for _, o := range rec.Of(restarttiming.SessionStart) {
				got = append(got, fmt.Sprintf("%s=%v/%s", o.Phase(), o.Seconds(), o.Outcome()))
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("phases = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestStartSessionFailure(t *testing.T) {
	gone := errors.New("the shim went away")
	tests := []struct {
		name     string
		response *shimv1.StartSessionResponse
		err      error
		want     string
	}{
		{name: "a session started", response: startedResponse("vendor-1")},
		{name: "a resume refused cold", response: coldResponse()},
		{name: "a start refused", response: vendorRefusal(rejectedVendorStart(), "invalid api key"), want: "the shim refused the start: invalid api key"},
		{name: "a call that failed", err: gone, want: "the shim went away"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act.
			got := startSessionFailure(tt.response, tt.err)

			// Assert.
			said := ""
			if got != nil {
				said = got.Error()
			}
			if said != tt.want {
				t.Fatalf("startSessionFailure = %q, want %q", said, tt.want)
			}
		})
	}
}

func TestAStartsTotalNamesWhetherItCompacted(t *testing.T) {
	tests := []struct {
		name string
		act  func(a *attemptTiming)
		want string
	}{
		{"one that did not", func(*attemptTiming) {}, "total/resume/ok"},
		{"one that did", func(a *attemptTiming) { a.summarized(fixedNow, nil) }, "total/compacted/ok"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the attempt's timing is a copy of the start's.
			var rec restarttimingtest.Recorder
			timing := sessionTiming{recorder: &rec, now: func() time.Time { return fixedNow }, ws: "w1", kind: restarttiming.SessionResume, compacted: new(bool)}
			tt.act(timing.as(restarttiming.SessionResume).attempt())

			// Act.
			timing.total(fixedNow, nil)

			// Assert.
			got := sessionSteps(&rec)
			if len(got) == 0 || got[len(got)-1] != tt.want {
				t.Fatalf("steps = %v, want the last %s", got, tt.want)
			}
		})
	}
}
