package sweepguard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/logging/clock/clocktest"
)

const (
	delay = 10 * time.Minute
	every = 24 * time.Hour
)

var start = time.Date(2026, 12, 24, 0, 57, 0, 0, time.UTC)

// schedule is one timetable, its clock and its log, over a record file.
type schedule struct {
	t     *testing.T
	table Timetable
	clock *clocktest.Fake
	log   *dlog.TestLogger
	// sweeps receives every sweep's instant, and answer is what each answers.
	sweeps chan time.Time
	answer func() error
	cancel context.CancelFunc
	done   chan error
}

func newSchedule(t *testing.T) *schedule {
	t.Helper()
	c := clocktest.NewFake(t, start)
	s := &schedule{t: t, clock: c, log: dlog.NewTestLogger(), sweeps: make(chan time.Time, 16)}
	s.table = Timetable{
		Name: "the test sweep", Op: op, RecordPath: filepath.Join(t.TempDir(), "sweeps", "test.json"),
		Clock: c, StartDelay: delay, Every: every,
	}
	// A sweep records its own completion unless the test says otherwise.
	s.answer = func() error { s.table.Completed(s.log); return nil }
	return s
}

// completedAt records a completion at at, as an earlier process would have.
func (s *schedule) completedAt(at time.Time) {
	s.t.Helper()
	if err := s.table.file().Save(completion{CompletedAt: at}); err != nil {
		s.t.Fatal(err)
	}
}

// run starts the schedule and answers its first wait.
func (s *schedule) run() time.Duration {
	s.t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel, s.done = cancel, make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		s.done <- s.table.Run(ctx, s.log, func(context.Context) error {
			s.sweeps <- s.clock.Now()
			return s.answer()
		})
	}()
	s.t.Cleanup(func() { cancel(); <-finished })
	return s.clock.NextAsked()
}

// wake moves the clock to at, which ends the wait in flight, and answers the
// next wait.
func (s *schedule) wake(at time.Time) time.Duration {
	s.clock.AdvanceTo(at)
	return s.clock.NextAsked()
}

func (s *schedule) records(level string) []dlog.Record {
	return dlog.FilterRecords(s.log.Records(), dlog.RecordQuery{Level: level, Operation: op})
}

// TestAStartSweepsOnlyWhenOneIsDue runs one start against each record it may
// find.
func TestAStartSweepsOnlyWhenOneIsDue(t *testing.T) {
	at := start.Add(delay)
	tests := []struct {
		name string
		// last is how long before the first look a sweep completed; nil keeps
		// no record.
		last     *time.Duration
		sweeps   int
		wantWait time.Duration
	}{
		{name: "no record is a first run", sweeps: 1, wantWait: RecheckEvery},
		{name: "one completed two hours ago is not repeated", last: ptr(2 * time.Hour), wantWait: RecheckEvery},
		{name: "one due within the hour is waited for exactly", last: ptr(every - 20*time.Minute), wantWait: 20 * time.Minute},
		{name: "one completed a cadence ago is due", last: ptr(every), sweeps: 1, wantWait: RecheckEvery},
		{name: "one long overdue is due", last: ptr(9 * every), sweeps: 1, wantWait: RecheckEvery},
		{name: "one completed in the future is no guide", last: ptr(-time.Hour), sweeps: 1, wantWait: RecheckEvery},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s := newSchedule(t)
			if tt.last != nil {
				s.completedAt(at.Add(-*tt.last))
			}

			// Act.
			first := s.run()
			early := len(s.sweeps)
			next := s.wake(at)

			// Assert.
			if first != delay || early != 0 {
				t.Fatalf("the first look came after %v with %d sweeps before it, want %v and none", first, early, delay)
			}
			if len(s.sweeps) != tt.sweeps || next != tt.wantWait {
				t.Fatalf("%d sweeps and then a wait of %v, want %d and %v", len(s.sweeps), next, tt.sweeps, tt.wantWait)
			}
			if errs := s.records("error"); len(errs) != 0 {
				t.Fatalf("errors %+v, want none", errs)
			}
		})
	}
}

func ptr(d time.Duration) *time.Duration { return &d }

func TestTheNextSweepIsACadenceAfterTheLastCompleted(t *testing.T) {
	// Arrange.
	s := newSchedule(t)
	s.run()
	swept := start.Add(delay)
	s.wake(swept)
	<-s.sweeps

	// Act: a minute short of the cadence, and then the cadence.
	wait := s.wake(swept.Add(every - time.Minute))
	early := len(s.sweeps)
	s.wake(swept.Add(every))

	// Assert.
	if wait != time.Minute || early != 0 || len(s.sweeps) != 1 {
		t.Fatalf("waited %v having swept %d early and %d on time, want a minute, none and one", wait, early, len(s.sweeps))
	}
}

