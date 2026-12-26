package seats

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// hold locks seat i of p for the test, as another run would.
func hold(t *testing.T, p Pool, i int) *os.File {
	t.Helper()
	f, err := p.TryTake(i)
	if err != nil || f == nil {
		t.Fatalf("hold seat %d: %v, %v", i, f, err)
	}
	return f
}

// locked is the lock got brings.
func locked(t *testing.T, got <-chan Locked) *os.File {
	t.Helper()
	l := <-got
	if l.Err != nil {
		t.Fatal(l.Err)
	}
	return l.File
}

// free reports whether seat i of p can be taken right now.
func free(t *testing.T, p Pool, i int) bool {
	t.Helper()
	held, err := p.Held(i)
	if err != nil {
		t.Fatal(err)
	}
	return !held
}

func TestPathNamesTheSeatByPrefixAndIndex(t *testing.T) {
	// Arrange
	p := Pool{Dir: "/r/seats", Prefix: "core", N: 3, What: "core"}

	// Act
	got := p.Path(2)

	// Assert
	if got != "/r/seats/core-2.lock" {
		t.Fatalf("Path(2) = %q, want /r/seats/core-2.lock", got)
	}
}

func TestTakeTakesTheFirstFreeSeat(t *testing.T) {
	cases := []struct {
		name string
		held []int
		want int
	}{
		{name: "an empty pool gives seat 0", want: 0},
		{name: "a held seat is passed over", held: []int{0}, want: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 2, What: "test"}
			for _, i := range tc.held {
				defer hold(t, p, i).Close()
			}
			waited := false

			// Act
			f, got, err := p.Take(nil, func(int) { waited = true })

			// Assert
			if err != nil || got != tc.want || waited {
				t.Fatalf("Take = seat %d, %v, waited %v; want seat %d at once", got, err, waited, tc.want)
			}
			if free(t, p, got) {
				t.Fatalf("seat %d reads free while it is held", got)
			}
			if err := f.Close(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTakeWaitsForTheFirstSeatLetGo(t *testing.T) {
	// Arrange: both seats held by other runs.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 2, What: "test"}
	seat0 := hold(t, p, 0)
	defer seat0.Close()
	seat1 := hold(t, p, 1)
	waiting := make(chan int, 1)
	type taken struct {
		f   *os.File
		i   int
		err error
	}
	done := make(chan taken, 1)

	// Act: the run waits, and seat 1's holder lets go.
	go func() {
		f, i, err := p.Take(nil, func(held int) { waiting <- held })
		done <- taken{f, i, err}
	}()
	if held := <-waiting; held != 2 {
		t.Fatalf("the wait was told %d seats are held, want 2", held)
	}
	if err := seat1.Close(); err != nil {
		t.Fatal(err)
	}
	got := <-done

	// Assert
	if got.err != nil || got.i != 1 {
		t.Fatalf("Take = seat %d, %v; want seat 1, the one let go", got.i, got.err)
	}
	if err := got.f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTakeEndsItsWaitWhenTheRunIsCut(t *testing.T) {
	// Arrange: the one seat is another run's, and this run waits for it.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	other := hold(t, p, 0)
	defer other.Close()
	cut := make(chan struct{})
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		f, _, err := p.Take(cut, func(int) { close(waiting) })
		if f != nil {
			f.Close()
		}
		done <- err
	}()
	<-waiting

	// Act: the run is cut while it waits.
	close(cut)
	err := <-done

	// Assert
	if !errors.Is(err, ErrCut) {
		t.Fatalf("Take = %v; want ErrCut", err)
	}
}

func TestACutWaitGivesBackTheSeatItWinsLater(t *testing.T) {
	// Arrange: a run waiting for the one seat is cut.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	other := hold(t, p, 0)
	cut := make(chan struct{})
	waiting := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, err := p.Take(cut, func(int) { close(waiting) })
		done <- err
	}()
	<-waiting
	close(cut)
	if err := <-done; !errors.Is(err, ErrCut) {
		t.Fatalf("Take = %v; want ErrCut", err)
	}

	// Act: the holder lets go, so the cut wait's flock wins the seat.
	if err := other.Close(); err != nil {
		t.Fatal(err)
	}

	// Assert: the seat goes back at once, so the next run takes it.
	f, i, err := p.Take(nil, func(int) {})
	if err != nil || i != 0 {
		t.Fatalf("Take = seat %d, %v; want seat 0 given back by the cut wait", i, err)
	}
	f.Close()
}

func TestTakeTakesNoFreeSeatForACutRun(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	cut := make(chan struct{})
	close(cut)

	// Act
	f, _, err := p.Take(cut, func(int) { t.Fatal("a cut taker must not wait") })

	// Assert
	if !errors.Is(err, ErrCut) || f != nil {
		t.Fatalf("Take = %v, %v; want ErrCut and no seat", f, err)
	}
	if !free(t, p, 0) {
		t.Fatal("the seat was taken for a run already cut")
	}
}

func TestTakeRefusesAnEmptyPool(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 0, What: "test"}

	// Act
	f, _, err := p.Take(nil, func(int) { t.Fatal("an empty pool must never wait") })

	// Assert
	if err == nil || f != nil || !strings.Contains(err.Error(), "has 0 seats") {
		t.Fatalf("Take = %v, %v; want the empty pool refused", f, err)
	}
}

func TestTakeSurfacesAnUnopenableSeat(t *testing.T) {
	// Arrange: the pool's directory is a file, so no seat can be made.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p := Pool{Dir: file, Prefix: "seat", N: 1, What: "test"}

	// Act
	_, _, err := p.Take(nil, func(int) {})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "make the test seats directory") {
		t.Fatalf("Take = %v; want the seats directory's failure", err)
	}
}

