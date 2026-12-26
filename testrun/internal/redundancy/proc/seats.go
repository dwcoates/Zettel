package proc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"zettel/testrun/internal/cores"
	"zettel/testrun/internal/sched"
)

// A MEASUREMENT'S PROCESSES HOLD THE HOST'S CORES, as a test run's units
// do (cores.Host): each waits for its cores before it starts and gives them
// back as it ends, so a measurement and the test runs beside it together keep
// to what the tests may use, and a merge gate, which outranks it, waits for
// one process to end and no longer. Each carries a unit's two marks, by which
// the CPU governor counts it as the tests' own.
//
// EACH IS CHARGED WHAT ITS KIND USES. While the governor is off, the cores a
// process holds are gone from the budget every run shares, whether it uses them
// or not: charged their procs, 2 for most, the processes of the measurements
// that ran on 2026-12-26 held most of the budget idle (vitest ones used about 2s
// of CPU in 35 to 100s), and a merge gate took 287s where 131s was planned. So one
// holds the CPU over the wall time of the ones of its kind that have ended.

// WideProcs is the most cores one of its processes may use, a build's: what
// the seats of the widest unit stand for (cores.FirstUnitSeats). A wider
// taker would hold every other one back while it gathered its seats.
const WideProcs = cores.FirstUnitSeats * int(cores.DefaultCoresPerSlot)

// chargedByUse is how many processes of a kind must have ended before the next
// is charged what they used: one or two may have run a test that mostly sleeps.
const chargedByUse = 3

// kind is what processes are averaged by: a build is wide, a test's process is
// not, and Stryker's one run of hours is no traced vitest run, though npx
// starts both.
type kind struct {
	// name is the program's, and verb what it was told to do ("build", for go),
	// empty for a program told so by flags alone.
	name, verb string
	procs      int
}

// kindOf is the kind of cmd, which may use procs cores.
func kindOf(cmd Cmd, procs int) kind {
	k := kind{name: filepath.Base(cmd.Path), procs: procs}
	if len(cmd.Args) > 0 && !strings.HasPrefix(cmd.Args[0], "-") {
		k.verb = cmd.Args[0]
	}
	return k
}

// used is what processes that ended used.
type used struct {
	ended     int
	cpu, wall time.Duration
}

// cores is the cores they used on average, each counted for as long as it ran.
func (u used) cores() float64 { return u.cpu.Seconds() / u.wall.Seconds() }

// Seats hands a measurement's processes their core seats.
type Seats struct {
	// Hold is cores.Host.Hold.
	Hold func(id string, width int, cores float64) (release func() error, err error)
	// Pid is the measurement's process, which names its processes' tags.
	Pid int
	Log Logger
	Now func() time.Time

	mu     sync.Mutex
	asked  int
	waited time.Duration
	// uses is what the processes that ended used, by their kind, and charged
	// the core-seconds they were charged meanwhile, all kinds together.
	uses    map[kind]used
	charged float64
}

// charge is the cores the next process of k holds: what those of its kind that
// have ended used, within its procs and the least the budget charges, or its
// procs while too few have. It is set as the process asks, so one that waited
// keeps it whatever ended meanwhile. s.mu is held.
func (s *Seats) charge(k kind) float64 {
	u := s.uses[k]
	if u.ended < chargedByUse {
		return float64(k.procs)
	}
	return min(max(u.cores(), sched.MinCores), float64(k.procs))
}

// count keeps what a process of k that ended with res used, charged cores. One
// ended at its time limit counts too, though at less than it used when children
// of it still ran: their CPU goes uncounted with the kill.
func (s *Seats) count(k kind, res Result, cores float64) {
	if res.Wall <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uses == nil {
		s.uses = map[kind]used{}
	}
	u := s.uses[k]
	s.uses[k] = used{ended: u.ended + 1, cpu: u.cpu + res.CPU, wall: u.wall + res.Wall}
	s.charged += cores * res.Wall.Seconds()
}

// taken is a process's hold on its seats: what marks it as their holder, the
// cores it is charged, and what gives them back.
type taken struct {
	env     []string
	cores   float64
	release func() error
}

// take waits for the seats of a process of k. Its width, by which it asks core
// seats while the governor is on, is its procs', whatever its kind used. A
// cancelled ctx ends the wait; seats that come after it go straight back.
func (s *Seats) take(ctx context.Context, k kind) (taken, error) {
	if k.procs > WideProcs {
		return taken{}, fmt.Errorf("proc: %s would use %d cores; one process of a measurement may use at most %d", k.name, k.procs, WideProcs)
	}
	s.mu.Lock()
	s.asked++
	id := fmt.Sprintf("redundancy:%s#%d", k.name, s.asked)
	charge := s.charge(k)
	s.mu.Unlock()
	width := int(math.Ceil(float64(k.procs) / cores.DefaultCoresPerSlot))
	type answer struct {
		release func() error
		err     error
	}
	asked, answers := s.Now(), make(chan answer, 1)
	go func() {
		release, err := s.Hold(id, width, charge)
		answers <- answer{release, err}
	}()
	select {
	case a := <-answers:
		s.mu.Lock()
		s.waited += s.Now().Sub(asked)
		s.mu.Unlock()
		if a.err != nil {
			return taken{}, fmt.Errorf("proc: %w", a.err)
		}
		return taken{env: []string{cores.NestedEnv + "=" + strconv.Itoa(s.Pid), cores.UnitEnvEntry(s.Pid, id)}, cores: charge, release: a.release}, nil
	case <-ctx.Done():
		go func() {
			if a := <-answers; a.err == nil {
				if err := a.release(); err != nil {
					s.Log.Errorf("redundancy: give back the core seats of %s, which never started: %v", id, err)
				}
			}
		}()
		return taken{}, fmt.Errorf("proc: %s waited for core seats: %w", k.name, context.Cause(ctx))
	}
}

// Say logs how long the measurement's processes waited for their seats, and the
// cores those that ended used on average against what the core budget charges
// for them, which nothing holds them to while the governor is on.
func (s *Seats) Say() {
	s.mu.Lock()
	defer s.mu.Unlock()
	var all used
	for _, u := range s.uses {
		all.ended, all.cpu, all.wall = all.ended+u.ended, all.cpu+u.cpu, all.wall+u.wall
	}
	said := "no use of them is known"
	if all.ended > 0 {
		said = fmt.Sprintf("the %d that ended used %.2f cores each on average, for which the core budget charges %.2f", all.ended, all.cores(), s.charged/all.wall.Seconds())
	}
	s.Log.Infof("redundancy: %d processes held core seats, having waited %s for them between them; %s", s.asked, s.waited.Round(time.Second), said)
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

// seated runs cmd, which may use procs cores, by exec while it holds its seats,
// and keeps what it used; a nil Seats holds none, as a test's measurement does.
func (s *Seats) seated(ctx context.Context, exec Exec, cmd Cmd, procs int) (res Result, err error) {
	if s == nil {
		return exec(ctx, cmd)
	}
	k := kindOf(cmd, procs)
	held, err := s.take(ctx, k)
	if err != nil {
		return Result{}, err
	}
	defer func() {
		if relErr := held.release(); relErr != nil {
			err = errors.Join(err, fmt.Errorf("proc: give back the core seats of %s: %w", cmd.Path, relErr))
		}
	}()
	cmd.Env = append(held.env, cmd.Env...)
	res, err = exec(ctx, cmd)
	// One that could not be run to its end has no CPU to its wall time.
	if err == nil {
		s.count(k, res, held.cores)
	}
	return res, err
}
