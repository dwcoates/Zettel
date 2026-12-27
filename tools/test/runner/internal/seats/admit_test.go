package seats

import (
	"errors"
	"os"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

// recheckEvery is the recheck of every admission here, on a clock that stands
// still unless its test moves it.
const recheckEvery = 10 * time.Second

// admitAll is an admission that always admits and must never wait.
func admitAll(t *testing.T, me Holder) Admission {
	return Admission{
		Me:      me,
		Check:   func([]Holder, *Holder) (Why, error) { return Granted, nil },
		Waiting: func(w Wait) error { t.Fatalf("an admitting taker waited: %+v", w); return nil },
		Recheck: recheckEvery,
		Clock:   clocktest.NewFake(t, time.Time{}),
	}
}

// admitted takes a seat of p for me at once and lets the next taker ask, as
// another run would.
func admitted(t *testing.T, p Pool, me Holder) *Seat {
	t.Helper()
	s, err := p.Admit(admitAll(t, me))
	if err != nil {
		t.Fatalf("admit %+v: %v", me, err)
	}
	if err := s.LetNext(); err != nil {
		t.Fatal(err)
	}
	return s
}

// taken is one Admit's answer.
type taken struct {
	s   *Seat
	err error
}

// admitAsync runs Admit in a goroutine, answering on the channel returned.
func admitAsync(p Pool, a Admission) <-chan taken {
	done := make(chan taken, 1)
	go func() {
		s, err := p.Admit(a)
		done <- taken{s, err}
	}()
	return done
}

var (
	gate   = Holder{Pid: 101, Workspace: "gate-ws", Rank: 10, Size: 4096}
	runA   = Holder{Pid: 202, Workspace: "fix-footer", Rank: 19, Size: 4096}
	byHand = Holder{Pid: 303, Rank: 19, Size: 4096}
)

func TestAdmitTakesAFreeSeatAtOnceAndNamesItsHolder(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 2, What: "test"}
	first := admitted(t, p, runA)
	defer first.Release()
	var checked []Holder

	// Act: the next taker's check sees the first holder, named.
	a := admitAll(t, byHand)
	a.Check = func(held []Holder, _ *Holder) (Why, error) { checked = held; return Granted, nil }
	second, err := p.Admit(a)

	// Assert
	if err != nil || second.Index != 1 {
		t.Fatalf("Admit = %+v, %v; want seat 1", second, err)
	}
	defer second.Release()
	if !reflect.DeepEqual(checked, []Holder{runA}) || !reflect.DeepEqual(second.Held, []Holder{runA}) {
		t.Fatalf("the check saw %+v and the seat names %+v; want the first holder %+v", checked, second.Held, runA)
	}
}

func TestAdmitRefusesWhatItCannotRun(t *testing.T) {
	cases := []struct {
		name string
		n    int
		edit func(*Admission)
		want string
	}{
		{name: "an empty pool", n: 0, edit: func(*Admission) {}, want: "has 0 seats"},
		{name: "a negative rank", n: 1, edit: func(a *Admission) { a.Me.Rank = -1 }, want: "a rank is zero or more"},
		{name: "no check", n: 1, edit: func(a *Admission) { a.Check = nil }, want: "needs its Check, Waiting and Recheck"},
		{name: "no recheck", n: 1, edit: func(a *Admission) { a.Recheck = 0 }, want: "needs its Check, Waiting and Recheck"},
		{name: "a negative recheck", n: 1, edit: func(a *Admission) { a.Recheck = -1 }, want: "needs its Check, Waiting and Recheck"},
		{name: "no clock", n: 1, edit: func(a *Admission) { a.Clock = nil }, want: "and the Clock it rechecks on"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: tc.n, What: "test"}
			a := admitAll(t, runA)
			tc.edit(&a)

			// Act
			s, err := p.Admit(a)

			// Assert
			if err == nil || s != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Admit = %v, %v; want it refused with %q", s, err, tc.want)
			}
		})
	}
}

