package grantedclock

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// A PROCESS TREE'S STALL, for a host with no stall counter of its own.
//
// macOS keeps no CPU pressure for a group of processes the way a Linux cgroup
// does. What it keeps is per process: the kernel's rusage for a process
// carries ri_runnable_time, the total time its threads sat runnable without a
// CPU. A tree's stall is the sum of that over the root and every descendant,
// which is every process a test binary's waits can depend on: the daemon it
// starts, the shims and fake gits that daemon starts, and the binary itself.
// MEASURED, merge gate 2026-10-20: four scenario goldens failed their
// daemon.addr wait while the daemon sat runnable in package init.
//
// A PROCESS'S COUNTER ONLY EVER ADDS TO THE TREE'S TOTAL: what it accrued
// is counted once, and the total never shrinks, even where the kernel's own
// counter does (read).
//
// THE SUM COUNTS OVERLAP TWICE, which only ever reads as more stall, never
// less: two processes starved at once are both counted, and the clock grants
// a reading whose stall passes its wall time nothing, never less than nothing
// (Span). A real hang -- a tree with nothing runnable -- accrues no stall and
// is reported on time.
//
// WHAT A PROCESS ACCRUED BETWEEN ITS LAST READING AND ITS EXIT IS NOT COUNTED:
// its counter leaves with it. Only a short-lived process (a fake git, a hook)
// loses anything, and at most what it accrued since the reading before, so the
// tree is read on every tick of the open bounds' clock (beat.go) to keep that
// tail short.
//
// A PROCESS'S CHILDREN ARE LISTED ONLY WHEN THEY MAY HAVE CHANGED. The kernel
// reports each fork, and each exit, of a process the tree follows, and a
// process gains a child no other way; so a reading takes those reports, lists
// the children of the processes they name, and otherwise only reads runnable
// times. A listing costs some twenty-five times a runnable time (13us against
// 0.5us, 2026-12-23), and nearly every reading has none to take. A process is
// followed before it is listed, so a fork between the two is reported, and
// one the kernel will not follow is listed at every reading.
type processTree struct {
	root int
	// children answers pid's direct children; a pid that has exited answers
	// none.
	children func(pid int) ([]int, error)
	// usage answers pid's identity and its runnable time, or that it could
	// not be read (usageState).
	usage func(pid int) (u processUsage, state usageState, err error)
	// follow asks the kernel to report pid's forks and its exit from now on,
	// answering false for a process it no longer finds.
	follow func(pid int) (bool, error)
	// reported answers the processes that forked or exited since it was last
	// asked, among those followed.
	reported func() ([]int, error)

	mu sync.Mutex
	// nodes are the processes the last reading found in the tree.
	nodes map[int]*treeNode
	// readings counts the readings, which stamp each node they find.
	readings int
	// total is every runnable time the tree has accrued since its first
	// reading took the counters it found as their origin.
	total time.Duration
}

// treeNode is one process of the tree for its whole life: a pid the kernel
// reuses starts at a different instant, and is another node.
type treeNode struct {
	pid int
	// read is whether its usage has been read, which start and runnable are
	// from; a process this user may not read has none.
	read     bool
	start    uint64
	runnable time.Duration
	// children are as last listed, and listed is false once they may have
	// changed since.
	children []int
	listed   bool
	// followed is whether the kernel reports its forks and its exit.
	followed bool
	// reading is the last reading that found it in the tree.
	reading int
}

// processUsage is one reading of one process's rusage.
type processUsage struct {
	start    uint64
	runnable time.Duration
}

// usageState is what a usage read found.
type usageState int

const (
	// usageRead is a process whose runnable time was read.
	usageRead usageState = iota
	// usageGone is a pid that has exited and been reaped.
	usageGone
	// usageForbidden is a live process this user may not read: one running a
	// setuid binary, as the harness's own `ps` does. Its stall is not
	// counted, which only ever reads as less stall; it is a diagnostic the
	// harness runs, never a process a bounded wait depends on. Its children
	// are still walked.
	usageForbidden
)