func TestTakeNHoldsEverySeatItAskedFor(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 3, What: "test"}

	// Act
	held, err := p.TakeN(nil, 2, 0, func() { t.Fatal("a pool with free seats must not wait") })

	// Assert
	if err != nil || len(held) != 2 {
		t.Fatalf("TakeN(2) = %d seats, %v; want 2", len(held), err)
	}
	if free(t, p, 0) || free(t, p, 1) || !free(t, p, 2) {
		t.Fatal("want seats 0 and 1 held and seat 2 free")
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if !free(t, p, i) {
			t.Fatalf("seat %d is still held after Release", i)
		}
	}
}

func TestTakeNRefusesACountOutsideThePool(t *testing.T) {
	cases := []struct {
		name string
		n    int
	}{
		{name: "zero seats", n: 0},
		{name: "more seats than the pool has", n: 3},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "core", N: 2, What: "test"}

			// Act
			held, err := p.TakeN(nil, tc.n, 0, func() { t.Fatal("a refused count must never wait") })

			// Assert
			if err == nil || held != nil || !strings.Contains(err.Error(), "from one to all of them") {
				t.Fatalf("TakeN(%d) = %v, %v; want it refused", tc.n, held, err)
			}
		})
	}
}

func TestTakeNWaitsOnceForSeatsLetGo(t *testing.T) {
	// Arrange: both seats held by another run.
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 2, What: "test"}
	seat0, seat1 := hold(t, p, 0), hold(t, p, 1)
	waits := make(chan struct{}, 2)
	type taken struct {
		h   Held
		err error
	}
	done := make(chan taken, 1)

	// Act: the taker waits, and the other run lets both seats go.
	go func() {
		h, err := p.TakeN(nil, 2, 0, func() { waits <- struct{}{} })
		done <- taken{h, err}
	}()
	<-waits
	if err := seat0.Close(); err != nil {
		t.Fatal(err)
	}
	if err := seat1.Close(); err != nil {
		t.Fatal(err)
	}
	got := <-done

	// Assert
	if got.err != nil || len(got.h) != 2 {
		t.Fatalf("TakeN(2) = %d seats, %v; want both", len(got.h), got.err)
	}
	if len(waits) != 0 {
		t.Fatal("waiting was called more than once")
	}
	if err := got.h.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestTakeNWaitsForTheGathererAhead(t *testing.T) {
	// Arrange: another taker holds the turnstile, mid-gather.
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 2, What: "test"}
	turnstile := locked(t, p.AwaitTurnstile())
	waits := make(chan struct{}, 1)
	done := make(chan error, 1)

	// Act: the taker waits on the turnstile even though seats are free, and
	// the gatherer ahead lets it go.
	go func() {
		h, err := p.TakeN(nil, 1, 0, func() { waits <- struct{}{} })
		if err == nil {
			err = h.Release()
		}
		done <- err
	}()
	<-waits
	if err := turnstile.Close(); err != nil {
		t.Fatal(err)
	}

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("TakeN after the turnstile freed = %v", err)
	}
}

