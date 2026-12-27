package grantedclock

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// scriptedTree is a process table a test rewrites between readings.
type scriptedTree struct {
	kids  map[int][]int
	usage map[int]processUsage
	// failUsage and failKids fail that pid's read.
	failUsage, failKids map[int]error
	// forbidden pids are live but may not be read.
	forbidden map[int]bool
	// unfollowable pids are ones the kernel will not follow, and failFollow
	// and failReport fail following a pid and taking the reports.
	unfollowable map[int]bool
	failFollow   map[int]error
	failReport   error

	// followed holds each followed pid's children as last reported, and
	// listed every listing taken, in order.
	followed map[int][]int
	listed   []int
}

func (s *scriptedTree) tree(root int) *processTree {
	s.followed = map[int][]int{}
	return &processTree{
		root: root,
		children: func(pid int) ([]int, error) {
			s.listed = append(s.listed, pid)
			if err := s.failKids[pid]; err != nil {
				return nil, err
			}
			return slices.Clone(s.kids[pid]), nil
		},
		follow: func(pid int) (bool, error) {
			if err := s.failFollow[pid]; err != nil {
				return false, err
			}
			if s.unfollowable[pid] {
				return false, nil
			}
			s.followed[pid] = slices.Clone(s.kids[pid])
			return true, nil
		},
		// The kernel reports a followed process that forked since the last
		// report, which the test does by changing its children.
		reported: func() ([]int, error) {
			var pids []int
			for pid, kids := range s.followed {
				if !slices.Equal(kids, s.kids[pid]) {
					pids = append(pids, pid)
					s.followed[pid] = slices.Clone(s.kids[pid])
				}
			}
			return pids, s.failReport
		},
		usage: func(pid int) (processUsage, usageState, error) {
			if err := s.failUsage[pid]; err != nil {
				return processUsage{}, usageRead, err
			}
			if s.forbidden[pid] {
				return processUsage{}, usageForbidden, nil
			}
			u, ok := s.usage[pid]
			if !ok {
				return processUsage{}, usageGone, nil
			}
			return u, usageRead, nil
		},
	}
}

func TestProcessTreeSumsEveryDescendantsStallSinceItsFirstReading(t *testing.T) {
	tests := []struct {
		name  string
		later func(s *scriptedTree)
		want  time.Duration
	}{
		{name: "nothing accrued since the first reading reads as nothing",
			later: func(*scriptedTree) {}, want: 0},
		{name: "the root's own stall is counted",
			later: func(s *scriptedTree) { s.usage[1] = processUsage{start: 10, runnable: 5 * time.Second} }, want: 4 * time.Second},
		{name: "a grandchild's stall is counted",
			later: func(s *scriptedTree) { s.usage[3] = processUsage{start: 30, runnable: 3500 * time.Millisecond} }, want: 500 * time.Millisecond},
		{name: "a process born since the last reading is counted whole",
			later: func(s *scriptedTree) {
				s.kids[2] = append(s.kids[2], 4)
				s.usage[4] = processUsage{start: 40, runnable: 700 * time.Millisecond}
			}, want: 700 * time.Millisecond},
		{name: "a pid the kernel reused is a new process, counted whole",
			later: func(s *scriptedTree) { s.usage[3] = processUsage{start: 31, runnable: 200 * time.Millisecond} }, want: 200 * time.Millisecond},
		{name: "a process that exited takes nothing back",
			later: func(s *scriptedTree) { delete(s.usage, 3) }, want: 0},
		{name: "a process that may not be read is passed over, its children still counted",
			later: func(s *scriptedTree) {
				s.forbidden = map[int]bool{2: true}
				s.usage[3] = processUsage{start: 30, runnable: 4 * time.Second}
			}, want: time.Second},
		{name: "a process outside the tree is never counted",
			later: func(s *scriptedTree) { s.usage[99] = processUsage{start: 990, runnable: time.Hour} }, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: root 1 -> 2 -> 3, each with history before the first
			// reading.
			s := &scriptedTree{
				kids: map[int][]int{1: {2}, 2: {3}},
				usage: map[int]processUsage{
					1: {start: 10, runnable: time.Second},
					2: {start: 20, runnable: 2 * time.Second},
					3: {start: 30, runnable: 3 * time.Second},
				},
			}
			tree := s.tree(1)
			if got, err := tree.read(); err != nil || got != 0 {
				t.Fatalf("first read() = %s, %v, want 0", got, err)
			}
			tt.later(s)

			// Act
			got, err := tree.read()

			// Assert
			if err != nil || got != tt.want {
				t.Fatalf("read() = %s, %v, want %s", got, err, tt.want)
			}
		})
	}
}

