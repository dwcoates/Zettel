package hostcpu

import (
	"errors"
	"math"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBusy(t *testing.T) {
	prev := Times{User: 10, System: 5, Idle: 80, Nice: 5}
	cases := []struct {
		name    string
		now     Times
		want    float64
		wantErr string
	}{
		{name: "a quarter busy", now: Times{User: 15, System: 10, Idle: 110, Nice: 5}, want: 0.25},
		{name: "nice time is busy time", now: Times{User: 10, System: 5, Idle: 90, Nice: 15}, want: 0.5},
		{name: "a wholly idle interval", now: Times{User: 10, System: 5, Idle: 100, Nice: 5}, want: 0},
		{name: "a wholly busy interval", now: Times{User: 30, System: 5, Idle: 80, Nice: 5}, want: 1},
		{name: "counters that did not move answer that they stand still", now: prev, wantErr: "no CPU counter moved"},
		{name: "counters that went backwards are refused", now: Times{User: 1, System: 1, Idle: 1, Nice: 1}, wantErr: "ran backwards"},
		{name: "busy time that went backwards is refused", now: Times{User: 5, System: 5, Idle: 120, Nice: 5}, wantErr: "ran backwards"},
		{name: "idle time that went backwards is refused", now: Times{User: 20, System: 5, Idle: 70, Nice: 5}, wantErr: "ran backwards"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := tc.now.Busy(prev)

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Busy = %v, %v; want an error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("Busy = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestBusyReadsAHostWithNoIdleTimeAsWhollyBusy(t *testing.T) {
	// Arrange: counters as the kernel's ticks give them, over enough busy
	// intervals that differencing the totals rounds some above the whole.
	const idle, nice = 9000000.0 / 100, 1234.0 / 100
	for i := range 100000 {
		prev := Times{User: float64(5000000+i*7) / 100, System: float64(3000000+i*3) / 100, Idle: idle, Nice: nice}
		now := Times{User: float64(5000000+i*7+1200) / 100, System: float64(3000000+i*3+400) / 100, Idle: idle, Nice: nice}

		// Act
		got, err := now.Busy(prev)

		// Assert
		if err != nil || got != 1 {
			t.Fatalf("interval %d: Busy = %v, %v; want exactly 1", i, got, err)
		}
	}
}

func TestBusyAnswersErrStillForCountersThatStandStill(t *testing.T) {
	// Arrange
	read := Times{User: 10, System: 5, Idle: 80, Nice: 5}

	// Act
	_, err := read.Busy(read)

	// Assert
	if !errors.Is(err, ErrStill) {
		t.Fatalf("Busy = %v; want ErrStill", err)
	}
}

func TestParseProcStat(t *testing.T) {
	cases := []struct {
		name    string
		data    string
		want    Times
		wantErr string
	}{
		{
			name: "interrupts and steal are system time, iowait is idle",
			data: "cpu  100 20 300 4000 50 6 7 8 0 0\ncpu0 1 2 3 4 5 6 7 8 0 0\n",
			want: Times{User: 1, Nice: 0.2, System: 3 + 0.06 + 0.07 + 0.08, Idle: 40 + 0.5},
		},
		{name: "a first line that is not the aggregate", data: "cpu0 1 2 3 4 5 6 7 8\n", wantErr: "not the aggregate cpu line"},
		{name: "too few times", data: "cpu 1 2 3 4\n", wantErr: "not the aggregate cpu line"},
		{name: "a time that is not a number", data: "cpu 1 2 x 4 5 6 7 8\n", wantErr: "cpu time 3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := parseProcStat([]byte(tc.data))

			// Assert
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parseProcStat = %+v, %v; want an error containing %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || !near(got, tc.want) {
				t.Fatalf("parseProcStat = %+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
}

func TestReadAnswersTheHostsCountersInOrder(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("no reader on %s", runtime.GOOS)
	}
	// Act
	first, err := Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	second, err := Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	// Assert: a booted host has spent time, and no counter runs backwards.
	if first.Total() <= 0 || first.Idle <= 0 {
		t.Fatalf("Read = %+v; want a host that has spent time, some of it idle", first)
	}
	if second.User < first.User || second.System < first.System || second.Idle < first.Idle || second.Nice < first.Nice {
		t.Fatalf("Read went backwards: %+v then %+v", first, second)
	}
}

func near(a, b Times) bool {
	const eps = 1e-9
	return math.Abs(a.User-b.User) < eps && math.Abs(a.System-b.System) < eps && math.Abs(a.Idle-b.Idle) < eps && math.Abs(a.Nice-b.Nice) < eps
}

func TestReadMovesForwardAcrossWorkTheCallerDid(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skipf("no reader on %s", runtime.GOOS)
	}
	// Arrange: the reads straddle five of the kernel's 10ms ticks of this
	// goroutine's own work, so a reader answering a cached copy (Darwin's
	// rate-limited host_statistics) answers the same counters twice.
	first, err := Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	for end := time.Now().Add(50 * time.Millisecond); time.Now().Before(end); {
	}

	// Act
	second, err := Read()
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	// Assert
	if _, err := second.Busy(first); err != nil {
		t.Fatalf("Busy across 50ms of work = %v; want counters that moved forward", err)
	}
}
