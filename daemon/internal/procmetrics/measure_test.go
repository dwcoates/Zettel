package procmetrics

import (
	"context"
	"errors"
	"testing"
)

// treeReader is a chain and a branch under pid 1: 1 runs 2 and 3, and 2 runs
// 4. Each has used its pid's seconds.
func treeReader() *fakeReader {
	f := &fakeReader{ids: map[int]Identity{}, usage: map[int]Usage{}, usageErr: map[int]error{}, onUsage: map[int]func(*fakeReader){}}
	for pid, parent := range map[int]int{1: 0, 2: 1, 3: 1, 4: 2} {
		f.ids[pid] = Identity{PID: pid, PPID: parent, StartUnixMicros: int64(pid)}
		f.usage[pid] = Usage{CPUSeconds: float64(pid)}
	}
	return f
}

// measureTree measures every process of f, listed as it stands now.
func measureTree(f *fakeReader) measurement {
	ids, groups := map[int]Identity{}, map[int]Group{}
	for pid, id := range f.ids {
		ids[pid] = id
		groups[pid] = Group{Process: ProcessDaemonTools}
	}
	return measure(context.Background(), f, ids, groups, nil, nil)
}

// reap is parent reaping pid: pid leaves, and its CPU is in parent's time.
func reap(f *fakeReader, parent, pid int) {
	p, c := f.usage[parent], f.usage[pid]
	p.ChildCPUSeconds += c.CPUSeconds + c.ChildCPUSeconds
	f.usage[parent] = p
	delete(f.ids, pid)
	delete(f.usage, pid)
}

// total is all the CPU the measured processes account for, their reaped
// children's included.
func (m measurement) total() float64 {
	sum := 0.0
	for _, s := range m.live {
		sum += s.lifetime()
	}
	return sum
}

func TestMeasureCountsAProcessReapedDuringTheReadsOnce(t *testing.T) {
	tests := []struct {
		name string
		// at runs as each pid's usage is read.
		at   map[int]func(f *fakeReader)
		gone []int
	}{
		{name: "nothing is reaped"},
		{name: "a child, before its own read", at: map[int]func(*fakeReader){3: func(f *fakeReader) { reap(f, 1, 3) }}, gone: []int{3}},
		{
			name: "a child, and its sibling once read",
			at: map[int]func(*fakeReader){3: func(f *fakeReader) {
				reap(f, 1, 3)
				reap(f, 2, 4)
				reap(f, 1, 2)
			}},
			gone: []int{2, 3, 4},
		},
		{
			name: "a grandchild, and its parent while read again",
			at: map[int]func(*fakeReader){4: func(f *fakeReader) {
				reap(f, 2, 4)
				reap(f, 1, 2)
			}},
			gone: []int{2, 4},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := treeReader()
			for pid, reaps := range tt.at {
				f.onUsage[pid] = func(f *fakeReader) {
					delete(f.onUsage, pid)
					reaps(f)
				}
			}

			// Act
			m := measureTree(f)

			// Assert: 1+2+3+4 seconds, wherever each now stands.
			if got := m.total(); got != 10 {
				t.Fatalf("measured %v s, want 10: %+v", got, m.live)
			}
			if len(m.gone) != len(tt.gone) || len(m.live) != 4-len(tt.gone) || m.err != nil {
				t.Fatalf("live %v, gone %v, err %v; want %v gone", m.live, m.gone, m.err, tt.gone)
			}
			for _, pid := range tt.gone {
				if !m.gone[pid] {
					t.Fatalf("gone = %v, want %v", m.gone, tt.gone)
				}
			}
		})
	}
}

func TestMeasureKeepsAChildThatOutlivesItsParent(t *testing.T) {
	// Arrange: 2 is reaped at its own read, and 4 lives on.
	f := treeReader()
	f.onUsage[2] = func(f *fakeReader) { reap(f, 1, 2) }

	// Act
	m := measureTree(f)

	// Assert
	if _, live := m.live[4]; !live || !m.gone[2] || m.gone[4] {
		t.Fatalf("live %v, gone %v; want 4 measured and only 2 gone", m.live, m.gone)
	}
	if got := m.total(); got != 10 {
		t.Fatalf("measured %v s, want 10", got)
	}
}

