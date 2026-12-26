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
// holds the CPU over the wall time of the ones of its kind that have ended, and one
// that serves run after run what its kind used while it held cores.

// WideProcs is the most cores one of its processes may use, a build's: what
// the seats of the widest unit stand for (cores.FirstUnitSeats). A wider
// taker would hold every other one back while it gathered its seats.
const WideProcs = cores.FirstUnitSeats * int(cores.DefaultCoresPerSlot)

// chargedByUse is how many holds of a kind must have ended before the next
// is charged what they used: one or two may have run a test that mostly sleeps.
const chargedByUse = 3

// kind is what processes are averaged by: a build is wide, a test's process is
// not, and a vitest worker is no process of the oracle its verdicts are held to,
// though both are node.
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

// used is what the holds that ended used: one of a process's, or each of those of
// one that serves run after run (Holder).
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
	// uses is what the holds that ended used, by their kind, and charged the
	// core-seconds they were charged meanwhile, all kinds together.
	uses    map[kind]used
	charged float64
}

// charge is the cores the next hold of k takes: what those of its kind that have
// ended used, within its procs and the least the budget charges, or its procs
// while too few have. It is set as the process asks, so one that waited keeps it
// whatever ended meanwhile. s.mu is held.
func (s *Seats) charge(k kind) float64 {
	u := s.uses[k]
	if u.ended < chargedByUse {
		return float64(k.procs)
	}
	return min(max(u.cores(), sched.MinCores), float64(k.procs))
}

// count keeps what a process of k used in one hold, charged cores. One ended at
// its time limit counts too, though at less than it used when children of it still
// ran: their CPU goes uncounted with the kill.
func (s *Seats) count(k kind, cpu, wall time.Duration, cores float64) {
	if wall <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.uses == nil {
		s.uses = map[kind]used{}
	}
	u := s.uses[k]
	s.uses[k] = used{ended: u.ended + 1, cpu: u.cpu + cpu, wall: u.wall + wall}
	s.charged += cores * wall.Seconds()
}

// Holder is one process of the measurement, or one yet to start: Env marks it
// and what it starts as the holder of the seats Hold takes.
//
// A process that serves one run after another holds them only while it serves:
// one that kept them for its whole life would keep a merge gate waiting for
// all of it.
type Holder struct {
	s        *Seats
	id, path string
	kind     kind
	// width is its seats, by which it asks for them while the governor is on:
	// its procs', whatever its kind used.
	width int
}

// Holder is a new process of procs cores that runs path; of nil Seats it holds
// none.
func (s *Seats) Holder(path string, procs int) (*Holder, error) {
	return s.holder(Cmd{Path: path}, procs)
}

// holder is Holder of a process known by its whole command.
func (s *Seats) holder(cmd Cmd, procs int) (*Holder, error) {
	if s == nil {
		return nil, nil
	}
	k := kindOf(cmd, procs)
	if procs > WideProcs {
		return nil, fmt.Errorf("proc: %s would use %d cores; one process of a measurement may use at most %d", k.name, procs, WideProcs)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	return &Holder{s: s, id: fmt.Sprintf("redundancy:%s#%d", k.name, s.asked), path: cmd.Path, kind: k, width: int(math.Ceil(float64(procs) / cores.DefaultCoresPerSlot))}, nil
}

// Env is what the process starts with.
func (h *Holder) Env() []string {
	if h == nil {
		return nil
	}
	return []string{cores.NestedEnv + "=" + strconv.Itoa(h.s.Pid), cores.UnitEnvEntry(h.s.Pid, h.id)}
}

// Hold waits for the process's seats, answering what gives them back, told the
// CPU the process used for them and the wall time it held them, both zero where
// that is not known. It holds them once at a time. A cancelled ctx ends the wait;
// seats that come after it go straight back.
func (h *Holder) Hold(ctx context.Context) (release func(cpu, wall time.Duration) error, err error) {
	if h == nil {
		return func(_, _ time.Duration) error { return nil }, nil
	}
	s := h.s
	s.mu.Lock()
	charge := s.charge(h.kind)
	s.mu.Unlock()
	type answer struct {
		release func() error
		err     error
	}
	asked, answers := s.Now(), make(chan answer, 1)
	go func() {
		release, err := s.Hold(h.id, h.width, charge)
		answers <- answer{release, err}
	}()
	select {
	case a := <-answers:
		s.mu.Lock()
		s.waited += s.Now().Sub(asked)
		s.mu.Unlock()
		if a.err != nil {
			return nil, fmt.Errorf("proc: %w", a.err)
		}
		return func(cpu, wall time.Duration) error {
			s.count(h.kind, cpu, wall, charge)
			if err := a.release(); err != nil {
				return fmt.Errorf("proc: give back the core seats of %s: %w", h.path, err)
			}
			return nil
		}, nil
	case <-ctx.Done():
		go func() {
			if a := <-answers; a.err == nil {
				if err := a.release(); err != nil {
					s.Log.Errorf("redundancy: give back the core seats of %s, which waited for them no longer: %v", h.id, err)
				}
			}
		}()
		return nil, fmt.Errorf("proc: %s waited for core seats: %w", h.kind.name, context.Cause(ctx))
	}
}

// Say logs how long the measurement's processes waited for their seats, and the
// cores the holds that ended used on average against what the core budget charges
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
		said = fmt.Sprintf("the %d holds that ended used %.2f cores each on average, for which the core budget charges %.2f", all.ended, all.cores(), s.charged/all.wall.Seconds())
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
	h, err := s.holder(cmd, procs)
	if err != nil {
		return Result{}, err
	}
	release, err := h.Hold(ctx)
	if err != nil {
		return Result{}, err
	}
	var cpu, wall time.Duration
	defer func() { err = errors.Join(err, release(cpu, wall)) }()
	cmd.Env = append(h.Env(), cmd.Env...)
	res, err = exec(ctx, cmd)
	// One that could not be run to its end has no CPU to its wall time.
	if err == nil {
		cpu, wall = res.CPU, res.Wall
	}
	return res, err
}