func TestTakeNGivesBackWhatItGatheredWhenASeatFails(t *testing.T) {
	// Arrange: seat 0 can be made, seat 1's path is a directory, so opening
	// it fails after seat 0 is already held.
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 2, What: "test"}
	if err := os.Mkdir(p.Path(1), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	held, err := p.TakeN(nil, 2, 0, func() {})

	// Assert
	if err == nil || held != nil || !strings.Contains(err.Error(), "open the test seat") {
		t.Fatalf("TakeN(2) = %v, %v; want seat 1's failure", held, err)
	}
	if !free(t, p, 0) {
		t.Fatal("seat 0 is still held after the failed gather")
	}
}

func TestTakeNRefusesANegativeRank(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}

	// Act
	held, err := p.TakeN(nil, 1, -1, func() { t.Fatal("a refused rank must never wait") })

	// Assert
	if err == nil || held != nil || !strings.Contains(err.Error(), "a rank is zero or more") {
		t.Fatalf("TakeN at rank -1 = %v, %v; want it refused", held, err)
	}
}

func TestTakeNYieldsToAHigherRankWaiting(t *testing.T) {
	// Arrange: a higher-priority taker (rank 1) is waiting, holding its lane.
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	higher, err := p.lock(p.lanePath(1), syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	waits := make(chan struct{}, 1)
	done := make(chan error, 1)

	// Act: a rank-2 taker asks while the seat is free; it must wait until the
	// higher waiter leaves its lane.
	go func() {
		h, err := p.TakeN(nil, 1, 2, func() { waits <- struct{}{} })
		if err == nil {
			err = h.Release()
		}
		done <- err
	}()
	<-waits
	if !free(t, p, 0) {
		t.Fatal("the lower-ranked taker took the seat while a higher rank waited")
	}
	if err := higher.Close(); err != nil {
		t.Fatal(err)
	}

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("TakeN after the higher rank left = %v", err)
	}
}