func TestAdmitSurfacesTheChecksFailure(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	a := admitAll(t, runA)
	a.Check = func([]Holder, *Holder) (Why, error) { return Refused, errors.New("the memory read failed") }
	a.Waiting = func(Wait) error { return nil }

	// Act
	s, err := p.Admit(a)

	// Assert
	if err == nil || s != nil || !strings.Contains(err.Error(), "the memory read failed") {
		t.Fatalf("Admit = %v, %v; want the check's failure", s, err)
	}
	if held, _ := p.Held(0); held {
		t.Fatal("the refused taker kept the seat")
	}
}

func TestAdmitEndsTheWaitOnWaitingsFailure(t *testing.T) {
	// Arrange: the only seat is held, and the wait cannot be stated.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	other := admitted(t, p, runA)
	defer other.Release()
	a := admitAll(t, gate)
	a.Waiting = func(Wait) error { return errors.New("the memory read failed") }

	// Act
	s, err := p.Admit(a)

	// Assert
	if err == nil || s != nil || !strings.Contains(err.Error(), "the memory read failed") {
		t.Fatalf("Admit = %v, %v; want the wait's failure", s, err)
	}
}

func TestAdmitRefusesAHeldSeatWhoseRecordDoesNotRead(t *testing.T) {
	// Arrange: a seat held by a taker that never named itself.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	f, err := p.TryTake(0)
	if err != nil || f == nil {
		t.Fatalf("hold seat 0: %v", err)
	}
	defer f.Close()

	// Act
	s, err := p.Admit(admitAll(t, runA))

	// Assert
	if err == nil || s != nil || !strings.Contains(err.Error(), "its holder's record") {
		t.Fatalf("Admit = %v, %v; want the unreadable record refused", s, err)
	}
}

