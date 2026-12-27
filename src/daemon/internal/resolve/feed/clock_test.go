package feed

import (
	"testing"
	"time"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// THE HEAD'S CLOCK: every tool card's clock is built by one of three
// builders, so every rule they share is pinned here once.

// clockOf states CLOCK as (start, end), end -1 while it runs, for comparison.
func clockOf(clock *frontendv1.FeedToolCardClock) (int64, int64) {
	if stopped := clock.GetStopped(); stopped != nil {
		return clock.GetStartedAtMs(), stopped.GetEndedAtMs()
	}
	return clock.GetStartedAtMs(), -1
}

func TestRunningClock(t *testing.T) {
	tests := []struct {
		name    string
		startMs int64
		wantNil bool
	}{
		{name: "a stated start runs from it", startMs: 1_000},
		{name: "no stated start draws no clock", startMs: 0, wantNil: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange, Act.
			got := runningClock(tc.startMs)

			// Assert.
			if (got == nil) != tc.wantNil {
				t.Fatalf("runningClock(%d) = %+v, want nil %v", tc.startMs, got, tc.wantNil)
			}
			if got != nil && (got.GetRunning() == nil || got.GetStartedAtMs() != tc.startMs) {
				t.Fatalf("runningClock(%d) = %+v, want running from %d", tc.startMs, got, tc.startMs)
			}
		})
	}
}

func TestStoppedClock(t *testing.T) {
	tests := []struct {
		name    string
		start   int64
		end     int64
		wantNil bool
	}{
		{name: "a span stops at its end", start: 1_000, end: 5_200},
		{name: "a zero-length span is a span", start: 1_000, end: 1_000},
		{name: "a missing start draws no clock", start: 0, end: 5_000, wantNil: true},
		{name: "a missing end draws no clock", start: 1_000, end: 0, wantNil: true},
		{name: "an end before the start draws no clock", start: 5_000, end: 1_000, wantNil: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange, Act.
			got := stoppedClock(tc.start, tc.end)

			// Assert.
			if (got == nil) != tc.wantNil {
				t.Fatalf("stoppedClock(%d, %d) = %+v, want nil %v", tc.start, tc.end, got, tc.wantNil)
			}
			if start, end := clockOf(got); got != nil && (start != tc.start || end != tc.end) {
				t.Fatalf("stoppedClock(%d, %d) spans %d..%d", tc.start, tc.end, start, end)
			}
		})
	}
}

func TestSettledClock(t *testing.T) {
	tests := []struct {
		name      string
		held      int64
		settled   *conversationv1.AgentActivitySettledAt
		wantNil   bool
		wantStart int64
		wantEnd   int64
	}{
		{name: "no settle instant draws no clock", held: 1_000, settled: nil, wantNil: true},
		{
			name: "the start held outranks the one the settle restates",
			held: 2_000,
			settled: &conversationv1.AgentActivitySettledAt{
				AtMs: 11_000, StartedAt: &conversationv1.AgentActivityStartedAt{AtMs: 1_000},
			},
			wantStart: 2_000, wantEnd: 11_000,
		},
		{
			name: "a replay holding no start counts from the one the settle restates",
			held: 0,
			settled: &conversationv1.AgentActivitySettledAt{
				AtMs: 11_000, StartedAt: &conversationv1.AgentActivityStartedAt{AtMs: 1_000},
			},
			wantStart: 1_000, wantEnd: 11_000,
		},
		{
			name:      "a settle restating no start stops the start held",
			held:      1_000,
			settled:   &conversationv1.AgentActivitySettledAt{AtMs: 3_000},
			wantStart: 1_000, wantEnd: 3_000,
		},
		{
			name:    "no start anywhere draws no clock",
			settled: &conversationv1.AgentActivitySettledAt{AtMs: 3_000},
			wantNil: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange, Act.
			got := settledClock(tc.held, tc.settled)

			// Assert.
			if (got == nil) != tc.wantNil {
				t.Fatalf("settledClock = %+v, want nil %v", got, tc.wantNil)
			}
			if start, end := clockOf(got); got != nil && (start != tc.wantStart || end != tc.wantEnd) {
				t.Fatalf("settledClock spans %d..%d, want %d..%d", start, end, tc.wantStart, tc.wantEnd)
			}
		})
	}
}

// ---- runStart: when a run drawn as a bubble head began ----