func TestASweepAnotherCallerCompletedCounts(t *testing.T) {
	// Arrange: a person's sweep completes five hours into the wait.
	s := newSchedule(t)
	s.run()
	swept := start.Add(delay)
	s.wake(swept)
	<-s.sweeps
	s.completedAt(swept.Add(5 * time.Hour))

	// Act.
	wait := s.wake(swept.Add(every))

	// Assert.
	if len(s.sweeps) != 0 || wait != RecheckEvery {
		t.Fatalf("%d sweeps and a wait of %v, want none until a cadence after that one", len(s.sweeps), wait)
	}
}

// TestASweepThatDidNotComplete says when each kind of unfinished sweep is tried
// again.
func TestASweepThatDidNotComplete(t *testing.T) {
	tests := []struct {
		name   string
		answer error
		// hourOn is whether an hour later the sweep is tried again.
		hourOn bool
	}{
		{name: "one that failed waits the cadence", answer: errors.New("the registry is locked")},
		{name: "one refused by a sweep of this process is tried within the hour", answer: ErrRunning, hourOn: true},
		{name: "one refused by another process's is tried within the hour", answer: ErrHeldElsewhere, hourOn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s := newSchedule(t)
			s.answer = func() error { return tt.answer }
			s.run()
			tried := start.Add(delay)

			// Act.
			wait := s.wake(tried)
			<-s.sweeps
			s.wake(tried.Add(RecheckEvery))
			hourOn := len(s.sweeps) == 1
			s.wake(tried.Add(every))

			// Assert.
			if wait != RecheckEvery || hourOn != tt.hourOn || len(s.sweeps) == 0 {
				t.Fatalf("waited %v, tried again an hour on %v and %d times by the cadence; want %v, %v and at least once", wait, hourOn, len(s.sweeps), RecheckEvery, tt.hourOn)
			}
			if _, found, _ := s.table.file().Load(); found {
				t.Fatal("an unfinished sweep was recorded as completed")
			}
		})
	}
}

func TestASweepCutOffByAStopRunsAgainAtTheNextStart(t *testing.T) {
	// Arrange: the stop comes while the sweep runs.
	s := newSchedule(t)
	s.answer = func() error { s.cancel(); return context.Canceled }
	s.run()
	s.clock.AdvanceTo(start.Add(delay))
	err := <-s.done
	<-s.sweeps

	// Act.
	s.answer = func() error { return nil }
	s.run()
	s.wake(start.Add(2 * delay))

	// Assert.
	if !errors.Is(err, context.Canceled) || len(s.sweeps) != 1 {
		t.Fatalf("Run = %v and the next start swept %d times, want context.Canceled and once", err, len(s.sweeps))
	}
}

func TestAClockSetBackAfterASweepDoesNotHoldTheNextOff(t *testing.T) {
	// Arrange: the sweep ran while the clock stood a year ahead.
	s := newSchedule(t)
	s.run()
	wait := s.wake(start.AddDate(1, 0, 0))
	<-s.sweeps

	// Act: the clock is set back, and the wait in flight ends an hour after
	// the start.
	s.clock.SetBack(start.Add(time.Hour).Add(-wait))
	s.wake(start.Add(time.Hour))

	// Assert.
	infos := s.records("info")
	if len(s.sweeps) != 1 || len(infos) != 1 || infos[0].Context["sweep"] != "the test sweep" ||
		infos[0].Message != "a sweep's last completion lies in the future, so the clock was set back; its schedule goes by this process's own sweeps" {
		t.Fatalf("%d sweeps, records %+v; want one sweep and the reason", len(s.sweeps), infos)
	}
}

func TestARecordThatCannotBeReadIsAnErrorAndTheSweepRuns(t *testing.T) {
	for _, tt := range []struct{ name, body string }{
		{"one that is not a record", "{"},
		{"one that names no time", "{}"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			s := newSchedule(t)
			s.completedAt(start)
			if err := os.WriteFile(s.table.RecordPath, []byte(tt.body), 0o600); err != nil {
				t.Fatal(err)
			}
			s.run()

			// Act.
			s.wake(start.Add(delay))

			// Assert: the sweep replaced the record.
			errs := s.records("error")
			if len(s.sweeps) != 1 || len(errs) != 1 || errs[0].Context["record"] != s.table.RecordPath || errs[0].Context["cause"] == "" ||
				errs[0].Message != "a sweep's last completion could not be read; its schedule goes by this process's own sweeps" {
				t.Fatalf("%d sweeps, errors %+v; want one of each", len(s.sweeps), errs)
			}
			if kept, found, err := s.table.file().Load(); err != nil || !found || !kept.CompletedAt.Equal(start.Add(delay)) {
				t.Fatalf("the record is (%v, %v, %v), want the sweep's completion", kept, found, err)
			}
		})
	}
}