// read answers the tree's cumulative stall: every process's runnable time
// accrued since the tree was first read, the root's and its descendants'.
func (t *processTree) read() (time.Duration, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	pids, err := t.reported()
	if err != nil {
		return 0, fmt.Errorf("take the tree's forks and exits: %w", err)
	}
	for _, pid := range pids {
		if n := t.nodes[pid]; n != nil {
			n.listed = false
		}
	}
	// THE FIRST READING IS THE ORIGIN, so nothing a process accrued before it
	// is counted.
	first := t.nodes == nil
	if first {
		t.nodes = map[int]*treeNode{}
	}
	t.readings++
	if err := t.walk(first); err != nil {
		return 0, err
	}
	for pid, n := range t.nodes {
		if n.reading != t.readings {
			delete(t.nodes, pid)
		}
	}
	return t.total, nil
}

// walk reads the runnable time of the root and every live descendant into the
// total, or into the origin alone when this is the FIRST reading.
func (t *processTree) walk(first bool) error {
	type visit struct {
		pid    int
		parent *treeNode
	}
	queue := []visit{{pid: t.root}}
	for len(queue) > 0 {
		pid, parent := queue[0].pid, queue[0].parent
		queue = queue[1:]
		u, state, err := t.usage(pid)
		if err != nil {
			return fmt.Errorf("read process %d's runnable time: %w", pid, err)
		}
		if parent == nil && state != usageRead {
			return fmt.Errorf("the tree's root, process %d, could not be read", pid)
		}
		if state == usageGone {
			// The listing that held it is out of date.
			parent.listed = false
			continue
		}
		n := t.nodes[pid]
		if n != nil && n.read && state == usageRead && n.start != u.start {
			// THE KERNEL REUSED THE PID. The process it names now is in the
			// tree only if the parent started it too, which the listing that
			// held the last one does not say.
			delete(t.nodes, pid)
			n = nil
			if parent != nil {
				kids, err := t.list(parent)
				if err != nil {
					return err
				}
				if !slices.Contains(kids, pid) {
					continue
				}
			}
		}
		if n == nil {
			n = &treeNode{pid: pid}
			t.nodes[pid] = n
		}
		n.reading = t.readings
		if state == usageRead {
			t.accrue(n, u, first)
		}
		n.read = state == usageRead
		if err := t.relist(n); err != nil {
			return err
		}
		for _, kid := range n.children {
			queue = append(queue, visit{pid: kid, parent: n})
		}
	}
	return nil
}

// accrue adds what N has accrued to the total, and takes U as its last
// reading.
func (t *processTree) accrue(n *treeNode, u processUsage, first bool) {
	switch {
	case first:
	case !n.read:
		// A process born since the last reading accrued all of its runnable
		// time inside the interval.
		t.total += u.runnable
	case u.runnable > n.runnable:
		t.total += u.runnable - n.runnable
	default:
		// A PROCESS'S RUNNABLE TIME CAN SHRINK. MEASURED, full integration
		// run 2026-10-20: a daemon read 1.0841s then 1.0784s, another
		// 2.16068s then 2.16067s -- the kernel's total for a task drops
		// part of a thread's share when the thread ends. Only growth is
		// stall, so the shrink counts nothing and the lower reading is
		// the next origin.
	}
	n.start, n.runnable = u.start, u.runnable
}

// relist lists N's children when they may have changed since they last were,
// following N first when the kernel does not yet report its forks.
func (t *processTree) relist(n *treeNode) error {
	if !n.followed {
		n.listed = false
		var err error
		if n.followed, err = t.follow(n.pid); err != nil {
			return fmt.Errorf("follow process %d's forks: %w", n.pid, err)
		}
	}
	if n.listed {
		return nil
	}
	_, err := t.list(n)
	return err
}

// list answers N's children as the kernel holds them now.
func (t *processTree) list(n *treeNode) ([]int, error) {
	kids, err := t.children(n.pid)
	if err != nil {
		return nil, fmt.Errorf("list process %d's children: %w", n.pid, err)
	}
	n.children, n.listed = kids, true
	return kids, nil
}