func TestRunStartOfALiveRun(t *testing.T) {
	tests := []struct {
		name  string
		start runStart
		want  int64
	}{
		{name: "a stated start is counted from", start: runStart{statedMs: 1_000}, want: 1_000},
		{name: "a stated start replaces the first-seen instant", start: runStart{statedMs: 1_000, seenMs: 4_000}, want: 1_000},
		{name: "a derived start is counted from while none is stated", start: runStart{derivedMs: 3_000}, want: 3_000},
		{name: "no known start counts from now, first seen", start: runStart{}, want: 9_000},
		{name: "the first-seen instant is stamped once", start: runStart{seenMs: 4_000}, want: 4_000},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			start := tc.start

			// Act.
			got := start.live(func() time.Time { return time.UnixMilli(9_000) })

			// Assert.
			if got != tc.want {
				t.Fatalf("live start = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestRunStartOfAnEndedRun(t *testing.T) {
	tests := []struct {
		name  string
		start runStart
		end   int64
		want  int64
	}{
		{name: "a stated start stands beside its end", start: runStart{statedMs: 1_000}, end: 5_000, want: 1_000},
		{name: "a stated start outranks the first-seen instant", start: runStart{statedMs: 1_000, seenMs: 2_000}, end: 5_000, want: 1_000},
		{name: "nothing known states no start", end: 5_000, want: 0},
		{name: "a run watched live keeps the instant it counted from", start: runStart{seenMs: 2_000}, end: 5_000, want: 2_000},
		{name: "a first-seen instant after the end is no start", start: runStart{seenMs: 9_000}, end: 5_000, want: 0},
		{name: "a stated start after the end is no start", start: runStart{statedMs: 9_000}, end: 5_000, want: 0},
		{name: "a stated start after the end is not replaced by the first-seen instant", start: runStart{statedMs: 9_000, seenMs: 2_000}, end: 5_000, want: 0},
		{name: "a derived start stands while none is stated", start: runStart{derivedMs: 3_000, seenMs: 2_000}, end: 5_000, want: 3_000},
		{name: "a stated start outranks the derived one", start: runStart{statedMs: 1_000, derivedMs: 3_000}, end: 5_000, want: 1_000},
		{name: "an end nobody observed leaves the start known", start: runStart{statedMs: 1_000}, end: 0, want: 1_000},
		{name: "an end nobody observed proves no first-seen instant", start: runStart{seenMs: 2_000}, end: 0, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange, Act.
			got := tc.start.ended(tc.end)

			// Assert.
			if got != tc.want {
				t.Fatalf("ended(%d) = %d, want %d", tc.end, got, tc.want)
			}
		})
	}
}

func TestRunStartRecordsWhatIsStated(t *testing.T) {
	restating := &conversationv1.AgentActivitySettledAt{AtMs: 9_000, StartedAt: &conversationv1.AgentActivityStartedAt{AtMs: 3_000}}
	tests := []struct {
		name   string
		held   int64
		record func(*runStart)
		want   int64
	}{
		{name: "a stated instant is recorded", record: func(s *runStart) { s.state(2_000) }, want: 2_000},
		{name: "a frame naming no instant leaves the one held", held: 1_000, record: func(s *runStart) { s.state(0) }, want: 1_000},
		{name: "a restated start fills an unknown one", record: func(s *runStart) { s.restate(restating) }, want: 3_000},
		{name: "a restated start leaves the one held", held: 1_000, record: func(s *runStart) { s.restate(restating) }, want: 1_000},
		{name: "a settle restating none leaves it unknown", record: func(s *runStart) { s.restate(&conversationv1.AgentActivitySettledAt{AtMs: 9_000}) }, want: 0},
		{name: "a settle with no instant leaves it unknown", record: func(s *runStart) { s.restate(nil) }, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			start := runStart{statedMs: tc.held}

			// Act.
			tc.record(&start)

			// Assert.
			if start.statedMs != tc.want {
				t.Fatalf("stated = %d, want %d", start.statedMs, tc.want)
			}
		})
	}
}

func TestStartFromDuration(t *testing.T) {
	tests := []struct {
		name     string
		end      int64
		duration uint64
		want     int64
	}{
		{name: "the end less the duration", end: 9_000, duration: 4_000, want: 5_000},
		{name: "no duration gives no start", end: 9_000, want: 0},
		{name: "no end gives no start", duration: 4_000, want: 0},
		{name: "a duration reaching the epoch gives no start", end: 9_000, duration: 9_000, want: 0},
		{name: "a duration past the epoch gives no start", end: 9_000, duration: 1 << 63, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange, Act.
			got := startFromDuration(tc.end, tc.duration)

			// Assert.
			if got != tc.want {
				t.Fatalf("startFromDuration(%d, %d) = %d, want %d", tc.end, tc.duration, got, tc.want)
			}
		})
	}
}

func TestRunStartDerivesItsStartOnce(t *testing.T) {
	// Arrange.
	var start runStart

	// Act: a pair that gives none, then two that do.
	start.derive(9_000, 0)
	start.derive(9_000, 4_000)
	start.derive(20_000, 1_000)

	// Assert.
	if got := start.known(); got != 5_000 {
		t.Fatalf("known start = %d, want the first derived, 5000", got)
	}
}