func TestMeasureOfAProcessItCannotRead(t *testing.T) {
	denied := errors.New("proc_pid_rusage: operation not permitted")
	replaced := func(f *fakeReader) { f.ids[4] = Identity{PID: 4, PPID: 2, StartUnixMicros: 99} }
	exited := func(f *fakeReader) { f.ids[4] = Identity{PID: 4, PPID: 2, StartUnixMicros: 4, Exited: true} }
	tests := []struct {
		name     string
		err      error
		during   func(f *fakeReader)
		wantGone bool
		wantErr  error
	}{
		{name: "still running", err: denied, wantErr: denied},
		{name: "exiting, and refused", err: denied, during: exited},
		{name: "exiting, and said to be gone", err: ErrGone},
		{
			name: "its identity refused too", err: denied,
			during:  func(f *fakeReader) { f.identityErr = map[int]error{4: denied} },
			wantErr: denied,
		},
		{name: "reaped", err: denied, during: func(f *fakeReader) { delete(f.ids, 4) }, wantGone: true},
		{name: "replaced under its pid", err: denied, during: replaced, wantGone: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := treeReader()
			f.usageErr[4] = tt.err
			if tt.during != nil {
				f.onUsage[4] = tt.during
			}

			// Act
			m := measureTree(f)

			// Assert
			if _, live := m.live[4]; live || m.gone[4] != tt.wantGone || !errors.Is(m.err, tt.wantErr) || tt.wantErr == nil && m.err != nil {
				t.Fatalf("live %v, gone %v, err %v; want 4 unmeasured, gone %v, err %v", live, m.gone, m.err, tt.wantGone, tt.wantErr)
			}
		})
	}
}

func TestMeasureLeavesAParentOutWhenItCannotBeReadAgain(t *testing.T) {
	// Arrange: 1's figure from before 3's reap must not stand.
	denied := errors.New("proc_pid_rusage: operation not permitted")
	f := treeReader()
	f.onUsage[3] = func(f *fakeReader) {
		delete(f.onUsage, 3)
		reap(f, 1, 3)
		f.usageErr[1] = denied
	}

	// Act
	m := measureTree(f)

	// Assert
	if _, live := m.live[1]; live || m.gone[1] || !errors.Is(m.err, denied) {
		t.Fatalf("live %v, gone %v, err %v; want 1 unmeasured, here, and the failure", m.live, m.gone, m.err)
	}
}

func TestMeasureReadsProcessesThatNameEachOtherAsParent(t *testing.T) {
	// Arrange: a pid reused while the table was read.
	f := treeReader()
	f.ids[1] = Identity{PID: 1, PPID: 4, StartUnixMicros: 1}

	// Act
	m := measureTree(f)

	// Assert
	if len(m.live) != 4 {
		t.Fatalf("measured %v, want all four", m.live)
	}
}

func TestMeasureReadsNothingMoreOnceItsContextEnds(t *testing.T) {
	// Arrange: the context ends as the top of the tree is read, whose child
	// is reaped at the same moment and would have it read again.
	f := treeReader()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	reads := 0
	for pid := range f.ids {
		f.onUsage[pid] = func(f *fakeReader) {
			reads++
			stop()
			delete(f.ids, 3)
		}
	}
	ids, groups := map[int]Identity{}, map[int]Group{}
	for pid, id := range f.ids {
		ids[pid] = id
		groups[pid] = Group{Process: ProcessDaemonTools}
	}

	// Act
	measure(ctx, f, ids, groups, nil, nil)

	// Assert
	if reads != 1 {
		t.Fatalf("usage reads = %d, want the one the context ended in", reads)
	}
}

func TestMeasureReportsAProcessExitingForTwoSamples(t *testing.T) {
	// Arrange: the last sample found 4 exiting too.
	f := treeReader()
	f.usageErr[4] = ErrGone
	ids := map[int]Identity{4: f.ids[4]}

	// Act
	m := measure(context.Background(), f, ids, map[int]Group{4: {Process: ProcessDaemonTools}}, nil, map[int]bool{4: true})

	// Assert
	if !errors.Is(m.err, ErrGone) || m.gone[4] || m.unreadable[4] {
		t.Fatalf("err %v, gone %v, unreadable %v; want the failure, of a process still here", m.err, m.gone, m.unreadable)
	}
}

func TestMeasureTakesARefusedIdentityForAProcessStillHere(t *testing.T) {
	// Arrange: 3 is reaped, so 2 is asked for again, and refused.
	f := treeReader()
	f.onUsage[3] = func(f *fakeReader) {
		reap(f, 1, 3)
		f.identityErr = map[int]error{2: errors.New("proc_pidinfo: operation not permitted")}
	}

	// Act
	m := measureTree(f)

	// Assert
	if _, live := m.live[2]; !live || m.total() != 10 || m.err != nil {
		t.Fatalf("live %v, err %v; want 2 measured and 10 s in all", m.live, m.err)
	}
}

func TestMeasureReadsAParentAgainWhenARefusedChildWasReaped(t *testing.T) {
	// Arrange: 3's identity was refused at the listing, and 1 reaps it once
	// read itself.
	f := treeReader()
	refused := f.ids[3]
	f.onUsage[2] = func(f *fakeReader) { reap(f, 1, 3) }
	ids := map[int]Identity{1: f.ids[1], 2: f.ids[2], 4: f.ids[4]}
	groups := map[int]Group{1: {}, 2: {}, 4: {}}

	// Act
	m := measure(context.Background(), f, ids, groups, []Identity{refused}, nil)

	// Assert
	if !m.gone[3] || m.total() != 10 {
		t.Fatalf("live %v, gone %v; want 3 gone and its time in 1's", m.live, m.gone)
	}
	if _, added := ids[3]; added {
		t.Fatalf("the caller's identities gained the refused one")
	}
}
