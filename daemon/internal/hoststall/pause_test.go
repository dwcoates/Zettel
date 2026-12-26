package hoststall

import (
	"maps"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock/clocktest"
)

// pausingMonitor makes a monitor over C whose wall clock C.ahead sets and whose
// process's CPU time CPU holds, and the logger its records go to.
func pausingMonitor(c *twoClocks, cpu *time.Duration) (*Monitor, *dlog.TestLogger) {
	log := dlog.NewTestLogger()
	m := New(period, c.Fake, log)
	m.wall = func(t time.Time) time.Time { return t.Add(c.ahead) }
	m.cpu, m.lastCPU = func() time.Duration { return *cpu }, *cpu
	return m, log
}

func TestALateTickIsRecordedWithWhatHeldItUp(t *testing.T) {
	// One tick comes runMS of the host's running after the last, the host
	// having slept sleptMS and the daemon having used cpuMS meanwhile.
	tests := []struct {
		name                  string
		runMS, sleptMS, cpuMS int
		operation             string
		want                  dlog.Context
	}{
		{name: "a tick on time records nothing", runMS: 250, cpuMS: 40},
		{name: "a tick late by under the floor records nothing", runMS: 349, cpuMS: 40},
		{
			name: "a daemon the host did not run used no CPU", runMS: 948, cpuMS: 3,
			operation: "daemon.hoststall.paused",
			want:      dlog.Context{"paused_ms": int64(698), "slept_ms": int64(0), "cpu_ms": int64(3), "pauses_since_last": 0, "longest_since_last_ms": int64(0)},
		},
		{
			name: "a daemon kept busy says so", runMS: 350, cpuMS: 900,
			operation: "daemon.hoststall.paused",
			want:      dlog.Context{"paused_ms": int64(100), "slept_ms": int64(0), "cpu_ms": int64(900), "pauses_since_last": 0, "longest_since_last_ms": int64(0)},
		},
		{
			name: "a sleep alone is no pause", runMS: 250, sleptMS: 60000,
			operation: "daemon.hoststall.slept",
			want:      dlog.Context{"slept_ms": int64(60000)},
		},
		{
			name: "a pause beside a sleep says how long each was", runMS: 2650, sleptMS: 60000, cpuMS: 5,
			operation: "daemon.hoststall.paused",
			want:      dlog.Context{"paused_ms": int64(2400), "slept_ms": int64(60000), "cpu_ms": int64(5), "pauses_since_last": 0, "longest_since_last_ms": int64(0)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c := &twoClocks{Fake: clocktest.NewFake(t, time.Unix(1000, 0))}
			cpu := time.Hour
			m, log := pausingMonitor(c, &cpu)
			c.Advance(time.Duration(tt.runMS) * time.Millisecond)
			c.ahead = time.Duration(tt.sleptMS) * time.Millisecond
			cpu += time.Duration(tt.cpuMS) * time.Millisecond

			// Act
			m.observe()

			// Assert
			records := log.Records()
			if tt.operation == "" {
				if len(records) != 0 {
					t.Fatalf("records = %+v, want none", records)
				}
				return
			}
			if len(records) != 1 || records[0].Level != "info" || records[0].Operation != tt.operation || !maps.Equal(records[0].Context, tt.want) {
				t.Fatalf("records = %+v, want one %s at info with %v", records, tt.operation, tt.want)
			}
		})
	}
}

func TestPausesCloseTogetherAreOneRecordAndTheNextCountsThem(t *testing.T) {
	// Arrange: a pause recorded, then two within the second after it.
	c := &twoClocks{Fake: clocktest.NewFake(t, time.Unix(1000, 0))}
	var cpu time.Duration
	m, log := pausingMonitor(c, &cpu)
	for _, late := range []time.Duration{200, 150, 120} {
		c.Advance(period + late*time.Millisecond)
		m.observe()
	}

	// Act: one more, past that second.
	c.Advance(period + time.Second)
	m.observe()

	// Assert
	records := log.Records()
	if len(records) != 2 {
		t.Fatalf("wrote %d records, want the first pause's and the last's: %+v", len(records), records)
	}
	if got := records[1].Context; got["pauses_since_last"] != 2 || got["longest_since_last_ms"] != int64(150) {
		t.Fatalf("the last record's context = %v, want the 2 turned away and their longest, 150ms", got)
	}
}

func TestTheProcessesCPUTimeIsReadFromTheKernel(t *testing.T) {
	// Act
	before := processCPU()
	after := processCPU()

	// Assert
	if before <= 0 || after < before {
		t.Fatalf("the CPU time read %v, then %v; want a running process's, never falling", before, after)
	}
}
