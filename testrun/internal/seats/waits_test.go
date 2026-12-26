package seats

import (
	"bytes"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
)

// flocking counts this process's goroutines that are blocked on a file's lock.
func flocking() int {
	buf := make([]byte, 1<<20)
	for {
		n := runtime.Stack(buf, true)
		if n < len(buf) {
			return bytes.Count(buf[:n], []byte("\nsyscall.Flock("))
		}
		buf = make([]byte, 2*len(buf))
	}
}

// waitingTake starts a Take of p and answers, once it waits, where its answer
// comes.
func waitingTake(p Pool) <-chan Locked {
	waits, done := make(chan struct{}), make(chan Locked, 1)
	go func() {
		f, i, err := p.Take(nil, func(int) { close(waits) })
		done <- Locked{File: f, Seat: i, Err: err}
	}()
	<-waits
	return done
}

func TestWaitsInTurnLeaveOneBlockedGoroutinePerSeat(t *testing.T) {
	// Arrange: two of three seats stay held for good.
	const turns = 50
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 3, What: "test"}
	defer hold(t, p, 0).Close()
	defer hold(t, p, 1).Close()
	mine := hold(t, p, 2)
	before := flocking()

	// Act: one Take after another waits for the third.
	for range turns {
		done := waitingTake(p)
		if err := mine.Close(); err != nil {
			t.Fatal(err)
		}
		got := <-done
		if got.Err != nil || got.Seat != 2 {
			t.Fatalf("Take = seat %d, %v; want seat 2, the one let go", got.Seat, got.Err)
		}
		mine = got.File
	}
	defer mine.Close()

	// Assert
	if left := flocking() - before; left > p.N {
		t.Fatalf("%d waits in turn left %d blocked goroutines; want at most one for each of %d seats", turns, left, p.N)
	}
}

func TestTakesWaitingInOneProcessEachGetASeat(t *testing.T) {
	for _, seats := range []int{1, 2} {
		t.Run(map[int]string{1: "one seat, one after the other", 2: "a seat each"}[seats], func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "seat", N: seats, What: "test"}
			var others []*os.File
			for i := range seats {
				others = append(others, hold(t, p, i))
			}
			first, second := processWaits.join(p), processWaits.join(p)

			// Act and assert: the seats come free one at a time, and the Take
			// that has waited longest gets the first.
			if err := others[0].Close(); err != nil {
				t.Fatal(err)
			}
			got := <-first
			if got.Err != nil {
				t.Fatalf("the first Take = %v; want a seat", got.Err)
			}
			if seats == 1 {
				others = append(others, got.File)
			} else {
				defer got.File.Close()
			}
			if err := others[1].Close(); err != nil {
				t.Fatal(err)
			}
			if got := <-second; got.Err != nil {
				t.Fatalf("the second Take = %v; want a seat", got.Err)
			} else {
				got.File.Close()
			}
		})
	}
}

func TestACutTakeLosesNoSeatForTheOneBehindIt(t *testing.T) {
	// Arrange: two Takes wait for the one seat.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	other := hold(t, p, 0)
	first, second := processWaits.join(p), processWaits.join(p)

	// Act: the one that waited longest is cut, and then the seat is let go.
	processWaits.leave(p, first)
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	// Assert
	got := <-second
	if got.Err != nil {
		t.Fatalf("the Take behind the cut one = %v; want the seat", got.Err)
	}
	got.File.Close()
	if len(first) != 0 {
		t.Fatal("the cut Take was answered after it left")
	}
}

func TestATakeWaitsAnewOnceTheLastWaitIsOver(t *testing.T) {
	// Arrange: a first wait got its seat, so nothing is watched any more.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	other := hold(t, p, 0)
	done := waitingTake(p)
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}
	first := <-done
	if first.Err != nil {
		t.Fatal(first.Err)
	}

	// Act
	done = waitingTake(p)
	if err := first.File.Close(); err != nil {
		t.Fatal(err)
	}
	second := <-done

	// Assert
	if second.Err != nil {
		t.Fatalf("the second wait = %v; want the seat", second.Err)
	}
	second.File.Close()
}