func TestTakeNIgnoresWaitersOfLowerOrEqualRank(t *testing.T) {
	cases := []struct {
		name string
		lane int
	}{
		{name: "a lower-priority waiter", lane: 3},
		{name: "a waiter of the same rank", lane: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}
			if err := os.MkdirAll(p.Dir, 0o755); err != nil {
				t.Fatal(err)
			}
			other, err := p.lock(p.lanePath(tc.lane), syscall.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			defer other.Close()

			// Act
			held, err := p.TakeN(nil, 1, 2, func() { t.Fatal("must not wait on a waiter that does not outrank it") })

			// Assert
			if err != nil || len(held) != 1 {
				t.Fatalf("TakeN = %v, %v; want the seat at once", held, err)
			}
			if err := held.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTakeNLetsItsLaneGoOnceItHasItsSeats(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}

	// Act
	held, err := p.TakeN(nil, 1, 1, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer held.Release()

	// Assert: a lower rank probing lane 1 finds nobody waiting there.
	above, err := p.waiterAbove(2)
	if err != nil || above != -1 {
		t.Fatalf("waiterAbove(2) = %d, %v; want -1: the holder left its lane", above, err)
	}
}

func TestWaiting(t *testing.T) {
	cases := []struct {
		name string
		held bool
		want bool
	}{
		{name: "a taker holds the rank's lane", held: true, want: true},
		{name: "nobody waits at the rank", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}
			if tc.held {
				lane, err := p.lock(p.lanePath(4), syscall.LOCK_SH)
				if err != nil {
					t.Fatal(err)
				}
				defer lane.Close()
			}

			// Act
			got, err := p.Waiting(4)

			// Assert
			if err != nil || got != tc.want {
				t.Fatalf("Waiting(4) = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestWaitingNeverHoldsTheLaneItself(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}

	// Act
	if _, err := p.Waiting(4); err != nil {
		t.Fatal(err)
	}

	// Assert: a taker still takes the lane exclusively at once.
	lane, err := p.lock(p.lanePath(4), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		t.Fatalf("the probed lane is held: %v", err)
	}
	lane.Close()
}

func TestHeld(t *testing.T) {
	cases := []struct {
		name string
		take bool
		want bool
	}{
		{name: "an untaken seat is not held", want: false},
		{name: "a taken seat is held", take: true, want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
			if tc.take {
				defer hold(t, p, 0).Close()
			}

			// Act
			got, err := p.Held(0)

			// Assert
			if err != nil || got != tc.want {
				t.Fatalf("Held = %v, %v; want %v", got, err, tc.want)
			}
		})
	}
}

func TestHeldNeverHoldsTheSeatItself(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}

	// Act
	if _, err := p.Held(0); err != nil {
		t.Fatal(err)
	}

	// Assert: a taker gets the seat at once.
	f, _, err := p.Take(nil, func(int) { t.Fatal("the probe left the seat held") })
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
}

func TestHeldSurfacesAnUnopenableSeat(t *testing.T) {
	// Arrange: seat 0's path is a directory.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	if err := os.Mkdir(p.Path(0), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := p.Held(0)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "open the test seat") {
		t.Fatalf("Held = %v; want the open's failure", err)
	}
}

func TestTryTake(t *testing.T) {
	cases := []struct {
		name        string
		heldByOther bool
		wantSeat    bool
	}{
		{name: "a free seat is taken", wantSeat: true},
		{name: "a seat another holder has is not", heldByOther: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
			if tc.heldByOther {
				defer hold(t, p, 0).Close()
			}

			// Act
			f, err := p.TryTake(0)

			// Assert
			if err != nil || (f != nil) != tc.wantSeat {
				t.Fatalf("TryTake = %v, %v; want a seat: %v", f, err, tc.wantSeat)
			}
			if f != nil {
				if free(t, p, 0) {
					t.Fatal("the taken seat reads as free")
				}
				f.Close()
			}
		})
	}
}

func TestTryTakeSurfacesAnUnopenableSeat(t *testing.T) {
	// Arrange: seat 0's path is a directory.
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	if err := os.Mkdir(p.Path(0), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	_, err := p.TryTake(0)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "open the test seat") {
		t.Fatalf("TryTake = %v; want the open's failure", err)
	}
}

func TestTryTurnstile(t *testing.T) {
	// Arrange
	p := Pool{Dir: filepath.Join(t.TempDir(), "seats"), Prefix: "core", N: 1, What: "test"}

	// Act
	first, err := p.TryTurnstile()
	if err != nil || first == nil {
		t.Fatalf("TryTurnstile on a free turnstile = %v, %v", first, err)
	}
	second, err := p.TryTurnstile()

	// Assert
	if err != nil || second != nil {
		t.Fatalf("TryTurnstile on a held turnstile = %v, %v; want nil, nil", second, err)
	}
	first.Close()
}

func TestAwaitExclusiveHandsTheRoleToTheNextWaiter(t *testing.T) {
	// Arrange
	p := Pool{Dir: filepath.Join(t.TempDir(), "seats"), Prefix: "core", N: 1, What: "test"}
	first := locked(t, p.AwaitExclusive("governor"))
	if _, err := os.Stat(filepath.Join(p.Dir, "core.governor")); err != nil {
		t.Fatalf("the role's lock file: %v", err)
	}

	// Act
	next := p.AwaitExclusive("governor")

	// Assert: each holder shares the role with nobody, and the second has it
	// once the first lets it go.
	shared := func(holder string) {
		t.Helper()
		if f, err := p.lock(filepath.Join(p.Dir, "core.governor"), syscall.LOCK_SH|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("a share of the role the %s holder has = %v, %v; want it refused", holder, f, err)
		}
	}
	shared("first")
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second := locked(t, next)
	shared("second")
	second.Close()
}

func TestAWaitAnswersThatItsFileCannotBeMade(t *testing.T) {
	// Arrange: the pool's directory is a file.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	p := Pool{Dir: file, Prefix: "core", N: 1, What: "test"}
	tests := []struct {
		name string
		got  <-chan Locked
		want string
	}{
		{name: "the directory", got: p.AwaitTurnstile(), want: "make the test seats directory"},
		{name: "the file", got: p.await(p.lanePath(0), syscall.LOCK_EX), want: "open the test seats' lock"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			l := <-tc.got

			// Assert
			if l.File != nil || l.Err == nil || !strings.Contains(l.Err.Error(), tc.want) {
				t.Fatalf("the wait = %+v; want %q", l, tc.want)
			}
		})
	}
}

// What a wait leaves behind once it is given up must not touch the directory,
// so each has made its file by the time it waits.
func TestEveryWaitMakesItsFileBeforeItWaits(t *testing.T) {
	closed := make(chan struct{})
	close(closed)
	tests := []struct {
		name string
		path func(p Pool) string
		wait func(p Pool)
	}{
		{name: "for the turnstile", path: Pool.turnstilePath, wait: func(p Pool) { DropOnArrival(p.AwaitTurnstile()) }},
		{name: "for a role", path: func(p Pool) string { return filepath.Join(p.Dir, "core.governor") }, wait: func(p Pool) { DropOnArrival(p.AwaitExclusive("governor")) }},
		{name: "for a lane", path: func(p Pool) string { return p.lanePath(1) }, wait: func(p Pool) { p.awaitLaneEmpty(closed, 1) }},
		{name: "for a watched seat", path: func(p Pool) string { return p.watchPath(0) }, wait: func(p Pool) { p.untilLetGo(Admission{Cut: closed}, []int{0}, nil) }},
		{name: "for a seat", path: func(p Pool) string { return p.Path(0) }, wait: func(p Pool) { processWaits.leave(p, processWaits.join(p)) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}

			// Act
			tc.wait(p)

			// Assert
			if _, err := os.Stat(tc.path(p)); err != nil {
				t.Fatalf("the wait began without its file: %v", err)
			}
		})
	}
}

