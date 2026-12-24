package cores

import (
	"cmp"
	"slices"

	"zettel/testrun/internal/proctable"
)

// THE TESTS' OWN CPU (owner ruling, 2026-11-13: the cap is the tests' share,
// so the rest of the host's load must not eat it). Every process a test
// run's unit starts carries the run's mark (NestedEnv) in the environment it
// inherits, whatever group or session it moves to; TestsCPU sums the CPU of
// every marked process on the host, every run's alike (proctable.Marked).
//
// IT COUNTS EVERY CPU SECOND ONCE, ACROSS PROCESS CHURN. A scan sees only the
// processes alive at it, and a test run's processes are mostly short (a
// go build's compile and link steps live well under a second), so the sum of
// the live processes' use would miss most of them and fall whenever one
// exits. Instead each read adds what every live marked process used since the
// last read, its own CPU and its reaped children's, which the kernel adds to
// a parent when it waits for a child:
//
//   - a process new since the last read adds all it has used, its reaped
//     children's included, so a child that lived and was reaped entirely
//     between two reads is counted in its parent;
//   - a process seen before and gone now was reaped once its marked parent's
//     children's CPU grew by its use, which the kernel folds in at the wait:
//     what the gone process had already been counted for is then taken off
//     again, so its parent counts it once;
//   - a process gone from the scan whose living parent's children did not grow
//     by it is still exiting (a large one tears its memory down for longer
//     than a read, and answers no environment while it does), so what it was
//     counted for stands until a later read sees it reaped;
//   - a process whose parent is not marked (a unit's own leader, which the
//     runner reaps) or is gone loses only its use since the last read.
//
// The very first read only takes the baseline. No read falls by more than
// reapSlack a gone process.
//
// Taking a gone process off before its parent held it lost it whenever the
// unit ended before the next read: the merge package's test binary, its only
// program, read as minus 152 CPU-seconds of its wrapper and 255 no read saw
// over a day's gates (2026-12-24).
type TestsCPU struct {
	// Scan answers every marked process alive now (proctable.Marked.Scan).
	Scan func() ([]proctable.Usage, error)

	primed bool
	total  float64
	seen   map[procKey]seenProc
	// exiting are the processes a scan no longer holds whose living parent
	// has not reaped them, as they were last counted.
	exiting map[procKey]seenProc
}

// reapSlack is how far below a process's last counted use, in CPU seconds, its
// parent's children may have grown and still have reaped it: the kernel keeps
// the two in different units.
const reapSlack = 0.001

// procKey is one process: its pid and its start, which tell it from a later
// process given the same pid.
type procKey struct {
	pid   int
	start int64
}

// seenProc is what the last read counted of a process.
type seenProc struct {
	ppid    int
	mark    string
	program string
	total   float64
	// children is the part of total its reaped children used.
	children float64
}

// Read answers the CPU seconds every marked process has used since the first
// read.
func (a *TestsCPU) Read() (float64, error) {
	growth, err := a.ReadByMark()
	if err != nil {
		return 0, err
	}
	for _, g := range growth {
		a.total += g
	}
	return a.total, nil
}

// ReadByMark answers the CPU seconds the marked processes used since the last
// read, by each process's mark value (proctable.Usage.Mark), counted as Read
// counts them: a reaped process's use is taken off its own mark when its
// living marked parent now holds it. The first read only takes the baseline
// and answers nothing.
func (a *TestsCPU) ReadByMark() (map[string]float64, error) {
	growth, err := a.ReadGrowthByMark()
	if err != nil {
		return nil, err
	}
	cpu := make(map[string]float64, len(growth))
	for mark, g := range growth {
		cpu[mark] = g.CPU
	}
	return cpu, nil
}

// MarkGrowth is what one mark's processes did since the last read.
type MarkGrowth struct {
	// CPU is the CPU seconds they used, counted as ReadByMark counts it.
	CPU float64
	// Started is how many processes carrying the mark this read saw that the
	// last did not. A process that started and was reaped between two reads
	// is never seen, so it is not counted here (its CPU still is, through its
	// parent).
	Started int
	// Programs is CPU by the program that used it (proctable.Usage.Program),
	// summing to CPU. A process is counted under its own program while a
	// read sees it. What a read never saw of a process (all of one that
	// lived and was reaped between two reads, and the last of one reaped
	// since the last read) is counted under the program of the living parent
	// that reaped it, whose children's CPU the kernel folded it into, less
	// the part earlier reads already counted under the process's own program.
	Programs map[string]float64
}

// ReadGrowthByMark is ReadByMark with each mark's started processes beside
// its CPU. The first read only takes the baseline and answers nothing.
func (a *TestsCPU) ReadGrowthByMark() (map[string]MarkGrowth, error) {
	procs, err := a.Scan()
	if err != nil {
		return nil, err
	}
	now := make(map[procKey]seenProc, len(procs))
	byPid := make(map[int]procKey, len(procs))
	// reaped is how much each process's children grew since the last read, less
	// the gone processes already taken off it.
	reaped := make(map[procKey]float64, len(procs))
	growth := map[string]MarkGrowth{}
	add := func(mark, program string, cpu float64, started int) {
		g := growth[mark]
		g.CPU += cpu
		g.Started += started
		if g.Programs == nil {
			g.Programs = map[string]float64{}
		}
		g.Programs[program] += cpu
		growth[mark] = g
	}
	for _, p := range procs {
		k := procKey{pid: p.Pid, start: p.Start.UnixNano()}
		total := p.Own + p.Children
		prev, ok := a.seen[k]
		if !ok {
			// One scan missed it: it goes on from what it was counted for.
			prev, ok = a.exiting[k]
		}
		if ok {
			add(p.Mark, p.Program, total-prev.total, 0)
			reaped[k] = p.Children - prev.children
		} else if a.primed {
			add(p.Mark, p.Program, total, 1)
			reaped[k] = p.Children
		}
		now[k] = seenProc{ppid: p.Ppid, mark: p.Mark, program: p.Program, total: total, children: p.Children}
		byPid[p.Pid] = k
	}
	exiting := map[procKey]seenProc{}
	for _, k := range a.goneSince(now) {
		gone, wasExiting := a.exiting[k]
		if !wasExiting {
			gone = a.seen[k]
		}
		parent, parentAlive := byPid[gone.ppid]
		switch {
		case !parentAlive:
		case gone.total > reaped[parent]+reapSlack:
			exiting[k] = gone
		default:
			add(gone.mark, now[parent].program, -gone.total, 0)
			reaped[parent] -= gone.total
		}
	}
	a.seen, a.exiting, a.primed = now, exiting, true
	return growth, nil
}

// goneSince answers every process counted before that NOW does not hold and no
// read has seen reaped, the oldest first.
func (a *TestsCPU) goneSince(now map[procKey]seenProc) []procKey {
	var gone []procKey
	for _, from := range []map[procKey]seenProc{a.exiting, a.seen} {
		for k := range from {
			if _, alive := now[k]; !alive {
				gone = append(gone, k)
			}
		}
	}
	slices.SortFunc(gone, func(x, y procKey) int {
		return cmp.Or(cmp.Compare(x.start, y.start), cmp.Compare(x.pid, y.pid))
	})
	return gone
}
