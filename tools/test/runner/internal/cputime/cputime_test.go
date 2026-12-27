package cputime

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/testtimes"
)

// reads scripts a sampler's reads: each read answers the next growth, or the
// next error; the clock advances one second per read.
type reads struct {
	growth []map[string]cores.MarkGrowth
	errs   []error
	i      int
	now    time.Time
}

func (r *reads) read() (map[string]cores.MarkGrowth, error) {
	i := r.i
	r.i++
	r.now = r.now.Add(time.Second)
	if i < len(r.errs) && r.errs[i] != nil {
		return nil, r.errs[i]
	}
	return r.growth[i], nil
}

func newSampler(r *reads, log *run.Log) *Sampler {
	return &Sampler{Read: r.read, Now: func() time.Time { return r.now }, Log: log, Pid: 7}
}

func TestSamplerKeepsEachOfThisRunsUnitsIntervals(t *testing.T) {
	// Arrange: the first read is the baseline; another run's unit (8/x) is
	// on the host too.
	t0 := time.Unix(1_800_000_000, 0)
	r := &reads{now: t0, growth: []map[string]cores.MarkGrowth{
		{"7/a": {CPU: 5}},
		{"7/a": {CPU: 1}, "7/b": {CPU: 0.5}, "8/x": {CPU: 3}},
		{"7/a": {CPU: 0.25}, "7/b": {CPU: 0}},
	}}
	s := newSampler(r, &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now})

	// Act
	for range r.growth {
		s.read()
	}

	// Assert
	wantA := []testtimes.CPUSlice{
		{From: t0.Add(time.Second), To: t0.Add(2 * time.Second), CPU: 1},
		{From: t0.Add(2 * time.Second), To: t0.Add(3 * time.Second), CPU: 0.25},
	}
	if got := s.Take("a"); !reflect.DeepEqual(got, wantA) {
		t.Fatalf("Take(a) = %+v; want %+v", got, wantA)
	}
	if got := s.Take("b"); len(got) != 1 || got[0].CPU != 0.5 {
		t.Fatalf("Take(b) = %+v; want its one interval of 0.5s", got)
	}
	if got := s.Take("a"); got != nil {
		t.Fatalf("a second Take(a) = %+v; want nothing, the first took them", got)
	}
	if _, kept := s.slices["8/x"]; kept {
		t.Fatalf("another run's unit 8/x was kept: %+v", s.slices)
	}
}

func TestSamplerCountsAFailedReadsIntervalInTheNextAndLogsIt(t *testing.T) {
	// Arrange
	t0 := time.Unix(1_800_000_000, 0)
	r := &reads{now: t0,
		growth: []map[string]cores.MarkGrowth{{}, nil, {"7/a": {CPU: 2}}},
		errs:   []error{nil, errors.New("proc_info answered EIO"), nil},
	}
	errOut := &bytes.Buffer{}
	s := newSampler(r, &run.Log{Out: &bytes.Buffer{}, Err: errOut, Now: time.Now})

	// Act
	for range r.growth {
		s.read()
	}

	// Assert: one interval from the last good read, and the failure logged
	// with the instants it spans.
	want := []testtimes.CPUSlice{{From: t0.Add(time.Second), To: t0.Add(3 * time.Second), CPU: 2}}
	if got := s.Take("a"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Take(a) = %+v; want %+v", got, want)
	}
	logged := errOut.String()
	for _, part := range []string{"ERROR", "reading the units' CPU", "proc_info answered EIO", t0.Add(time.Second).Format(time.RFC3339Nano)} {
		if !strings.Contains(logged, part) {
			t.Fatalf("log %q does not say %q", logged, part)
		}
	}
}

func TestSamplerTagsAUnitWithThisRunsPid(t *testing.T) {
	s := &Sampler{Pid: 42}
	if got, want := s.Tag("daemon:integration#00"), cores.UnitTag(42, "daemon:integration#00"); got != want {
		t.Fatalf("Tag = %q, want the shared unit tag %q", got, want)
	}
}