func TestProcessTreeAccumulatesAcrossReadings(t *testing.T) {
	// Arrange: a child that accrues, exits, and a successor that accrues.
	s := &scriptedTree{
		kids:  map[int][]int{1: {2}},
		usage: map[int]processUsage{1: {start: 10}, 2: {start: 20, runnable: time.Second}},
	}
	tree := s.tree(1)
	if _, err := tree.read(); err != nil {
		t.Fatalf("first read() = %v", err)
	}
	s.usage[2] = processUsage{start: 20, runnable: 3 * time.Second}
	if _, err := tree.read(); err != nil {
		t.Fatalf("second read() = %v", err)
	}
	delete(s.usage, 2)
	s.kids[1] = []int{5}
	s.usage[5] = processUsage{start: 50, runnable: time.Second}

	// Act
	got, err := tree.read()

	// Assert: 2s from the first child, 1s from its successor.
	if err != nil || got != 3*time.Second {
		t.Fatalf("read() = %s, %v, want 3s", got, err)
	}
}

func TestProcessTreeCountsOnlyARunnableTimesGrowth(t *testing.T) {
	// Arrange: a child whose runnable time shrinks, then grows again.
	s := &scriptedTree{
		kids:  map[int][]int{1: {2}},
		usage: map[int]processUsage{1: {start: 10}, 2: {start: 20, runnable: 2 * time.Second}},
	}
	tree := s.tree(1)
	if _, err := tree.read(); err != nil {
		t.Fatalf("first read() = %v", err)
	}
	s.usage[2] = processUsage{start: 20, runnable: time.Second}
	shrunk, err := tree.read()
	if err != nil {
		t.Fatalf("read() after the shrink = %v", err)
	}
	s.usage[2] = processUsage{start: 20, runnable: 1500 * time.Millisecond}

	// Act
	grown, err := tree.read()

	// Assert: the shrink counts nothing, and the growth counts from the lower
	// reading.
	if err != nil || shrunk != 0 || grown != 500*time.Millisecond {
		t.Fatalf("read() = %s after the shrink, then %s, %v, want 0 then 500ms", shrunk, grown, err)
	}
}

func TestProcessTreeRefusesAReadingItCannotTrust(t *testing.T) {
	tests := []struct {
		name    string
		later   func(s *scriptedTree)
		wantErr string
	}{
		{name: "a usage the kernel refuses is refused",
			later:   func(s *scriptedTree) { s.failUsage = map[int]error{2: errors.New("EPERM")} },
			wantErr: "read process 2's runnable time: EPERM"},
		{name: "a child listing the kernel refuses is refused",
			later: func(s *scriptedTree) {
				s.kids[1] = []int{2, 3}
				s.failKids = map[int]error{1: errors.New("EINVAL")}
			},
			wantErr: "list process 1's children: EINVAL"},
		{name: "a process the kernel fails to follow is refused",
			later: func(s *scriptedTree) {
				s.kids[2] = []int{3}
				s.usage[3] = processUsage{start: 30}
				s.failFollow = map[int]error{3: errors.New("ENOMEM")}
			},
			wantErr: "follow process 3's forks: ENOMEM"},
		{name: "reports that cannot be taken are refused",
			later:   func(s *scriptedTree) { s.failReport = errors.New("EBADF") },
			wantErr: "take the tree's forks and exits: EBADF"},
		{name: "a tree whose root is gone is refused",
			later:   func(s *scriptedTree) { delete(s.usage, 1) },
			wantErr: "the tree's root, process 1, could not be read"},
		{name: "a tree whose root may not be read is refused",
			later:   func(s *scriptedTree) { s.forbidden = map[int]bool{1: true} },
			wantErr: "the tree's root, process 1, could not be read"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := &scriptedTree{
				kids:  map[int][]int{1: {2}},
				usage: map[int]processUsage{1: {start: 10}, 2: {start: 20, runnable: 2 * time.Second}},
			}
			tree := s.tree(1)
			if _, err := tree.read(); err != nil {
				t.Fatalf("first read() = %v", err)
			}
			tt.later(s)

			// Act
			_, err := tree.read()

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("read() = %v, want an error naming %q", err, tt.wantErr)
			}
		})
	}
}