func TestTakeAnswersASeatThatFailsWhileItWaits(t *testing.T) {
	// Arrange: the held seat's file gives way to a directory once the Take has
	// found it held.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	defer hold(t, p, 0).Close()

	// Act
	f, _, err := p.Take(nil, func(int) {
		if err := errors.Join(os.Remove(p.Path(0)), os.Mkdir(p.Path(0), 0o755)); err != nil {
			t.Error(err)
		}
	})

	// Assert
	if f != nil || err == nil || !strings.Contains(err.Error(), "open the test seat") {
		t.Fatalf("Take = %v, %v; want the seat's failure", f, err)
	}
}

func TestAnswer(t *testing.T) {
	refused := errors.New("refused")
	tests := []struct {
		name   string
		takers int
		fails  bool
		// wantAnswered is how many of the Takes, longest waiting first, got it.
		wantAnswered int
		wantMore     bool
	}{
		{name: "a seat nobody waits for is free again"},
		{name: "a seat goes to the only Take", takers: 1, wantAnswered: 1},
		{name: "a seat goes to the longest waiting, and the rest wait on", takers: 2, wantAnswered: 1, wantMore: true},
		{name: "a failure reaches every Take", takers: 2, fails: true, wantAnswered: 2},
		{name: "a failure nobody waits for ends the watch", fails: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: a goroutine blocked on the one seat, which now has it.
			p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
			pw := &poolWaits{blocked: map[int]bool{0: true}}
			w := &waits{pools: map[Pool]*poolWaits{p: pw}}
			var takers []chan Locked
			for range tc.takers {
				takers = append(takers, make(chan Locked, 1))
			}
			pw.takers = append(pw.takers, takers...)
			got := Locked{Err: refused}
			if !tc.fails {
				got = Locked{File: hold(t, p, 0)}
				defer got.File.Close()
			}

			// Act
			next := w.answer(p, got)

			// Assert
			if (next != nil) != tc.wantMore {
				t.Fatalf("answer = %v; want the seat's file to wait on again: %v", next, tc.wantMore)
			}
			if next != nil {
				defer next.Close()
			}
			for i, taker := range takers {
				if answered := len(taker) == 1; answered != (i < tc.wantAnswered) {
					t.Fatalf("Take %d answered = %v; want the first %d answered", i, answered, tc.wantAnswered)
				}
			}
			if _, kept := w.pools[p]; kept != tc.wantMore {
				t.Fatalf("the pool is still watched = %v, want %v", kept, tc.wantMore)
			}
			if wantFree := tc.fails || tc.takers == 0; free(t, p, 0) != wantFree {
				t.Fatalf("the seat is free = %v, want %v", !wantFree, wantFree)
			}
		})
	}
}

func TestAnswerEndsEveryWaitWhenTheSeatCannotBeOpenedAgain(t *testing.T) {
	// Arrange: the seat goes to the first of two Takes, and its file has given
	// way to a directory.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	first, second := make(chan Locked, 1), make(chan Locked, 1)
	w := &waits{pools: map[Pool]*poolWaits{p: {takers: []chan Locked{first, second}, blocked: map[int]bool{0: true}}}}
	got := Locked{File: hold(t, p, 0)}
	defer got.File.Close()
	if err := errors.Join(os.Remove(p.Path(0)), os.Mkdir(p.Path(0), 0o755)); err != nil {
		t.Fatal(err)
	}

	// Act
	next := w.answer(p, got)

	// Assert
	if next != nil || len(w.pools) != 0 {
		t.Fatalf("answer = %v with %d pools watched; want the watch over", next, len(w.pools))
	}
	if l := <-first; l.Err != nil {
		t.Fatalf("the first Take = %v; want the seat", l.Err)
	}
	if l := <-second; l.Err == nil || !strings.Contains(l.Err.Error(), "open the test seat") {
		t.Fatalf("the second Take = %v; want the seat's failure", l.Err)
	}
}
