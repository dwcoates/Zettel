package proc

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
	"zettel/logging/clock"
)

func TestParseLoadAvg(t *testing.T) {
	tests := []struct {
		in      string
		want    float64
		wantErr bool
	}{
		{in: "{ 3.12 4.56 5.67 }", want: 3.12},
		{in: "{ 168.46 158.25 119.26 }\n", want: 168.46},
		{in: "{ }", wantErr: true},
		{in: "{ x 1 2 }", wantErr: true},
	}
	for _, tt := range tests {
		// Act
		got, err := ParseLoadAvg(tt.in)

		// Assert
		if (err != nil) != tt.wantErr || (!tt.wantErr && got != tt.want) {
			t.Errorf("ParseLoadAvg(%q) = %v, %v", tt.in, got, err)
		}
	}
}

// still is a clock moved by hand; waiting on it moves it by the wait.
type still struct {
	mu  sync.Mutex
	now time.Time
}

func (c *still) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *still) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

type noLog struct{}

func (noLog) Infof(string, ...any)  {}
func (noLog) Errorf(string, ...any) {}

// watch answers a Watch whose host's load is each of loads in turn, and how
// often it was read.
func watch(clock clock.Clock, loads ...string) (*Watch, *int) {
	reads := new(int)
	return &Watch{Gate: Gate{Log: noLog{}, MaxLoad: 32, QuietWait: time.Minute, Clock: clock, Run: func(context.Context, Cmd) (Result, error) {
		l := loads[min(*reads, len(loads)-1)]
		*reads++
		return Result{Lines: []Line{{Text: "{ " + l + " 1 1 }"}}}, nil
	}}}, reads
}

func TestOneReadingOfTheLoadServesEveryWorker(t *testing.T) {
	// Arrange
	clock := &still{now: time.Unix(1000, 0)}
	w, reads := watch(clock, "1.0")
	pass := func() {
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if err := w.Await(context.Background(), "x"); err != nil {
					t.Error(err)
				}
			}()
		}
		wg.Wait()
	}

	// Act
	pass()
	first := *reads
	clock.After(LoadPoll)
	pass()

	// Assert
	if first != 1 || *reads != 2 {
		t.Fatalf("the load was read %d times, then %d in all; want once each poll", first, *reads)
	}
}

func TestAWatchWaitsWhileTheHostIsLoaded(t *testing.T) {
	cases := []struct {
		name  string
		loads []string
		reads int
		want  string
	}{
		{"until it is quiet", []string{"90", "40", "3"}, 3, ""},
		{"and gives up in the end", []string{"90"}, 6, "stayed over 32"},
		{"and says what it could not read", []string{"x"}, 1, "vm.loadavg answered"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			w, reads := watch(&still{now: time.Unix(1000, 0)}, tc.loads...)

			// Act
			err := w.Await(context.Background(), "x")

			// Assert
			if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) || *reads != tc.reads {
				t.Fatalf("Await: %v after %d reads, want %q after %d", err, *reads, tc.want, tc.reads)
			}
		})
	}
}