// Which processes' children a reading lists is what its cost depends on: only
// those that may have changed.
func TestProcessTreeListsOnlyWhoMayHaveOtherChildren(t *testing.T) {
	tests := []struct {
		name  string
		later func(s *scriptedTree)
		want  []int
	}{
		{name: "nobody when nothing forked", later: func(*scriptedTree) {}},
		{name: "a process that forked, and its child once",
			later: func(s *scriptedTree) {
				s.kids[2] = []int{3, 4}
				s.usage[4] = processUsage{start: 40}
			}, want: []int{2, 4}},
		{name: "a parent whose pid now names another process, and that process",
			later: func(s *scriptedTree) { s.usage[3] = processUsage{start: 31} }, want: []int{2, 3}},
		{name: "a process the kernel would not follow, at every reading",
			later: func(s *scriptedTree) {
				s.kids[1] = []int{2, 5}
				s.usage[5] = processUsage{start: 50}
				s.unfollowable = map[int]bool{5: true}
			}, want: []int{1, 5, 5}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: root 1 -> 2 -> 3, read once.
			s := &scriptedTree{
				kids:  map[int][]int{1: {2}, 2: {3}},
				usage: map[int]processUsage{1: {start: 10}, 2: {start: 20}, 3: {start: 30}},
			}
			tree := s.tree(1)
			if _, err := tree.read(); err != nil {
				t.Fatalf("first read() = %v", err)
			}
			s.listed = nil
			tt.later(s)

			// Act
			for range 2 {
				if _, err := tree.read(); err != nil {
					t.Fatalf("read() = %v", err)
				}
			}

			// Assert
			if !slices.Equal(s.listed, tt.want) {
				t.Fatalf("two readings listed the children of %v, want %v", s.listed, tt.want)
			}
		})
	}
}

func TestProcessTreeListsAParentAgainWhenAChildItListedIsGone(t *testing.T) {
	// Arrange: a child listed before the kernel would answer for it, as one
	// still being made is.
	s := &scriptedTree{
		kids:  map[int][]int{1: {2}},
		usage: map[int]processUsage{1: {start: 10}},
	}
	tree := s.tree(1)
	if _, err := tree.read(); err != nil {
		t.Fatalf("first read() = %v", err)
	}
	s.usage[2] = processUsage{start: 20, runnable: time.Second}

	// Act
	got, err := tree.read()

	// Assert
	if err != nil || got != time.Second {
		t.Fatalf("read() = %s, %v, want the child counted whole", got, err)
	}
}

func TestProcessTreeForgetsAPidReusedOutsideIt(t *testing.T) {
	// Arrange: 2's child 3 exits, and another process entirely takes its pid.
	s := &scriptedTree{
		kids:  map[int][]int{1: {2}, 2: {3}},
		usage: map[int]processUsage{1: {start: 10}, 2: {start: 20}, 3: {start: 30}},
	}
	tree := s.tree(1)
	if _, err := tree.read(); err != nil {
		t.Fatalf("first read() = %v", err)
	}
	s.kids[2] = nil
	s.followed[2] = nil // an exit is the child's report, never its parent's
	s.usage[3] = processUsage{start: 31, runnable: time.Hour}

	// Act
	got, err := tree.read()

	// Assert
	if err != nil || got != 0 {
		t.Fatalf("read() = %s, %v, want nothing of a process outside the tree", got, err)
	}
}
