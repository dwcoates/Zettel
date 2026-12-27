package seats

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/logging/clock/clocktest"
)

// inLine takes the next ticket of me's rank, as another run would.
func inLine(t *testing.T, p Pool, me Holder) *ticket {
	t.Helper()
	line, err := p.joinLine(me)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

// ticketFiles is every ticket file of the pool.
func ticketFiles(t *testing.T, p Pool) []string {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(p.Dir, p.Prefix+".ticket-*"))
	if err != nil {
		t.Fatal(err)
	}
	return files
}

// abandoned leaves a ticket the way a run that died does: its file stays, and
// nobody holds it.
func abandoned(t *testing.T, line *ticket) {
	t.Helper()
	if err := line.f.Close(); err != nil {
		t.Fatal(err)
	}
}

// queued is one taker waiting in line behind others.
type queued struct {
	done <-chan taken
	cut  chan struct{}
}

// queueUp starts a taker of rank 19 and answers once it stands in line.
func queueUp(t *testing.T, p Pool, pid int) queued {
	t.Helper()
	waits := make(chan Wait, 4)
	q := queued{cut: make(chan struct{})}
	q.done = admitAsync(p, Admission{
		Me:      Holder{Pid: pid, Rank: 19},
		Check:   func([]Holder, *Holder) (Why, error) { return Granted, nil },
		Waiting: func(w Wait) error { waits <- w; return nil },
		Recheck: recheckEvery,
		Clock:   clocktest.NewFake(t, time.Time{}),
		Cut:     q.cut,
	})
	select {
	case w := <-waits:
		if w.Why != InLine {
			t.Fatalf("taker %d waits as %v; want InLine", pid, w.Why)
		}
	case got := <-q.done:
		t.Fatalf("taker %d = %+v, %v; want it to wait in line", pid, got.s, got.err)
	}
	return q
}

func TestALineMovesInTheOrderItsTakersCame(t *testing.T) {
	cases := []struct {
		name string
		// disturb changes the line of takers 1, 2 and 3 as they wait.
		disturb func(*testing.T, []queued)
		want    []int
	}{
		{name: "every taker stays", disturb: func(*testing.T, []queued) {}, want: []int{1, 2, 3}},
		{name: "the middle taker is cut", disturb: func(t *testing.T, line []queued) {
			close(line[1].cut)
			if got := <-line[1].done; !errors.Is(got.err, ErrCut) {
				t.Fatalf("the cut taker = %+v, %v; want ErrCut", got.s, got.err)
			}
		}, want: []int{1, 3}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: an earlier taker heads the line, and three come after it.
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 4, What: "test"}
			head := inLine(t, p, runA)
			var line []queued
			for pid := 1; pid <= 3; pid++ {
				line = append(line, queueUp(t, p, pid))
			}
			tc.disturb(t, line)

			// Act: the head leaves, and each taker seated lets the next one ask.
			if err := head.leave(); err != nil {
				t.Fatal(err)
			}
			var got []int
			for range tc.want {
				var seated taken
				select {
				case seated = <-line[0].done:
				case seated = <-line[1].done:
				case seated = <-line[2].done:
				}
				if seated.err != nil {
					t.Fatal(seated.err)
				}
				defer seated.s.Release()
				got = append(got, seated.s.pid)
				if err := seated.s.LetNext(); err != nil {
					t.Fatal(err)
				}
			}

			// Assert
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("seated in the order %v; want %v", got, tc.want)
			}
		})
	}
}

func TestAWaitingTakerSaysHowManyStandBeforeIt(t *testing.T) {
	// Arrange: two tickets stand before the taker's.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	first, second := inLine(t, p, runA), inLine(t, p, runA)
	waits := make(chan Wait, 4)
	a := admitAll(t, runA)
	a.Waiting = func(w Wait) error { waits <- w; return nil }

	// Act: they leave one by one.
	done := admitAsync(p, a)
	both := <-waits
	if err := first.leave(); err != nil {
		t.Fatal(err)
	}
	one := <-waits
	if err := second.leave(); err != nil {
		t.Fatal(err)
	}
	seated := <-done

	// Assert
	if both.Why != InLine || both.Ahead != 2 || one.Why != InLine || one.Ahead != 1 || len(waits) > 0 {
		t.Fatalf("the waits were %+v, then %+v, with %d more; want two ahead, then one", both, one, len(waits))
	}
	if seated.err != nil {
		t.Fatal(seated.err)
	}
	if err := seated.s.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestATakerThatDiedInLineHoldsUpNobody(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	abandoned(t, inLine(t, p, runA))

	// Act: admitted fails the test if it waits at all.
	s := admitted(t, p, runA)

	// Assert
	if left := ticketFiles(t, p); len(left) > 0 {
		t.Fatalf("the dead taker's ticket is still there: %v", left)
	}
	if err := s.Release(); err != nil {
		t.Fatal(err)
	}
}

func TestATicketIsNumberedAfterEveryOneHeld(t *testing.T) {
	// Arrange: the first of two takers has left, so its number is free.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	first, second := inLine(t, p, runA), inLine(t, p, runA)
	defer second.leave()
	if err := first.leave(); err != nil {
		t.Fatal(err)
	}

	// Act
	third := inLine(t, p, runA)
	defer third.leave()

	// Assert
	if line, err := p.tickets(runA.Rank); err != nil || !slices.Equal(line, []int{second.n, third.n}) || third.n <= second.n {
		t.Fatalf("the line is %v (%v); want ticket %d, then %d", line, err, second.n, third.n)
	}
}

func TestATicketNamesItsHolder(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}

	// Act
	line := inLine(t, p, runA)
	defer line.leave()

	// Assert
	raw, err := os.ReadFile(line.f.Name())
	if err != nil {
		t.Fatal(err)
	}
	if got, err := parseHolder(string(raw)); err != nil || got != runA {
		t.Fatalf("the ticket names %+v (%v); want %+v", got, err, runA)
	}
}

