package proc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"zettel/testrun/internal/cores"
)

// A MEASUREMENT'S PROCESSES HOLD THE HOST'S CORE SEATS, as a test run's units
// do (cores.Host): each waits for its seats before it starts and gives them
// back as it ends, so a measurement and the test runs beside it together keep
// to what the tests may use, and a merge gate, which outranks it, waits for
// one process to end and no longer. Each carries a unit's two marks, by which
// the CPU governor counts it as the tests' own.

// WideProcs is the most cores one of its processes may use, a build's: what
// the seats of the widest unit stand for (cores.FirstUnitSeats). A wider
// taker would hold every other one back while it gathered its seats.
const WideProcs = cores.FirstUnitSeats * int(cores.DefaultCoresPerSlot)

// Seats hands a measurement's processes their core seats.
type Seats struct {
	// Hold is cores.Host.Hold.
	Hold func(id string, width int, cores float64) (release func() error, err error)
	// Pid is the measurement's process, which names its processes' tags.
	Pid int
	Log Logger
	Now func() time.Time

	mu     sync.Mutex
	taken  int
	waited time.Duration
}

// take waits for the seats of a process of procs cores, answering what marks
// it as their holder and what gives them back. A cancelled ctx ends the wait;
// seats that come after it go straight back.
func (s *Seats) take(ctx context.Context, name string, procs int) (env []string, release func() error, err error) {
	if procs > WideProcs {
		return nil, nil, fmt.Errorf("proc: %s would use %d cores; one process of a measurement may use at most %d", name, procs, WideProcs)
	}
	s.mu.Lock()
	s.taken++
	id := fmt.Sprintf("redundancy:%s#%d", name, s.taken)
	s.mu.Unlock()
	width := int(math.Ceil(float64(procs) / cores.DefaultCoresPerSlot))
	type answer struct {
		release func() error
		err     error
	}
	asked, answers := s.Now(), make(chan answer, 1)
	go func() {
		release, err := s.Hold(id, width, cores.ExpectedCores(width, 0, false))
		answers <- answer{release, err}
	}()
	select {
	case a := <-answers:
		s.mu.Lock()
		s.waited += s.Now().Sub(asked)
		s.mu.Unlock()
		if a.err != nil {
			return nil, nil, fmt.Errorf("proc: %w", a.err)
		}
		return []string{cores.NestedEnv + "=" + strconv.Itoa(s.Pid), cores.UnitEnvEntry(s.Pid, id)}, a.release, nil
	case <-ctx.Done():
		go func() {
			if a := <-answers; a.err == nil {
				if err := a.release(); err != nil {
					s.Log.Errorf("redundancy: give back the core seats of %s, which never started: %v", id, err)
				}
			}
		}()
		return nil, nil, fmt.Errorf("proc: %s waited for core seats: %w", name, context.Cause(ctx))
	}
}

// Say logs how long the measurement's processes waited for their seats.
func (s *Seats) Say() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Log.Infof("redundancy: %d processes held core seats, having waited %s for them between them", s.taken, s.waited.Round(time.Second))
}

// SparseLog passes on every error, and an information line only where none
// came in the last Every: a measurement starts thousands of processes, and
// each that waits for its seats would say so.
type SparseLog struct {
	Log   Logger
	Every time.Duration
	Now   func() time.Time

	mu   sync.Mutex
	last time.Time
}

// Infof is Log's, at most once in Every.
func (l *SparseLog) Infof(format string, args ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.Now()
	if !l.last.IsZero() && now.Sub(l.last) < l.Every {
		return
	}
	l.last = now
	l.Log.Infof(format, args...)
}

// Errorf is Log's.
func (l *SparseLog) Errorf(format string, args ...any) { l.Log.Errorf(format, args...) }

// seated runs cmd by exec holding the seats of its procs cores; a nil Seats
// holds none, as a test's measurement does.
func (s *Seats) seated(ctx context.Context, exec Exec, cmd Cmd, procs int) (res Result, err error) {
	if s == nil {
		return exec(ctx, cmd)
	}
	env, release, err := s.take(ctx, filepath.Base(cmd.Path), procs)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if relErr := release(); relErr != nil {
			err = errors.Join(err, fmt.Errorf("proc: give back the core seats of %s: %w", cmd.Path, relErr))
		}
	}()
	cmd.Env = append(env, cmd.Env...)
	return exec(ctx, cmd)
}
