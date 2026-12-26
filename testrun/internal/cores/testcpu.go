package cores

import (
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
//   - a process seen before and gone now was counted already, and its parent's
//     children's CPU grows by its whole use whenever the parent reaps it. That
//     may be this read or a later one: a process leaves the scan when it
//     begins to exit, and a large one tears its memory down for longer than a
//     read. So what it was counted for is OWED by its nearest ancestor still
//     alive, and the growth of that ancestor's children's CPU pays the debt
//     before any of it is added;
//   - a process with no marked ancestor alive (a unit's own leader, which the
//     runner reaps) keeps what it was counted for, and loses only its use
//     since the last read.
//
// A debt is a sum, never matched to the child that left it, so the order in
// which a parent reaps its children does not matter: every read's growth is
// zero or more, and once a parent has reaped its children the count is exact.
// While one still exits, a sibling no read saw may pay its debt, which
// understates the count until the exiting one is reaped.
//
// It rests on two properties of the scan: a parent's CPU is read before its
// child's, so no scan holds a child beside a parent that already reaped it,
// and a marked process is in every scan from its first until it exits.
//
// Accepted, because the kernel says nothing of either:
//   - a process whose parent died without waiting for it is reaped by launchd,
//     so the debt it leaves an older ancestor is paid by that ancestor's next
//     children instead, and the count is short by it;
//   - a process reaped by an UNMARKED one (started with a cleared environment)
//     leaves no debt, so a marked ancestor that reaps the unmarked one in turn
//     counts it a second time.
//
// The very first read only takes the baseline.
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
	// seen is what the last scan held, and byPid its processes by pid.
	seen  map[procKey]seenProc
	byPid map[int]procKey
	// owed is, by process the last scan held, the CPU seconds already counted
	// of its gone descendants that its children's CPU has not yet grown by.
	owed map[procKey]float64
	// counted is, by unit tag (proctable.Usage.Tag), the CPU seconds the reads
	// counted of each unit nobody has stated ended (Unseen). A tag whose end
	// nobody ever states stays: forgetting one early would count it twice.
	counted map[string]float64
}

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
	// own is the CPU seconds it used itself, children what its reaped children
	// did.
	own, children float64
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
// counts them: a process's use stays under its own mark, and a parent that
// reaps it adds only what no read saw of it. The first read only takes the
// baseline and answers nothing.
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
	// Alive is how many processes carrying the mark this read saw. A mark this
	// read saw none of is not answered at all.
	Alive int
	// Programs is CPU by the program that used it (proctable.Usage.Program),
	// summing to CPU, none below zero. What reads saw of a process is counted
	// under its own program, and stays there when it exits. What no read saw
	// (all of a process that lived and was reaped between two reads, and the
	// last of one seen before) is counted under the program of the living
	// ancestor whose children's CPU the kernel folded it into.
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
	tags := make(map[procKey]string, len(procs))
	for _, p := range procs {
		k := procKey{pid: p.Pid, start: p.Start.UnixNano()}
		now[k] = seenProc{ppid: p.Ppid, mark: p.Mark, program: p.Program, own: p.Own, children: p.Children}
		byPid[p.Pid] = k
		tags[k] = p.Tag
	}
	owed := a.stillOwed(now)
	growth := map[string]MarkGrowth{}
	for k, p := range now {
		prev, known := a.seen[k]
		if !known && !a.primed {
			// The baseline: used before this governor read anything, so it is
			// none of what a later read missed.
			a.count(tags[k], p.own+p.children)
			continue
		}
		reaped := p.children - prev.children
		paid := min(owed[k], reaped)
		if owed[k] -= paid; owed[k] <= 0 {
			delete(owed, k)
		}
		g := growth[p.mark]
		if g.Programs == nil {
			g.Programs = map[string]float64{}
		}
		if !known {
			g.Started++
		}
		g.Alive++
		cpu := (p.own - prev.own) + (reaped - paid)
		a.count(tags[k], cpu)
		g.CPU += cpu
		g.Programs[p.program] += cpu
		growth[p.mark] = g
	}
	a.seen, a.byPid, a.owed, a.primed = now, byPid, owed, true
	return growth, nil
}

// count adds cpu to what the reads counted of the unit tagged tag.
func (a *TestsCPU) count(tag string, cpu float64) {
	if tag == "" {
		return
	}
	if a.counted == nil {
		a.counted = map[string]float64{}
	}
	a.counted[tag] += cpu
}

// Unseen answers the CPU seconds the units of ended used that no read counted,
// up to the last read, and forgets those units. It never counts what a read did:
// where the kernel lost some of a unit's use, or the reads counted a descendant
// nobody reaped, it answers less than was missed, and never below zero.
func (a *TestsCPU) Unseen(ended []EndedUnit) float64 {
	total := 0.0
	for _, u := range ended {
		total += max(0, u.CPU-a.counted[u.Tag])
		delete(a.counted, u.Tag)
	}
	return total
}

// stillOwed answers what each process of NOW owes: what it owed at the last
// read, and all that was counted of every descendant gone since, what those
// owed included.
func (a *TestsCPU) stillOwed(now map[procKey]seenProc) map[procKey]float64 {
	owed := map[procKey]float64{}
	for k, last := range a.seen {
		if _, alive := now[k]; alive {
			if a.owed[k] > 0 {
				owed[k] += a.owed[k]
			}
			continue
		}
		if heir, ok := a.livingAncestor(last, now); ok {
			owed[heir] += last.own + last.children + a.owed[k]
		}
	}
	return owed
}

// livingAncestor is the nearest ancestor of GONE that NOW holds, by the
// parents of the last scan; none when an ancestor on the way was not marked.
func (a *TestsCPU) livingAncestor(gone seenProc, now map[procKey]seenProc) (procKey, bool) {
	// The last scan held at most len(a.seen) generations.
	for range a.seen {
		parent, marked := a.byPid[gone.ppid]
		if !marked {
			return procKey{}, false
		}
		if _, alive := now[parent]; alive {
			return parent, true
		}
		gone = a.seen[parent]
	}
	return procKey{}, false
}