func TestALineThatCannotBeReadFailsTheTaker(t *testing.T) {
	cases := []struct {
		name    string
		arrange func(*testing.T, Pool)
		want    string
	}{
		{name: "a file that is no ticket stands in it", arrange: func(t *testing.T, p Pool) {
			if err := os.WriteFile(filepath.Join(p.Dir, p.ticketPrefix(runA.Rank)+"x"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: "which is no ticket"},
		{name: "a ticket cannot be opened", arrange: func(t *testing.T, p Pool) {
			if err := os.Mkdir(p.ticketPath(runA.Rank, 0), 0o755); err != nil {
				t.Fatal(err)
			}
		}, want: "open the test seats' lock"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
			tc.arrange(t, p)

			// Act
			s, err := p.Admit(admitAll(t, runA))

			// Assert: nothing was taken.
			if err == nil || s != nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Admit = %v, %v; want an error naming %q", s, err, tc.want)
			}
			if held := surveyHeld(t, p); len(held) != 0 {
				t.Fatalf("seats held after the failure: %+v", held)
			}
		})
	}
}

func TestATakerWaitingOnOneThatDiesMovesUp(t *testing.T) {
	// Arrange: a taker waits behind one that is still alive.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	ahead := inLine(t, p, runA)
	behind := queueUp(t, p, 1)

	// Act
	abandoned(t, ahead)
	seated := <-behind.done

	// Assert
	if seated.err != nil {
		t.Fatal(seated.err)
	}
	if err := seated.s.Release(); err != nil {
		t.Fatal(err)
	}
}

// A reader of the line never meets a ticket half gone, since a taker leaves
// under the turnstile the reader holds.
func TestATakerLeavesTheLineOnlyWhileNobodyReadsIt(t *testing.T) {
	// Arrange: the turnstile is held, as a reader holds it.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	line := inLine(t, p, runA)
	turnstile, err := p.TryTurnstile()
	if err != nil || turnstile == nil {
		t.Fatalf("the turnstile is %v (%v); want it held", turnstile, err)
	}

	// Act
	left := make(chan error, 1)
	go func() { left <- line.leave() }()
	held, readErr := p.tickets(runA.Rank)
	if err := turnstile.Close(); err != nil {
		t.Fatal(err)
	}
	leaveErr := <-left

	// Assert
	if readErr != nil || !slices.Equal(held, []int{line.n}) || leaveErr != nil {
		t.Fatalf("the line read as %v (%v), and the taker left with %v; want its ticket still there", held, readErr, leaveErr)
	}
	if files := ticketFiles(t, p); len(files) > 0 {
		t.Fatalf("the ticket is still there after its taker left: %v", files)
	}
}

func TestATakerThatCannotReadTheTurnstileStillLeavesTheLine(t *testing.T) {
	// Arrange: the turnstile's path no longer opens.
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	line := inLine(t, p, runA)
	if err := os.Remove(p.turnstilePath()); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p.turnstilePath(), 0o755); err != nil {
		t.Fatal(err)
	}

	// Act
	err := line.leave()

	// Assert: the failure is said, and the ticket's lock is let go.
	if err == nil {
		t.Fatal("leave passed with no turnstile to take")
	}
	if held, heldErr := p.ticketHeld(runA.Rank, line.n); heldErr != nil || held {
		t.Fatalf("the ticket is held = %v (%v); want it let go", held, heldErr)
	}
}

func TestLeavingALineWhoseTicketIsGoneSaysSo(t *testing.T) {
	// Arrange
	p := Pool{Dir: t.TempDir(), Prefix: "ram", N: 1, What: "test"}
	line := inLine(t, p, runA)
	if err := os.Remove(line.f.Name()); err != nil {
		t.Fatal(err)
	}

	// Act
	err := line.leave()

	// Assert
	if !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(err.Error(), "leave the line: ") {
		t.Fatalf("leave = %v; want the line it could not leave and the missing ticket", err)
	}
}
