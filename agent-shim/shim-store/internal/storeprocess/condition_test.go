package storeprocess

import (
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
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

func TestAwaitConditionAnswersAtOnceWhenTheConditionHolds(t *testing.T) {
	// Act.
	outcome, err := Await(Wait{
		Cond: func() bool { return true }, CPU: fakeCPU(0), Exited: make(chan struct{}),
		Budget: time.Hour, Guard: time.Hour,
	})

	// Assert.
	if err != nil || outcome.Stalled != "" {
		t.Fatalf("Await = %+v, %v; want the condition held", outcome, err)
	}
}

func TestAwaitConditionCallsAProcessThatBurnsItsCPUBudgetStalled(t *testing.T) {
	// Act: every reading has spent another second; the budget is 1ms.
	outcome, err := Await(Wait{
		Cond: func() bool { return false }, CPU: fakeCPU(time.Second), Exited: make(chan struct{}),
		Budget: time.Millisecond, Guard: time.Hour,
	})

	// Assert.
	if err != nil || !strings.Contains(outcome.Stalled, "of its own CPU (budget") {
		t.Fatalf("Await = %+v, %v; want a CPU-budget stall", outcome, err)
	}
}

func TestAwaitConditionWaitsOutAStarvedProcessUntilTheHangGuard(t *testing.T) {
	// Act: the process never gets CPU, so only the wall-clock guard ends it.
	outcome, err := Await(Wait{
		Cond: func() bool { return false }, CPU: fakeCPU(0), Exited: make(chan struct{}),
		Budget: time.Millisecond, Guard: 120 * time.Millisecond,
	})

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
	_, err := Await(Wait{
		Cond: func() bool { return false }, CPU: fakeCPU(0), Exited: exited,
		Budget: time.Hour, Guard: time.Hour,
	})

	// Assert.
	if !errors.Is(err, ErrExited) {
		t.Fatalf("Await = %v, want ErrExited", err)
	}
}

func TestAwaitConditionReportsACPUReadingThatFails(t *testing.T) {
	// Act.
	_, err := Await(Wait{
		Cond:   func() bool { return false },
		CPU:    func() (time.Duration, error) { return 0, errors.New("no such process") },
		Exited: make(chan struct{}), Budget: time.Hour, Guard: time.Hour,
	})

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "no such process") {
		t.Fatalf("Await = %v, want the reading's error", err)
	}
}