func TestSamplerRunReadsAtEveryTickUntilItsContextEnds(t *testing.T) {
	// Arrange
	t0 := time.Unix(1_800_000_000, 0)
	r := &reads{now: t0, growth: []map[string]cores.MarkGrowth{{}, {"7/a": {CPU: 1}}, {"7/a": {CPU: 1}}}}
	ticks := make(chan time.Time)
	s := newSampler(r, &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now})
	s.Ticks = ticks
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	// Act: the baseline read, then two ticks.
	go func() { s.Run(ctx); close(done) }()
	ticks <- time.Time{}
	ticks <- time.Time{}
	cancel()
	<-done

	// Assert
	if got := s.Take("a"); len(got) != 2 {
		t.Fatalf("Take(a) = %+v; want two intervals", got)
	}
}

func TestSamplerKeepsTheProcessesEachIntervalStarted(t *testing.T) {
	// Arrange: the second read saw two new processes of a; the third saw one
	// more that had used no CPU yet.
	t0 := time.Unix(1_800_000_000, 0)
	r := &reads{now: t0, growth: []map[string]cores.MarkGrowth{
		{},
		{"7/a": {CPU: 1, Started: 2}},
		{"7/a": {Started: 1}},
	}}
	s := newSampler(r, &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now})

	// Act
	for range r.growth {
		s.read()
	}

	// Assert
	want := []testtimes.CPUSlice{
		{From: t0.Add(time.Second), To: t0.Add(2 * time.Second), CPU: 1, Started: 2},
		{From: t0.Add(2 * time.Second), To: t0.Add(3 * time.Second), Started: 1},
	}
	if got := s.Take("a"); !reflect.DeepEqual(got, want) {
		t.Fatalf("Take(a) = %+v; want %+v", got, want)
	}
}

func TestSamplerFoldsEachIntervalsProgramsIntoTheirLabels(t *testing.T) {
	// Arrange: a daemon, two test binaries and the fake git used the interval.
	t0 := time.Unix(1_800_000_000, 0)
	r := &reads{now: t0, growth: []map[string]cores.MarkGrowth{
		{},
		{"7/a": {CPU: 3, Programs: map[string]float64{"zettel": 1, "git": 0.5, "_.test": 1, "integration.test": 0.5}}},
	}}
	s := newSampler(r, &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now})

	// Act
	for range r.growth {
		s.read()
	}

	// Assert
	got := s.Take("a")
	want := map[string]float64{testtimes.ProgramDaemon: 1, testtimes.ProgramGit: 0.5, testtimes.ProgramTestBinary: 1.5}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Programs, want) {
		t.Fatalf("Take(a) = %+v; want one interval with programs %v", got, want)
	}
}

func TestMeterAnswersTheCPUAUnitUsedInAll(t *testing.T) {
	// Arrange: the first read is the baseline; another run's unit (8/x) is
	// on the host too.
	r := &reads{now: time.Unix(1_800_000_000, 0), growth: []map[string]cores.MarkGrowth{
		{"7/a": {CPU: 5, Alive: 1}},
		{"7/a": {CPU: 1, Alive: 1}, "7/b": {CPU: 0.5, Alive: 1}},
		{"7/a": {CPU: 2.25, Alive: 1}, "8/x": {CPU: 3, Alive: 1}},
	}}
	m := &Meter{Read: r.read, Now: func() time.Time { return r.now }, Log: &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now}, Pid: 7}

	// Act
	for range r.growth {
		m.read()
	}

	// Assert
	for id, want := range map[string]run.UnitUse{"a": {CPU: 8.25, Moved: 8.25, Seen: 2 * time.Second, Reads: 3}, "b": {CPU: 0.5, Moved: 0.5, Reads: 3}} {
		if got, err := m.Used(id); err != nil || got != want {
			t.Fatalf("Used(%s) = %+v, %v; want %+v", id, got, err, want)
		}
	}
	if got, err := m.Used("never-found"); !errors.Is(err, run.ErrUnitUnseen) || got.Reads != 3 || !strings.Contains(err.Error(), "unit never-found") {
		t.Fatalf("Used of a unit no read found = %+v, %v; want ErrUnitUnseen after 3 reads, never no CPU", got, err)
	}
}

