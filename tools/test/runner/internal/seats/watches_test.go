package seats

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

// watchedPool is a pool of n whose seats 0 to held-1 are held for good.
func watchedPool(t *testing.T, n, held int) (Pool, []*Seat) {
	t.Helper()
	p := Pool{Dir: t.TempDir(), Prefix: "budget", N: n, What: "test"}
	seats := make([]*Seat, held)
	for i := range seats {
		seats[i] = admitted(t, p, Holder{Pid: i + 1, Rank: 19})
	}
	t.Cleanup(func() {
		for _, s := range seats {
			s.Release()
		}
	})
	return p, seats
}

func TestAdmitsInTurnLeaveOneBlockedGoroutinePerSeat(t *testing.T) {
	// Arrange: two seats stay held for good.
	const turns = 50
	p, _ := watchedPool(t, 4, 2)
	before := flocking()

	// Act: one taker after another is refused, then admitted on a wake.
	for range turns {
		asked, wake := 0, make(chan struct{}, 1)
		a := admitAll(t, runA)
		a.Check = func([]Holder, *Holder) (Why, error) {
			if asked++; asked == 1 {
				return Refused, nil
			}
			return Granted, nil
		}
		a.Waiting = func(Wait) error { wake <- struct{}{}; return nil }
		a.Wake = wake
		s, err := p.Admit(a)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Release(); err != nil {
			t.Fatal(err)
		}
	}

	// Assert
	if left := flocking() - before; left > p.N {
		t.Fatalf("%d goroutines stay blocked after %d waits, want at most one a seat (%d)", left, turns, p.N)
	}
}

func TestEveryAdmitThatWaitsIsToldOfASeatLetGo(t *testing.T) {
	// Arrange: two waits on the same held seats.
	p, held := watchedPool(t, 4, 2)
	w := &watches{pools: map[Pool]*poolWatches{}}
	first, second := w.join(p, []int{0, 1}), w.join(p, []int{0, 1})

	// Act
	if err := held[1].Release(); err != nil {
		t.Fatal(err)
	}

	// Assert
	for name, told := range map[string]chan error{"first": first, "second": second} {
		if err := <-told; err != nil {
			t.Fatalf("the %s wait was told %v, want a seat let go", name, err)
		}
	}
	held[1] = held[0]
}

func TestAWaitThatJoinsAfterASeatWasLetGoIsTold(t *testing.T) {
	// Arrange: a taker surveyed the seat as held, and it was let go before the
	// taker's wait began.
	p, held := watchedPool(t, 2, 1)
	w := &watches{pools: map[Pool]*poolWatches{}}
	if err := held[0].Release(); err != nil {
		t.Fatal(err)
	}

	// Act
	told := w.join(p, []int{0})

	// Assert
	if err := <-told; err != nil {
		t.Fatalf("the wait was told %v, want a seat let go", err)
	}
}

func TestAWatchThatCannotBeOpenedFailsTheWait(t *testing.T) {
	// Arrange: a directory stands where the seat's watch lock goes.
	p := Pool{Dir: t.TempDir(), Prefix: "budget", N: 1, What: "test"}
	if err := os.Mkdir(p.watchPath(0), 0o755); err != nil {
		t.Fatal(err)
	}
	w := &watches{pools: map[Pool]*poolWatches{}}

	// Act
	err := <-w.join(p, []int{0})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "watch the test seat 0") {
		t.Fatalf("the wait was told %v, want the seat whose watch failed", err)
	}
}

func TestAPoolNobodyWaitsOnIsForgotten(t *testing.T) {
	// Arrange: a wait given up while its watch is blocked.
	p, held := watchedPool(t, 2, 1)
	w := &watches{pools: map[Pool]*poolWatches{}}
	gone, stays := w.join(p, []int{0}), w.join(p, []int{0})
	w.leave(p, gone)

	// Act: the seat goes, then the last wait does.
	if err := held[0].Release(); err != nil {
		t.Fatal(err)
	}
	<-stays
	w.leave(p, stays)

	// Assert
	if len(gone) != 0 {
		t.Error("the wait given up was told")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.pools) != 0 {
		t.Errorf("%d pools stay watched, want none", len(w.pools))
	}
}

func TestACutTakersFailedWatchIsToldBesideTheCut(t *testing.T) {
	// Arrange: the watch cannot be opened, and the run is cut. A select picks
	// either answer, so the failure must be told whichever it is.
	p := Pool{Dir: t.TempDir(), Prefix: "budget", N: 1, What: "test"}
	if err := os.Mkdir(p.watchPath(0), 0o755); err != nil {
		t.Fatal(err)
	}
	cut := make(chan struct{})
	close(cut)

	for range 20 {
		// Act
		err := p.untilLetGo(Admission{Cut: cut}, []int{0}, make(chan time.Time))

		// Assert
		if err == nil || !strings.Contains(err.Error(), "watch the test seat 0") {
			t.Fatalf("untilLetGo = %v; want the failed watch told", err)
		}
		if errors.Is(err, ErrCut) && BesideCut(err) == nil {
			t.Fatalf("BesideCut(%v) = nil; want the failed watch beside the cut", err)
		}
	}
}