func TestAdmitWaitsAndWakes(t *testing.T) {
	cases := []struct {
		name string
		// n is the pool's size; the other run holds seat 0.
		n int
		// first is what the check answers until it is asked again.
		first   Why
		wantWhy Why
		// wake is how the wait ends: the other run lets its seat go, or the
		// recheck fires.
		wake string
	}{
		{name: "a full pool wakes when the holder lets go", n: 1, wantWhy: Full, wake: "release"},
		{name: "a taker the held seats leave no room for wakes when a holder lets go", n: 2, first: Full, wantWhy: Full, wake: "release"},
		{name: "a taker the held seats leave no room for wakes on the recheck", n: 2, first: Full, wantWhy: Full, wake: "recheck"},
		{name: "a refused taker wakes when a holder lets go", n: 2, first: Refused, wantWhy: Refused, wake: "release"},
		{name: "a refused taker wakes on the recheck", n: 2, first: Refused, wantWhy: Refused, wake: "recheck"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: tc.n, What: "test"}
			other := admitted(t, p, runA)
			defer other.Release()
			waits := make(chan Wait, 4)
			clk := clocktest.NewFake(t, time.Time{})
			asked := 0
			a := Admission{
				Me: gate,
				Check: func([]Holder, *Holder) (Why, error) {
					if asked++; asked == 1 {
						return tc.first, nil
					}
					return Granted, nil
				},
				Waiting: func(w Wait) error { waits <- w; return nil },
				Recheck: recheckEvery,
				Clock:   clk,
			}

			// Act
			done := admitAsync(p, a)
			w := <-waits
			if tc.wake == "release" {
				if err := other.Release(); err != nil {
					t.Fatal(err)
				}
			} else {
				clk.AwaitArmed(recheckEvery)
				clk.Advance(recheckEvery)
			}
			got := <-done

			// Assert
			if w.Why != tc.wantWhy || !reflect.DeepEqual(w.Held, []Holder{runA}) {
				t.Fatalf("the wait was %+v; want %v behind %+v", w, tc.wantWhy, runA)
			}
			if got.err != nil {
				t.Fatalf("Admit after the wake = %v", got.err)
			}
			if armed := clk.Armed(); len(armed) != 0 {
				t.Fatalf("rechecks of %v still stand once the seat is taken, want each ended or stopped", armed)
			}
			if err := got.s.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAdmitWaitsForABetterRankWaiting(t *testing.T) {
	// Arrange: a better-ranked taker (rank 10) waits, holding its lane.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	better, err := p.lock(p.lanePath(10), syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	waits := make(chan Wait, 1)
	a := admitAll(t, runA)
	a.Waiting = func(w Wait) error { waits <- w; return nil }

	// Act: the rank-19 taker finds a free seat, and still waits.
	done := admitAsync(p, a)
	w := <-waits
	stillFree := true
	if held, _ := p.Held(0); held {
		stillFree = false
	}
	if err := better.Close(); err != nil {
		t.Fatal(err)
	}
	got := <-done

	// Assert
	if w.Why != Outranked || !stillFree {
		t.Fatalf("the wait was %+v with the seat free %v; want outranked, the seat left free", w, stillFree)
	}
	if got.err != nil {
		t.Fatalf("Admit after the better rank left = %v", got.err)
	}
	if err := got.s.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitIgnoresAWorseRankWaiting(t *testing.T) {
	// Arrange: a worse-ranked taker (rank 19) waits.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	worse, err := p.lock(p.lanePath(19), syscall.LOCK_SH)
	if err != nil {
		t.Fatal(err)
	}
	defer worse.Close()

	// Act: the gate (rank 10) takes the seat at once.
	s, err := p.Admit(admitAll(t, gate))

	// Assert
	if err != nil {
		t.Fatalf("Admit = %v; want the seat at once", err)
	}
	if err := s.Release(); err != nil {
		t.Fatal(err)
	}
}

// A pool whose seats differ in size: a large taker waits for the held one to
// leave it room, and a small one that would fit at once asks after it.
func TestAdmitSeatsNoTakerPastTheHeadOfItsRanksLine(t *testing.T) {
	// Arrange: a held seat leaves room for the small taker, not the large.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 4, What: "test"}
	held := admitted(t, p, Holder{Pid: 1, Rank: 19, Size: 8})
	taker := func(pid, size int, waits chan Wait) Admission {
		return Admission{
			Me: Holder{Pid: pid, Rank: 19, Size: size},
			Check: func(held []Holder, _ *Holder) (Why, error) {
				total := size
				for _, h := range held {
					total += h.Size
				}
				if total > 10 {
					return Full, nil
				}
				return Granted, nil
			},
			Waiting: func(w Wait) error { waits <- w; return nil },
			Recheck: recheckEvery,
			Clock:   clocktest.NewFake(t, time.Time{}),
		}
	}
	largeWaits, smallWaits := make(chan Wait, 4), make(chan Wait, 4)
	large := admitAsync(p, taker(2, 8, largeWaits))
	first := <-largeWaits

	// Act: the small taker asks while the large one waits, then the held seat
	// goes, and the large one lets the next ask once it is seated.
	small := admitAsync(p, taker(3, 2, smallWaits))
	var second Wait
	select {
	case second = <-smallWaits:
	case got := <-small:
		t.Fatalf("the small taker = %+v, %v; want it to wait in line", got.s, got.err)
	}
	if err := held.Release(); err != nil {
		t.Fatal(err)
	}
	gotLarge := <-large
	if gotLarge.err != nil {
		t.Fatal(gotLarge.err)
	}
	if err := gotLarge.s.LetNext(); err != nil {
		t.Fatal(err)
	}
	gotSmall := <-small

	// Assert
	if first.Why != Full || second.Why != InLine {
		t.Fatalf("the large taker waited %v and the small one %v; want Full, then InLine", first.Why, second.Why)
	}
	if gotSmall.err != nil || !reflect.DeepEqual(gotSmall.s.Held, []Holder{{Pid: 2, Rank: 19, Size: 8}}) {
		t.Fatalf("the small taker = %+v, %v; want it seated beside the large one", gotSmall.s, gotSmall.err)
	}
	if err := errors.Join(gotSmall.s.Release(), gotLarge.s.Release()); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitIgnoresTheLineOfAnotherRank(t *testing.T) {
	// Arrange: a rank-19 taker holds its rank's line.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	other := inLine(t, p, runA)
	defer other.leave()

	// Act: admitted fails the test if the gate (rank 10) waits at all.
	s := admitted(t, p, gate)

	// Assert
	if err := s.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestATakerCutInLineLeavesIt(t *testing.T) {
	// Arrange: an earlier taker holds the line, and this one is cut behind it.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	earlier := inLine(t, p, gate)
	cut := make(chan struct{})
	a := admitAll(t, gate)
	a.Cut = cut
	a.Waiting = func(Wait) error { close(cut); return nil }
	if _, err := p.Admit(a); !errors.Is(err, ErrCut) {
		t.Fatalf("Admit = %v; want the cut", err)
	}

	// Act
	if err := earlier.leave(); err != nil {
		t.Fatal(err)
	}

	// Assert: this blocks for good if the abandoned wait keeps the line.
	next := admitAll(t, gate)
	next.Waiting = func(Wait) error { return nil }
	s, err := p.Admit(next)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestAdmitRefusesACheckAnswerNothingWouldEnd(t *testing.T) {
	cases := []struct {
		name   string
		answer Why
	}{
		{name: "full with no seat held", answer: Full},
		{name: "in line, which is Admit's to say", answer: InLine},
		{name: "outranked, which is Admit's to say", answer: Outranked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
			a := admitAll(t, gate)
			a.Check = func([]Holder, *Holder) (Why, error) { return tc.answer, nil }

			// Act
			s, err := p.Admit(a)

			// Assert
			if err == nil || s != nil || !strings.Contains(err.Error(), "admission check answered") {
				t.Fatalf("Admit = %v, %v; want the answer refused", s, err)
			}
		})
	}
}

func TestAWaitInLineThatCannotBeStatedEnds(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	earlier := inLine(t, p, gate)
	defer earlier.leave()
	a := admitAll(t, gate)
	a.Waiting = func(Wait) error { return errors.New("the memory read failed") }

	// Act
	s, err := p.Admit(a)

	// Assert
	if err == nil || s != nil || !strings.Contains(err.Error(), "the memory read failed") {
		t.Fatalf("Admit = %v, %v; want the wait's failure", s, err)
	}
}

func TestTheLineIsLetGoOnEveryWayOut(t *testing.T) {
	cases := []struct {
		name string
		out  func(*testing.T, Pool)
	}{
		{name: "the holder lets the next one ask", out: func(t *testing.T, p Pool) {
			s, err := p.Admit(admitAll(t, gate))
			if err != nil {
				t.Fatal(err)
			}
			if err := errors.Join(s.LetNext(), s.LetNext()); err != nil {
				t.Fatalf("LetNext, twice = %v; want it to be harmless", err)
			}
		}},
		{name: "the holder releases without having let anyone ask", out: func(t *testing.T, p Pool) {
			s, err := p.Admit(admitAll(t, gate))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Release(); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "the run is cut as it waits for room", out: func(t *testing.T, p Pool) {
			held := admitted(t, p, runA)
			defer held.Release()
			cut := make(chan struct{})
			a := admitAll(t, gate)
			a.Cut = cut
			a.Check = func([]Holder, *Holder) (Why, error) { return Full, nil }
			a.Waiting = func(Wait) error { close(cut); return nil }
			if _, err := p.Admit(a); !errors.Is(err, ErrCut) {
				t.Fatalf("Admit = %v; want the cut", err)
			}
		}},
		{name: "the wait for room cannot be stated", out: func(t *testing.T, p Pool) {
			a := admitAll(t, gate)
			a.Check = func([]Holder, *Holder) (Why, error) { return Refused, nil }
			a.Waiting = func(Wait) error { return errors.New("boom") }
			if _, err := p.Admit(a); err == nil {
				t.Fatal("Admit passed a wait it could not state")
			}
		}},
		{name: "the check fails", out: func(t *testing.T, p Pool) {
			a := admitAll(t, gate)
			a.Check = func([]Holder, *Holder) (Why, error) { return Refused, errors.New("boom") }
			if _, err := p.Admit(a); err == nil {
				t.Fatal("Admit passed a failed check")
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 2, What: "test"}

			// Act
			tc.out(t, p)

			// Assert
			if left := ticketFiles(t, p); len(left) > 0 {
				t.Fatalf("the rank's line still holds %v", left)
			}
		})
	}
}

func TestReleaseFreesTheSeatAndItsWatch(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	s := admitted(t, p, runA)

	// Act
	err := s.Release()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if held, _ := p.Held(0); held {
		t.Fatal("the seat is still held after Release")
	}
	watch, err := p.lock(p.watchPath(0), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		t.Fatalf("the watch is still held after Release: %v", err)
	}
	watch.Close()
}

func TestParseHolder(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		want    Holder
		wantErr bool
	}{
		{name: "a workspace's run", raw: "pid=7\nworkspace=\"a b\"\nrank=10\nsize=4096\n", want: Holder{Pid: 7, Workspace: "a b", Rank: 10, Size: 4096}},
		{name: "a run started by hand", raw: "pid=7\nworkspace=\"\"\nrank=19\nsize=4096\n", want: Holder{Pid: 7, Rank: 19, Size: 4096}},
		{name: "an empty record", raw: "", wantErr: true},
		{name: "a missing field", raw: "pid=7\nrank=10\nsize=4096\n", wantErr: true},
		{name: "an unknown line", raw: "pid=7\nworkspace=\"a\"\nrank=10\nsize=4096\ncolor=red\n", wantErr: true},
		{name: "a run that states its end", raw: "pid=7\nworkspace=\"\"\nrank=19\nsize=4096\nends=12\n", want: Holder{Pid: 7, Rank: 19, Size: 4096, Ends: 12}},
		{name: "an end that does not read", raw: "pid=7\nworkspace=\"\"\nrank=19\nsize=4096\nends=soon\n", wantErr: true},
		{name: "an end in place of a missing size", raw: "pid=7\nworkspace=\"\"\nrank=19\nends=12\n", wantErr: true},
		{name: "a field that does not read", raw: "pid=x\nworkspace=\"a\"\nrank=10\nsize=4096\n", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := parseHolder(tc.raw)

			// Assert
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("parseHolder(%q) = %+v, %v; want %+v, error %v", tc.raw, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestACutTakerStopsWaitingAndTakesNoSeat(t *testing.T) {
	cases := []struct {
		name string
		// n is the pool's size; the other run holds seat 0.
		n int
		// check is the check's answer on the free seat.
		check Why
		// outranked puts a better-ranked taker in its lane.
		outranked bool
		// inLine puts an earlier taker of the same rank in its line.
		inLine bool
		want   Why
	}{
		{name: "behind a full pool", n: 1, want: Full},
		{name: "refused for the check", n: 2, check: Refused, want: Refused},
		{name: "with no room beside the held seats", n: 2, check: Full, want: Full},
		{name: "in line behind its own rank", n: 2, inLine: true, want: InLine},
		{name: "behind a better rank", n: 2, outranked: true, want: Outranked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: tc.n, What: "test"}
			other := admitted(t, p, runA)
			defer other.Release()
			if tc.outranked {
				better, err := p.lock(p.lanePath(0), syscall.LOCK_SH)
				if err != nil {
					t.Fatal(err)
				}
				defer better.Close()
			}
			if tc.inLine {
				defer inLine(t, p, gate).leave()
			}
			cut := make(chan struct{})
			waits := make(chan Wait, 1)
			a := Admission{
				Me:      gate,
				Check:   func([]Holder, *Holder) (Why, error) { return tc.check, nil },
				Waiting: func(w Wait) error { waits <- w; return nil },
				Recheck: recheckEvery,
				Clock:   clocktest.NewFake(t, time.Time{}),
				Cut:     cut,
			}

			// Act
			done := admitAsync(p, a)
			w := <-waits
			close(cut)
			got := <-done

			// Assert
			if w.Why != tc.want {
				t.Fatalf("the wait was %v, want %v", w.Why, tc.want)
			}
			if !errors.Is(got.err, ErrCut) || got.s != nil {
				t.Fatalf("Admit = %v, %v; want the cut and no seat", got.s, got.err)
			}
		})
	}
}

func TestAdmitTakesNoFreeSeatForACutRun(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	cut := make(chan struct{})
	close(cut)
	a := admitAll(t, gate)
	a.Cut = cut

	// Act
	s, err := p.Admit(a)

	// Assert
	if !errors.Is(err, ErrCut) || s != nil {
		t.Fatalf("Admit = %v, %v; want the cut and no seat", s, err)
	}
	if !free(t, p, 0) || len(ticketFiles(t, p)) > 0 {
		t.Fatal("the cut run kept a seat or its place in line")
	}
}

func TestAdmitWakesWhenWhatItAsksForChanged(t *testing.T) {
	// Arrange: a refused taker, beside a held seat that stays held.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 2, What: "test"}
	other := admitted(t, p, runA)
	defer other.Release()
	waits, wake := make(chan Wait), make(chan struct{})
	asked := 0
	a := admitAll(t, gate)
	a.Check = func([]Holder, *Holder) (Why, error) {
		if asked++; asked == 1 {
			return Refused, nil
		}
		return Granted, nil
	}
	a.Waiting = func(w Wait) error { waits <- w; return nil }
	a.Wake = wake

	// Act
	done := admitAsync(p, a)
	<-waits
	wake <- struct{}{}
	got := <-done

	// Assert
	if got.err != nil || asked != 2 {
		t.Fatalf("Admit after the wake = %v, having asked %d times; want the seat at the second", got.err, asked)
	}
	if err := got.s.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestACheckCompletesTheTakersRecord(t *testing.T) {
	// Arrange: a taker that learns its size and its end only as it is granted.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 2, What: "test"}
	a := admitAll(t, Holder{Pid: 7, Rank: 19})
	a.Check = func(_ []Holder, me *Holder) (Why, error) {
		me.Size, me.Ends = 2500, 1798243200123
		return Granted, nil
	}

	// Act
	s, err := p.Admit(a)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	defer s.Release()
	want := Holder{Pid: 7, Rank: 19, Size: 2500, Ends: 1798243200123}
	if got := surveyHeld(t, p); len(got) != 1 || got[0] != want {
		t.Fatalf("the seat names %+v, want %+v", got, want)
	}
}

// surveyHeld is every held seat's holder as a taker's admission check reads it.
func surveyHeld(t *testing.T, p Pool) []Holder {
	t.Helper()
	free, held, err := p.survey()
	if err != nil {
		t.Fatalf("survey: %v", err)
	}
	if free != nil {
		free.f.Close()
	}
	out, _ := holders(held)
	return out
}

func TestAHolderReadsAsHavingTakenWhatItPublished(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 2, What: "test"}
	s := admitted(t, p, runA)
	defer s.Release()

	// Act
	err := s.Publish(1536)

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if got := surveyHeld(t, p); len(got) != 1 || got[0].Used != 1536 {
		t.Fatalf("held = %+v, want runA having taken 1536", got)
	}
}

func TestAHolderThatPublishedNothingReadsAsHavingTakenNothing(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	s := admitted(t, p, runA)
	defer s.Release()

	// Act
	got := surveyHeld(t, p)

	// Assert
	if len(got) != 1 || got[0].Used != 0 {
		t.Fatalf("held = %+v, want runA having taken nothing", got)
	}
}

func TestALastHoldersUsedFileIsNotReadAsTheNewHolders(t *testing.T) {
	// Arrange: a last holder's used file the kernel's release left behind.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	if err := os.WriteFile(p.usedPath(0), []byte("pid=999\nused=4000\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := admitted(t, p, runA)
	defer s.Release()

	// Act
	got := surveyHeld(t, p)

	// Assert
	if len(got) != 1 || got[0].Used != 0 {
		t.Fatalf("held = %+v, want runA having taken nothing", got)
	}
}

func TestAUsedFileThatDoesNotReadFailsTheSurvey(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	s := admitted(t, p, runA)
	defer s.Release()
	if err := os.WriteFile(p.usedPath(0), []byte("garbage"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Act
	_, _, err := p.survey()

	// Assert
	if err == nil || !strings.Contains(err.Error(), "used file") {
		t.Fatalf("survey err = %v, want the unreadable used file named", err)
	}
}

func TestReleaseRemovesTheSeatsUsedFile(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	s := admitted(t, p, runA)
	if err := s.Publish(10); err != nil {
		t.Fatal(err)
	}

	// Act
	err := s.Release()

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p.usedPath(0)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("used file stat = %v, want it removed", err)
	}
}

// placed takes a seat of p for me from place at once.
func placed(t *testing.T, place *Place, p Pool, me Holder) *Seat {
	t.Helper()
	s, err := place.Admit(p, admitAll(t, me))
	if err != nil {
		t.Fatalf("admit %+v from its place: %v", me, err)
	}
	return s
}

func TestAPlaceHoldsOthersBackBetweenItsAsks(t *testing.T) {
	cases := []struct {
		name string
		// other is the taker held back, why how it is, and leave what ends it.
		other Holder
		why   Why
		leave func(*Place) error
	}{
		{name: "a worse rank, until the place leaves", other: runA, why: Outranked,
			leave: func(l *Place) error { return errors.Join(l.LetNext(), l.Leave()) }},
		{name: "its own rank, until it lets the next one ask", other: Holder{Pid: 404, Rank: gate.Rank}, why: InLine,
			leave: (*Place).LetNext},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the place took a seat, and one is free.
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 3, What: "test"}
			var place Place
			defer func() {
				if err := place.Leave(); err != nil {
					t.Error(err)
				}
			}()
			defer placed(t, &place, p, gate).Release()
			waits := make(chan Wait, 1)
			a := admitAll(t, tc.other)
			a.Waiting = func(w Wait) error { waits <- w; return nil }
			done := admitAsync(p, a)
			w := <-waits

			// Act: the place takes another seat, then gives way.
			again := placed(t, &place, p, gate)
			defer again.Release()
			if err := tc.leave(&place); err != nil {
				t.Fatal(err)
			}
			got := <-done

			// Assert
			if got.err != nil || w.Why != tc.why {
				t.Fatalf("the other taker waited %+v and took %+v, %v; want it held back as %v", w, got.s, got.err, tc.why)
			}
			if again.Index != 1 || got.s.Index != 2 {
				t.Fatalf("the place took seat %d and the other %d; want the place first", again.Index, got.s.Index)
			}
			if err := got.s.Release(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAPlaceCutInLineHasNoTurnToKeep(t *testing.T) {
	// Arrange: another place of the rank has the turn, and the wait behind it
	// is cut.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 2, What: "test"}
	var first, second Place
	defer placed(t, &first, p, gate).Release()
	cut := make(chan struct{})
	a := admitAll(t, gate)
	a.Cut = cut
	a.Waiting = func(Wait) error { close(cut); return nil }

	// Act
	_, err := second.Admit(p, a)

	// Assert: its next ask would stand in line again, not at its head.
	if !errors.Is(err, ErrCut) || second.line != nil {
		t.Fatalf("Admit = %v with the turn %+v; want the cut and no turn", err, second.line)
	}
	if err := errors.Join(first.Leave(), second.Leave(), second.Leave()); err != nil {
		t.Fatalf("Leave, twice for one = %v; want it to be harmless", err)
	}
	if left := ticketFiles(t, p); len(left) > 0 {
		t.Fatalf("the rank's line still holds %v", left)
	}
}

func TestATakerOfOneSeatKeepsNoLane(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}

	// Act
	s, err := p.Admit(admitAll(t, gate))

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	defer s.Release()
	if waiting, err := p.Waiting(gate.Rank); err != nil || waiting {
		t.Fatalf("the seated taker's lane is held (%v, %v); want it let go", waiting, err)
	}
}