func TestDropOnArrivalLetsTheLockGo(t *testing.T) {
	// Arrange: a role won by a wait nobody waits on any more.
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}
	won := locked(t, p.AwaitExclusive("governor"))
	abandoned := make(chan Locked)
	DropOnArrival(abandoned)

	// Act
	abandoned <- Locked{File: won}

	// Assert: only its release lets the next waiter have the role.
	locked(t, p.AwaitExclusive("governor")).Close()
}

func TestAwaitLaneEmpty(t *testing.T) {
	cases := []struct {
		name   string
		waiter bool
	}{
		{name: "an empty lane answers at once", waiter: false},
		{name: "a lane with a taker waiting answers once it leaves", waiter: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}
			var waiter *os.File
			if tc.waiter {
				var err error
				if waiter, err = p.lock(p.lanePath(3), syscall.LOCK_SH); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan error, 1)

			// Act
			go func() { done <- p.awaitLaneEmpty(nil, 3) }()
			if waiter != nil {
				if err := waiter.Close(); err != nil {
					t.Fatal(err)
				}
			}

			// Assert
			if err := <-done; err != nil {
				t.Fatalf("awaitLaneEmpty = %v", err)
			}
		})
	}
}

// Both rank-ordered takers wait out a better rank through the one helper, so
// neither hand-rolls the lane's exclusive lock.
func TestRankOrderedTakersShareTheLaneWait(t *testing.T) {
	for _, file := range []string{"seats.go", "admit.go"} {
		// Arrange
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}

		// Act
		body := string(src)

		// Assert
		if !strings.Contains(body, ", above)") || !strings.Contains(body, "p.awaitLaneEmpty(") || strings.Contains(body, "p.lock(p.lanePath(above)") {
			t.Fatalf("%s waits out a better rank by hand; use awaitLaneEmpty", file)
		}
	}
}