func TestACompletionThatCannotBeRecordedIsAnErrorAndTheProcessStillWaits(t *testing.T) {
	// Arrange: the record's directory is a file.
	s := newSchedule(t)
	if err := os.WriteFile(filepath.Dir(s.table.RecordPath), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.run()

	// Act.
	s.wake(start.Add(delay))
	<-s.sweeps
	s.wake(start.Add(delay + RecheckEvery))

	// Assert.
	if len(s.sweeps) != 0 {
		t.Fatal("a sweep whose completion was not recorded ran again within the cadence")
	}
	// The record cannot be read either, which the second look does not repeat.
	want := []string{
		"a sweep's last completion could not be read; its schedule goes by this process's own sweeps",
		"a sweep's completion could not be recorded; the next start runs it again",
	}
	var got []string
	for _, r := range s.records("error") {
		got = append(got, r.Message)
		if r.Context["record"] != s.table.RecordPath || r.Context["cause"] == "" {
			t.Fatalf("record %+v names neither the record nor the cause", r)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("errors %q, want %q", got, want)
	}
}

func TestAWaitForTheNextSweepIsRecordedOncePerDueTime(t *testing.T) {
	// Arrange.
	s := newSchedule(t)
	s.completedAt(start)
	s.run()

	// Act: two looks at one due time, and one at a later.
	s.wake(start.Add(time.Hour))
	s.wake(start.Add(2 * time.Hour))
	s.completedAt(start.Add(2 * time.Hour))
	s.wake(start.Add(3 * time.Hour))

	// Assert.
	infos := s.records("info")
	var due []any
	for _, r := range infos {
		if r.Message != "a sweep is not due yet" || r.Context["sweep"] != "the test sweep" {
			t.Fatalf("record %+v, want a wait for the next sweep", r)
		}
		due = append(due, r.Context["next_due"])
	}
	want := []any{start.Add(every).Format(time.RFC3339), start.Add(2*time.Hour + every).Format(time.RFC3339)}
	if len(s.sweeps) != 0 || !slices.Equal(due, want) {
		t.Fatalf("%d sweeps, due times recorded %v; want none and %v", len(s.sweeps), due, want)
	}
}

func TestAScheduledSweepThatFindsOneRunningIsRecordedAtDebug(t *testing.T) {
	// Arrange.
	s := newSchedule(t)
	s.answer = func() error { return ErrHeldElsewhere }
	s.run()

	// Act.
	s.wake(start.Add(delay))

	// Assert.
	records := s.records("debug")
	if len(records) != 1 || records[0].Message != "a scheduled sweep found one already running" || records[0].Context["cause"] != ErrHeldElsewhere.Error() {
		t.Fatalf("records %+v, want the refusal and its cause", records)
	}
}

// TestASweepThatIsNeededSoonerDoesNotWaitForItsCadence drives a timetable that
// asks, a minute apart, whether a sweep is needed before it is due.
func TestASweepThatIsNeededSoonerDoesNotWaitForItsCadence(t *testing.T) {
	// Arrange: a sweep that completed as the schedule starts.
	s := newSchedule(t)
	s.completedAt(start)
	var needed bool
	var asked []time.Time
	s.table.Sooner = func(at time.Time) bool { asked = append(asked, at); return needed }
	s.table.CheckEvery = time.Minute
	s.run()
	first := start.Add(delay)

	// Act.
	notNeeded := s.wake(first)
	before := len(s.sweeps)
	needed = true
	after := s.wake(first.Add(time.Minute))
	needed = false
	s.wake(first.Add(2 * time.Minute))

	// Assert.
	if notNeeded != time.Minute || before != 0 {
		t.Fatalf("a sweep not needed ran %d times and was followed by a wait of %v, want none and a minute", before, notNeeded)
	}
	if after != time.Minute || len(s.sweeps) != 1 {
		t.Fatalf("a sweep needed once ran %d times and was followed by a wait of %v, want once and a minute", len(s.sweeps), after)
	}
	if want := []time.Time{first, first.Add(time.Minute), first.Add(2 * time.Minute)}; !slices.EqualFunc(asked, want, time.Time.Equal) {
		t.Fatalf("asked at %v, want %v", asked, want)
	}
}

func TestATimetableIsRefusedWithoutItsParts(t *testing.T) {
	tests := []struct {
		name string
		edit func(*Timetable)
	}{
		{"no name", func(t *Timetable) { t.Name = "" }},
		{"no operation", func(t *Timetable) { t.Op = "" }},
		{"no record", func(t *Timetable) { t.RecordPath = "" }},
		{"no clock", func(t *Timetable) { t.Clock = nil }},
		{"a negative start delay", func(t *Timetable) { t.StartDelay = -1 }},
		{"no cadence", func(t *Timetable) { t.Every = 0 }},
		{"a reason to sweep sooner that is never asked", func(t *Timetable) { t.Sooner = func(time.Time) bool { return false } }},
		{"a cadence to ask at and nothing to ask", func(t *Timetable) { t.CheckEvery = time.Minute }},
		{"a negative cadence to ask at", func(t *Timetable) { t.CheckEvery = -time.Minute }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			table := newSchedule(t).table
			if err := table.Check(); err != nil {
				t.Fatalf("Check of a whole timetable = %v", err)
			}
			tt.edit(&table)

			// Act, Assert.
			if table.Check() == nil {
				t.Fatal("Check = nil, want a refusal")
			}
		})
	}
}
