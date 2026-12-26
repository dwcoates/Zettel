package main

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
)

func TestStopEndsTheLoopAndWaitsForItToReturn(t *testing.T) {
	// Arrange: a loop that records, as it returns, that it saw its end.
	var returned atomic.Bool
	l := newNoticeLifetime(func(ctx context.Context) {
		<-ctx.Done()
		returned.Store(true)
	})
	l.Start()

	// Act.
	l.Stop()

	// Assert.
	if !returned.Load() {
		t.Fatal("Stop returned before the loop did")
	}
}

func TestStopRunsALoopNeverStarted(t *testing.T) {
	// Arrange.
	var runs atomic.Int32
	l := newNoticeLifetime(func(ctx context.Context) {
		runs.Add(1)
		<-ctx.Done()
	})

	// Act.
	l.Stop()

	// Assert.
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want the never-started loop run once to deliver what was pending", got)
	}
}

func TestASecondStartRunsNoSecondLoop(t *testing.T) {
	// Arrange.
	var runs atomic.Int32
	l := newNoticeLifetime(func(ctx context.Context) {
		runs.Add(1)
		<-ctx.Done()
	})
	l.Start()

	// Act.
	l.Start()
	l.Stop()

	// Assert.
	if got := runs.Load(); got != 1 {
		t.Fatalf("runs = %d, want one", got)
	}
}

// everyLoop is the program's full set of notifier loops, each one built by
// LOOP from its name.
func everyLoop(loop func(name string) func(ctx context.Context)) notifierLoops {
	return notifierLoops{
		QueueNotices:      loop("merge queue notices"),
		DerivedNotices:    loop("derived notices"),
		ConfigMonitor:     loop("configuration monitor"),
		FollowNotices:     loop("follow notices"),
		Gathers:           loop("gathers"),
		MainSync:          loop("main sync"),
		IntakeRetirements: loop("intake retirements"),
		StandingFinishes:  loop("standing finishes"),
		BypassTurnEnds:    loop("bypass turn ends"),
	}
}

func TestTheNotifierLifetimeRunsEveryLoop(t *testing.T) {
	// Arrange
	ran := make(chan string, 9)
	l, err := newNotifierLifetime(everyLoop(func(name string) func(ctx context.Context) {
		return func(ctx context.Context) {
			ran <- name
			<-ctx.Done()
		}
	}))
	if err != nil {
		t.Fatalf("newNotifierLifetime: %v", err)
	}

	// Act
	l.Start()
	l.Stop()

	// Assert
	close(ran)
	var got []string
	for name := range ran {
		got = append(got, name)
	}
	slices.Sort(got)
	want := []string{"bypass turn ends", "configuration monitor", "derived notices", "follow notices", "gathers",
		"intake retirements", "main sync", "merge queue notices", "standing finishes"}
	if !slices.Equal(got, want) {
		t.Fatalf("ran %v, want each loop once: %v", got, want)
	}
}

func TestTheNotifierLifetimeRefusesAMissingLoopByName(t *testing.T) {
	tests := []struct {
		name string
		drop func(l *notifierLoops)
	}{
		{name: "merge queue notices", drop: func(l *notifierLoops) { l.QueueNotices = nil }},
		{name: "derived notices", drop: func(l *notifierLoops) { l.DerivedNotices = nil }},
		{name: "configuration monitor", drop: func(l *notifierLoops) { l.ConfigMonitor = nil }},
		{name: "follow notices", drop: func(l *notifierLoops) { l.FollowNotices = nil }},
		{name: "gathers", drop: func(l *notifierLoops) { l.Gathers = nil }},
		{name: "main sync", drop: func(l *notifierLoops) { l.MainSync = nil }},
		{name: "intake retirements", drop: func(l *notifierLoops) { l.IntakeRetirements = nil }},
		{name: "standing finishes", drop: func(l *notifierLoops) { l.StandingFinishes = nil }},
		{name: "bypass turn ends", drop: func(l *notifierLoops) { l.BypassTurnEnds = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			loops := everyLoop(func(string) func(ctx context.Context) { return func(context.Context) {} })
			tt.drop(&loops)

			// Act
			l, err := newNotifierLifetime(loops)

			// Assert
			if want := "no " + tt.name + " loop"; err == nil || err.Error() != want || l != nil {
				t.Fatalf("newNotifierLifetime = %v, %v, want %q", l, err, want)
			}
		})
	}
}