func TestTakeNEndsWhenTheRunIsCut(t *testing.T) {
	cases := []struct {
		name string
		// block makes the taker of rank 2 wait, and answers what ends it.
		block func(t *testing.T, p Pool) *os.File
	}{
		{name: "waiting for a seat", block: func(t *testing.T, p Pool) *os.File { return hold(t, p, 1) }},
		{name: "waiting for the gatherer ahead", block: func(t *testing.T, p Pool) *os.File {
			return locked(t, p.AwaitTurnstile())
		}},
		{name: "waiting behind a higher rank", block: func(t *testing.T, p Pool) *os.File {
			higher, err := p.lock(p.lanePath(1), syscall.LOCK_SH)
			if err != nil {
				t.Fatal(err)
			}
			return higher
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "core", N: 2, What: "test"}
			blocker := tc.block(t, p)
			cut, waiting, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
			go func() {
				held, err := p.TakeN(cut, 2, 2, func() { close(waiting) })
				done <- errors.Join(err, held.Release())
			}()
			<-waiting

			// Act
			close(cut)
			err := <-done

			// Assert: it holds nobody back, and whatever its abandoned wait
			// wins later goes back.
			if !errors.Is(err, ErrCut) {
				t.Fatalf("TakeN = %v; want ErrCut", err)
			}
			if held, err := p.Waiting(2); err != nil || held {
				t.Fatalf("the cut taker's lane is held = %v, %v; want it let go", held, err)
			}
			if err := blocker.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := p.TakeN(nil, 2, 2, func() {})
			if err != nil {
				t.Fatalf("the next taker = %v; want both seats", err)
			}
			if err := next.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestTakeNTakesNoFreeSeatForACutRun(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "core", N: 1, What: "test"}
	cut := make(chan struct{})
	close(cut)

	// Act
	held, err := p.TakeN(cut, 1, 0, func() { t.Fatal("a cut taker must not wait") })

	// Assert
	if !errors.Is(err, ErrCut) || held != nil {
		t.Fatalf("TakeN = %v, %v; want ErrCut and no seat", held, err)
	}
	if !free(t, p, 0) {
		t.Fatal("the seat was taken for a run already cut")
	}
}

func TestOnlyCutTellsACutFromAFailureBesideIt(t *testing.T) {
	cut := Pool{What: "test"}.cutShort()
	refused := errors.New("refused")
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "the cut", err: ErrCut, want: true},
		{name: "the cut, wrapped", err: fmt.Errorf("hold: %w", cut), want: true},
		{name: "joined with nothing", err: errors.Join(cut, nil), want: true},
		{name: "joined with a failure", err: fmt.Errorf("hold: %w", errors.Join(cut, refused))},
		{name: "a failure alone", err: refused},
		{name: "no error", err: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act and assert
			if got := OnlyCut(tc.err); got != tc.want {
				t.Fatalf("OnlyCut(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestBesideCutIsWhatElseAnErrorSays(t *testing.T) {
	cut := Pool{What: "test"}.cutShort()
	refused, wrapped := errors.New("refused"), fmt.Errorf("hold: %w", errors.Join(cut, errors.New("refused")))
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "no error", err: nil},
		{name: "the cut", err: cut},
		{name: "a failure alone", err: refused, want: "refused"},
		{name: "a failure joined to the cut", err: errors.Join(cut, refused), want: "refused"},
		{name: "a failure joined deeper", err: errors.Join(errors.Join(cut, refused), errors.New("leave")), want: "refused\nleave"},
		{name: "a wrap that says both keeps both", err: wrapped, want: wrapped.Error()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got := BesideCut(tc.err)

			// Assert
			if (got == nil) != (tc.want == "") || got != nil && got.Error() != tc.want {
				t.Fatalf("BesideCut(%v) = %v, want %q", tc.err, got, tc.want)
			}
		})
	}
}

func TestAfterCutAnswersForWhatCameBeforeIt(t *testing.T) {
	p := Pool{Dir: t.TempDir(), Prefix: "seat", N: 1, What: "test"}
	refused := errors.New("refused")
	tests := []struct {
		name string
		// before is what the wait had answered by the cut, nil for nothing.
		before       func(t *testing.T) *Locked
		wantAnswered bool
		wantErr      error
	}{
		{name: "nothing yet", before: func(*testing.T) *Locked { return nil }},
		{name: "a failure", before: func(*testing.T) *Locked { return &Locked{Err: refused} }, wantAnswered: true, wantErr: refused},
		{name: "the lock", before: func(t *testing.T) *Locked { return &Locked{File: hold(t, p, 0)} }, wantAnswered: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			got := make(chan Locked, 1)
			if w := tc.before(t); w != nil {
				got <- *w
			}

			// Act
			answered, err := p.afterCut(got)

			// Assert
			if answered != tc.wantAnswered || !errors.Is(err, ErrCut) {
				t.Fatalf("afterCut = %v, %v; want %v and ErrCut", answered, err, tc.wantAnswered)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) || OnlyCut(err) != (tc.wantErr == nil) {
				t.Fatalf("afterCut = %v; want the failure %v beside the cut, and no other", err, tc.wantErr)
			}
			if !free(t, p, 0) {
				t.Fatal("the lock won before the cut was not given back")
			}
		})
	}
}

func TestBesideIsWhatAnErrorSaysBesideItsTarget(t *testing.T) {
	// Arrange
	target, other := errors.New("the governor is on"), errors.New("refused")

	// Act
	alone, beside, cut := Beside(fmt.Errorf("ask: %w", target), target), Beside(errors.Join(target, other), target), Beside(ErrCut, target)

	// Assert
	if alone != nil || beside == nil || beside.Error() != "refused" || !errors.Is(cut, ErrCut) {
		t.Fatalf("Beside = %v, %v and %v; want nothing, the failure and the cut", alone, beside, cut)
	}
}