func TestMeterCountsAFallOfAUnitsCPUAsWork(t *testing.T) {
	// Arrange: a child of the unit exits with 4s of CPU, and is reaped a read
	// later.
	r := &reads{now: time.Unix(1_800_000_000, 0), growth: []map[string]cores.MarkGrowth{
		{"7/a": {CPU: 6, Alive: 1}}, {"7/a": {CPU: -4, Alive: 1}}, {"7/a": {CPU: 4, Alive: 1}},
	}}
	m := &Meter{Read: r.read, Now: func() time.Time { return r.now }, Log: &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now}, Pid: 7}

	// Act
	for range r.growth {
		m.read()
	}
	got, err := m.Used("a")

	// Assert
	if want := (run.UnitUse{CPU: 6, Moved: 14, Seen: 2 * time.Second, Reads: 3}); err != nil || got != want {
		t.Fatalf("Used = %+v, %v; want %+v", got, err, want)
	}
}

func TestMeterCountsOnlyTheTimeAUnitWasSeen(t *testing.T) {
	alive := map[string]cores.MarkGrowth{"7/a": {Alive: 1}}
	tests := []struct {
		name   string
		growth []map[string]cores.MarkGrowth
		errs   []error
		want   time.Duration
	}{
		{name: "found once", growth: []map[string]cores.MarkGrowth{{}, alive}},
		{name: "found by every read", growth: []map[string]cores.MarkGrowth{alive, alive, alive}, want: 2 * time.Second},
		{name: "not in a read between", growth: []map[string]cores.MarkGrowth{alive, alive, {}, alive, alive}, want: 2 * time.Second},
		{name: "only its last CPU taken off", growth: []map[string]cores.MarkGrowth{alive, alive, {"7/a": {CPU: -1}}, alive}, want: time.Second},
		{name: "across a failed read", growth: []map[string]cores.MarkGrowth{alive, nil, alive}, errs: []error{nil, errors.New("EIO"), nil}, want: 2 * time.Second},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a read a second.
			r := &reads{now: time.Unix(1_800_000_000, 0), growth: tc.growth, errs: tc.errs}
			m := &Meter{Read: r.read, Now: func() time.Time { return r.now }, Log: &run.Log{Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, Now: time.Now}, Pid: 7}

			// Act: an hour then passes with no read.
			for range tc.growth {
				m.read()
			}
			r.now = r.now.Add(time.Hour)
			got, err := m.Used("a")

			// Assert
			if err != nil || got.Seen != tc.want {
				t.Fatalf("Used = %+v, %v; want it seen for %s", got, err, tc.want)
			}
		})
	}
}

func TestMeterRefusesToAnswerAfterAFailedReadAndLogsIt(t *testing.T) {
	// Arrange
	r := &reads{now: time.Unix(1_800_000_000, 0),
		growth: []map[string]cores.MarkGrowth{{}, nil},
		errs:   []error{nil, errors.New("proc_info answered EIO")},
	}
	var errOut bytes.Buffer
	m := &Meter{Read: r.read, Now: func() time.Time { return r.now }, Log: &run.Log{Out: &bytes.Buffer{}, Err: &errOut, Now: time.Now}, Pid: 7}

	// Act
	m.read()
	m.read()
	_, err := m.Used("a")

	// Assert
	if err == nil || !strings.Contains(err.Error(), "proc_info answered EIO") {
		t.Fatalf("Used error = %v, want the read's own error", err)
	}
	if want := "cputime: reading the units' CPU for their time limits failed: proc_info answered EIO"; !strings.Contains(errOut.String(), want) {
		t.Fatalf("error log = %q, want %q", errOut.String(), want)
	}
}
