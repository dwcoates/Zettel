package storeprocess

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"zettel/logging/kernelevent/awaittest"
)

func TestParsePSTimeReadsEveryShapeOfPSTimeColumn(t *testing.T) {
	tests := []struct {
		text string
		want time.Duration
	}{
		{text: "0:00.05", want: 50 * time.Millisecond},
		{text: "1:02.50", want: 62500 * time.Millisecond},
		{text: "1:00:00", want: time.Hour},
		{text: "12.30", want: 12300 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			// Act.
			got, err := parsePSTime(tt.text)

			// Assert.
			if err != nil || got != tt.want {
				t.Fatalf("parsePSTime(%q) = %v, %v; want %v", tt.text, got, err, tt.want)
			}
		})
	}
}

func TestParsePSTimeRefusesWhatIsNotATime(t *testing.T) {
	for _, text := range []string{"", "a:00", "0:xx", "1:2:3:4"} {
		t.Run(text, func(t *testing.T) {
			// Act.
			_, err := parsePSTime(text)

			// Assert.
			if err == nil {
				t.Fatalf("parsePSTime(%q) accepted it", text)
			}
		})
	}
}

func TestProcessCPUReadsALiveProcess(t *testing.T) {
	// Act: this test process is live, and has run.
	cpu, err := CPU(os.Getpid())

	// Assert.
	if err != nil || cpu < 0 {
		t.Fatalf("CPU(self) = %v, %v; want a reading", cpu, err)
	}
}

// fakeCPU is a CPU reading that advances by STEP on every read.
func fakeCPU(step time.Duration) func() (time.Duration, error) {
	var mu sync.Mutex
	var now time.Duration
	return func() (time.Duration, error) {
		mu.Lock()
		defer mu.Unlock()
		now += step
		return now, nil
	}
}

// awaitQuiet is Await over a directory nothing writes to, W's CPU read at each
// of TICKS ticks that have already come.
func awaitQuiet(t *testing.T, w Wait, ticks int) (Outcome, error) {
	t.Helper()
	pace := make(chan time.Time, ticks)
	for range ticks {
		pace <- time.Now()
	}
	w.Pace, w.Paths, w.Retry = pace, awaittest.Files(filepath.Join(t.TempDir(), "store.log")), awaittest.NewRetry(t.Logf)
	return Await(w)
}

func TestAwaitConditionAnswersAtOnceWhenTheConditionHolds(t *testing.T) {
	// Act.
	outcome, err := awaitQuiet(t, Wait{
		Cond: func() bool { return true }, CPU: fakeCPU(0), Exited: make(chan struct{}),
		Budget: time.Hour, Guard: time.Hour,
	}, 0)

	// Assert.
	if err != nil || outcome.Stalled != "" {
		t.Fatalf("Await = %+v, %v; want the condition held", outcome, err)
	}
}

func TestAwaitConditionLooksAgainAtARecordTheProcessWrites(t *testing.T) {
	// Arrange: the condition holds from the record on, which is written once
	// the wait has looked under its watch (the second look).
	log := filepath.Join(t.TempDir(), "store.log")
	looks := 0
	cond := func() bool {
		if looks++; looks == 2 {
			if err := os.WriteFile(log, []byte("{}\n"), 0o600); err != nil {
				t.Fatalf("write the record: %v", err)
			}
		}
		return looks > 2
	}

	// Act: the guard is the hang guard of the suite that waits on a real store.
	outcome, err := Await(Wait{
		Cond: cond, Paths: awaittest.Log(log), Retry: awaittest.NewRetry(t.Logf), CPU: fakeCPU(0),
		Exited: make(chan struct{}), Budget: time.Hour, Guard: 12 * time.Second,
	})

	// Assert.
	if err != nil || outcome.Stalled != "" {
		t.Fatalf("Await = %+v, %v; want the condition held after the record", outcome, err)
	}
}

func TestAwaitConditionCallsAProcessThatBurnsItsCPUBudgetStalled(t *testing.T) {
	// Act: every reading has spent another second; the budget is 1ms.
	outcome, err := awaitQuiet(t, Wait{
		Cond: func() bool { return false }, CPU: fakeCPU(time.Second), Exited: make(chan struct{}),
		Budget: time.Millisecond, Guard: time.Hour,
	}, 1)

	// Assert.
	if err != nil || !strings.Contains(outcome.Stalled, "1s of its own CPU (budget 1ms)") {
		t.Fatalf("Await = %+v, %v; want a CPU-budget stall", outcome, err)
	}
}

func TestAwaitConditionWaitsOutAStarvedProcessUntilTheHangGuard(t *testing.T) {
	// Act: the process never gets CPU, so only the wall-clock guard ends it.
	outcome, err := awaitQuiet(t, Wait{
		Cond: func() bool { return false }, CPU: fakeCPU(0), Exited: make(chan struct{}),
		Budget: time.Millisecond, Guard: 120 * time.Millisecond,
	}, 2)

	// Assert: never called stuck on CPU it did not spend.
	if err != nil || !strings.Contains(outcome.Stalled, "not scheduled enough") || outcome.Wall < 120*time.Millisecond {
		t.Fatalf("Await = %+v, %v; want the hang guard after its full wall bound", outcome, err)
	}
}

func TestAwaitConditionAnswersAnExitedProcess(t *testing.T) {
	// Arrange.
	exited := make(chan struct{})
	close(exited)

	// Act.
	_, err := awaitQuiet(t, Wait{
		Cond: func() bool { return false }, CPU: fakeCPU(0), Exited: exited,
		Budget: time.Hour, Guard: time.Hour,
	}, 0)

	// Assert.
	if !errors.Is(err, ErrExited) {
		t.Fatalf("Await = %v, want ErrExited", err)
	}
}

func TestAwaitConditionReportsACPUReadingThatFails(t *testing.T) {
	// Act.
	_, err := awaitQuiet(t, Wait{
		Cond:   func() bool { return false },
		CPU:    func() (time.Duration, error) { return 0, errors.New("no such process") },
		Exited: make(chan struct{}), Budget: time.Hour, Guard: time.Hour,
	}, 1)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "no such process") {
		t.Fatalf("Await = %v, want the reading's error", err)
	}
}
