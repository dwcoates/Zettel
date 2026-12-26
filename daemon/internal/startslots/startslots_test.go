package startslots

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/ids"
)

// lineWatch answers a pool whose every lining is signalled on the channel.
func lineWatch(size int) (*Pool, chan struct{}) {
	p := New(size)
	lined := make(chan struct{}, 8)
	p.lined = func() { lined <- struct{}{} }
	return p, lined
}

func TestTryAcquire(t *testing.T) {
	tests := []struct {
		name     string
		size     int
		holders  []ids.WorkspaceID
		ask      ids.WorkspaceID
		wantOK   bool
		wantHeld int
	}{
		{name: "takes a free slot", size: 1, ask: "a", wantOK: true, wantHeld: 1},
		{name: "refuses when every slot is held", size: 1, holders: []ids.WorkspaceID{"a"}, ask: "b", wantOK: false, wantHeld: 1},
		{name: "answers a holder from the slot it holds", size: 1, holders: []ids.WorkspaceID{"a"}, ask: "a", wantOK: true, wantHeld: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			p := New(tt.size)
			for _, ws := range tt.holders {
				if _, ok := p.TryAcquire(ws); !ok {
					t.Fatalf("arrange: %s could not take a slot", ws)
				}
			}

			// Act.
			_, ok := p.TryAcquire(tt.ask)

			// Assert.
			if ok != tt.wantOK || p.held != tt.wantHeld {
				t.Fatalf("TryAcquire = %v with %d held, want %v with %d", ok, p.held, tt.wantOK, tt.wantHeld)
			}
		})
	}
}

func TestAHoldersAcquireIsAnsweredAtOnce(t *testing.T) {
	// Arrange.
	p := New(1)
	p.TryAcquire("a")

	// Act.
	_, err := p.Acquire(context.Background(), "a")

	// Assert.
	if err != nil || p.held != 1 {
		t.Fatalf("Acquire = %v with %d held, want the holder's own slot", err, p.held)
	}
}

func TestAnAcquireWaitsForARelease(t *testing.T) {
	// Arrange.
	p, lined := lineWatch(1)
	release, _ := p.TryAcquire("a")
	got := make(chan error, 1)
	go func() {
		_, err := p.Acquire(context.Background(), "b")
		got <- err
	}()
	<-lined

	// Act.
	release()

	// Assert.
	if err := <-got; err != nil || !p.Holds("b") {
		t.Fatalf("Acquire = %v, holds %v; want b to hold the released slot", err, p.Holds("b"))
	}
}

func TestAnAcquireWhoseContextEndsLeavesTheLine(t *testing.T) {
	// Arrange.
	p, lined := lineWatch(1)
	p.TryAcquire("a")
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := errors.New("stop")
	got := make(chan error, 1)
	go func() {
		_, err := p.Acquire(ctx, "b")
		got <- err
	}()
	<-lined

	// Act.
	cancel(stop)

	// Assert.
	if err := <-got; !errors.Is(err, stop) || p.Waiting() != 0 {
		t.Fatalf("Acquire = %v with %d waiting, want the context's cause and an empty line", err, p.Waiting())
	}
}

func TestNotify(t *testing.T) {
	tests := []struct {
		name string
		full bool
	}{
		{name: "is handed a released slot", full: true},
		{name: "is handed a free slot at once", full: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			p := New(1)
			var release Release
			if tt.full {
				release, _ = p.TryAcquire("a")
			}
			handed := make(chan Release, 1)

			// Act.
			p.Notify("b", func(r Release) { handed <- r })
			if release != nil {
				release()
			}

			// Assert.
			<-handed
			if !p.Holds("b") {
				t.Fatal("the notified workspace does not hold the slot it was handed")
			}
		})
	}
}

func TestNotifyDoesNotLineAWorkspaceTwice(t *testing.T) {
	// Arrange.
	p := New(1)
	p.TryAcquire("a")
	p.Notify("b", func(Release) {})

	// Act.
	again := p.Notify("b", func(Release) {})

	// Assert.
	if again || p.Waiting() != 1 {
		t.Fatalf("Notify again = %v with %d waiting, want b lined once", again, p.Waiting())
	}
}

func TestWithdrawTakesANotifyOutOfLine(t *testing.T) {
	// Arrange.
	p := New(1)
	p.TryAcquire("a")
	p.Notify("b", func(Release) {})

	// Act.
	withdrew := p.Withdraw("b")

	// Assert.
	if !withdrew || p.Waiting() != 0 {
		t.Fatalf("Withdraw = %v with %d waiting, want b out of line", withdrew, p.Waiting())
	}
}

func TestTheLongestWaiterIsServedFirst(t *testing.T) {
	// Arrange: b lines first, c second.
	p := New(1)
	release, _ := p.TryAcquire("a")
	handed := make(chan ids.WorkspaceID, 2)
	p.Notify("b", func(Release) { handed <- "b" })
	p.Notify("c", func(Release) { handed <- "c" })

	// Act.
	release()

	// Assert.
	if got := <-handed; got != "b" {
		t.Fatalf("the slot went to %s, want b, which waited longest", got)
	}
}

func TestAReleaseTwiceGivesBackOneSlot(t *testing.T) {
	// Arrange.
	p := New(2)
	release, _ := p.TryAcquire("a")
	p.TryAcquire("b")

	// Act.
	release()
	release()

	// Assert.
	if p.held != 1 {
		t.Fatalf("%d held after a double release, want 1", p.held)
	}
}

func TestTryAcquireDoesNotJumpTheLine(t *testing.T) {
	// Arrange: the one slot is handed to b, who waited, as a releases it.
	p := New(1)
	release, _ := p.TryAcquire("a")
	handed := make(chan Release, 1)
	p.Notify("b", func(r Release) { handed <- r })
	release()
	<-handed

	// Act.
	_, ok := p.TryAcquire("c")

	// Assert.
	if ok {
		t.Fatal("c took a slot the waiter b was handed")
	}
}

func TestThereAreAlwaysAtLeastTwoSlotsByDefault(t *testing.T) {
	// Act.
	got := DefaultSize()

	// Assert.
	if got < 2 {
		t.Fatalf("DefaultSize() = %d, want at least 2", got)
	}
}

func TestAnAcquireWhoseContextAlreadyEndedAnswersItsCause(t *testing.T) {
	// Arrange.
	p := New(1)
	p.TryAcquire("a")
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := errors.New("stop")
	cancel(stop)

	// Act.
	_, err := p.Acquire(ctx, "b")

	// Assert.
	if !errors.Is(err, stop) {
		t.Fatalf("Acquire = %v, want the context's cause", err)
	}
}

func TestAStepAsideLetsTheNextInLineStart(t *testing.T) {
	// Arrange.
	p, lined := lineWatch(1)
	p.TryAcquire("a")
	got := make(chan error, 1)
	go func() {
		_, err := p.Acquire(context.Background(), "b")
		got <- err
	}()
	<-lined

	// Act.
	stepped := p.StepAside("a")

	// Assert.
	if err := <-got; !stepped || err != nil || !p.Holds("b") || p.Holds("a") {
		t.Fatalf("StepAside = %v, b's Acquire = %v, a holds %v, b holds %v; want the slot to be b's", stepped, err, p.Holds("a"), p.Holds("b"))
	}
}

func TestAStepAsideThatHoldsNoSlotFreesNone(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(p *Pool)
	}{
		{name: "a workspace that never held one", arrange: func(*Pool) {}},
		{name: "a workspace already aside", arrange: func(p *Pool) { p.TryAcquire("a"); p.StepAside("a") }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			p := New(2)
			p.TryAcquire("other")
			tt.arrange(p)

			// Act.
			stepped := p.StepAside("a")

			// Assert.
			if stepped || p.held != 1 {
				t.Fatalf("StepAside = %v with %d held, want nothing freed beside the other's slot", stepped, p.held)
			}
		})
	}
}

func TestAStepBackTakesAFreeSlotAtOnce(t *testing.T) {
	// Arrange.
	p := New(1)
	p.TryAcquire("a")
	p.StepAside("a")

	// Act.
	err := p.StepBack(context.Background(), "a")

	// Assert.
	if err != nil || !p.Holds("a") || p.held != 1 {
		t.Fatalf("StepBack = %v, holds %v with %d held; want a's one slot back", err, p.Holds("a"), p.held)
	}
}

func TestAStepBackOfAWorkspaceNotAsideTakesNothing(t *testing.T) {
	tests := []struct {
		name     string
		arrange  func(p *Pool)
		wantHeld int
	}{
		{name: "one that holds its slot", arrange: func(p *Pool) { p.TryAcquire("a") }, wantHeld: 1},
		{name: "one that holds nothing", arrange: func(*Pool) {}, wantHeld: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			p := New(2)
			tt.arrange(p)

			// Act.
			err := p.StepBack(context.Background(), "a")

			// Assert.
			if err != nil || p.held != tt.wantHeld {
				t.Fatalf("StepBack = %v with %d held, want %d", err, p.held, tt.wantHeld)
			}
		})
	}
}

func TestAStepBackIsServedBeforeTheLine(t *testing.T) {
	// Arrange: b took a's slot, and c waits for one when a steps back.
	p, lined := lineWatch(1)
	p.TryAcquire("a")
	p.StepAside("a")
	releaseB, _ := p.TryAcquire("b")
	p.Notify("c", func(Release) {})
	got := make(chan error, 1)
	go func() { got <- p.StepBack(context.Background(), "a") }()
	<-lined

	// Act.
	releaseB()

	// Assert.
	if err := <-got; err != nil || !p.Holds("a") || p.Waiting() != 1 {
		t.Fatalf("StepBack = %v, a holds %v with %d waiting; want a served and c still in line", err, p.Holds("a"), p.Waiting())
	}
}

func TestAnAcquireOfAnAsideWorkspaceStepsItBackUnderItsOwnersRelease(t *testing.T) {
	// Arrange: the shape of a shim replacement, whose hold covers the start.
	p := New(1)
	ownersRelease, _ := p.TryAcquire("a")
	p.StepAside("a")

	// Act.
	release, err := p.Acquire(context.Background(), "a")
	release()

	// Assert.
	if err != nil || p.held != 1 {
		t.Fatalf("Acquire = %v with %d held after its release, want the owner's hold standing", err, p.held)
	}
	ownersRelease()
	if p.held != 0 {
		t.Fatalf("%d held after the owner's release, want 0", p.held)
	}
}

func TestAReleaseWhileAsideFreesNoSecondSlot(t *testing.T) {
	// Arrange.
	p := New(1)
	release, _ := p.TryAcquire("a")
	p.StepAside("a")
	p.TryAcquire("b")

	// Act.
	release()

	// Assert.
	if p.held != 1 || !p.Holds("b") {
		t.Fatalf("%d held, b holds %v; want b's slot alone", p.held, p.Holds("b"))
	}
}

func TestAReleaseAnswersAStepBackStillWaiting(t *testing.T) {
	// Arrange.
	p, lined := lineWatch(1)
	release, _ := p.TryAcquire("a")
	p.StepAside("a")
	p.TryAcquire("b")
	got := make(chan error, 1)
	go func() { got <- p.StepBack(context.Background(), "a") }()
	<-lined

	// Act.
	release()

	// Assert.
	if err := <-got; err != nil || p.Waiting() != 0 || p.held != 1 {
		t.Fatalf("StepBack = %v with %d waiting and %d held, want it answered and only b's slot held", err, p.Waiting(), p.held)
	}
}

func TestAStepBackWhoseContextEndsStaysAside(t *testing.T) {
	// Arrange.
	p, lined := lineWatch(1)
	release, _ := p.TryAcquire("a")
	p.StepAside("a")
	releaseB, _ := p.TryAcquire("b")
	ctx, cancel := context.WithCancelCause(context.Background())
	stop := errors.New("stop")
	got := make(chan error, 1)
	go func() { got <- p.StepBack(ctx, "a") }()
	<-lined

	// Act.
	cancel(stop)
	err := <-got
	release()
	releaseB()

	// Assert.
	if !errors.Is(err, stop) || p.Waiting() != 0 || p.held != 0 {
		t.Fatalf("StepBack = %v with %d waiting and %d held at the end, want the context's cause and nothing leaked", err, p.Waiting(), p.held)
	}
}

func TestOneGrantAnswersEveryStepBackOfOneHold(t *testing.T) {
	// Arrange: two asks wait to bring the same hold back.
	p, lined := lineWatch(1)
	release, _ := p.TryAcquire("a")
	p.StepAside("a")
	releaseB, _ := p.TryAcquire("b")
	got := make(chan error, 2)
	for range 2 {
		go func() { got <- p.StepBack(context.Background(), "a") }()
	}
	<-lined
	<-lined

	// Act.
	releaseB()
	first, second := <-got, <-got
	held := p.held
	release()

	// Assert.
	if first != nil || second != nil || held != 1 || p.held != 0 {
		t.Fatalf("StepBack = %v and %v with %d held, then %d; want one slot for the one hold", first, second, held, p.held)
	}
}

func TestATryAcquireBesideAnAsideHoldTakesASlotOfItsOwn(t *testing.T) {
	// Arrange: a restart finds the start it is about to end waiting aside.
	p := New(1)
	startsRelease, _ := p.TryAcquire("a")
	p.StepAside("a")

	// Act.
	restartsRelease, ok := p.TryAcquire("a")
	startsRelease()

	// Assert.
	if !ok || !p.Holds("a") {
		t.Fatalf("TryAcquire = %v, a holds %v once the start released; want the restart's slot standing", ok, p.Holds("a"))
	}
	restartsRelease()
	if p.held != 0 {
		t.Fatalf("%d held after both releases, want 0", p.held)
	}
}

func TestHoldersSteppingBackAreServedInTheOrderTheyAsked(t *testing.T) {
	// Arrange: a, then b, wait to step back, with c in line since before both.
	p, lined := lineWatch(2)
	p.TryAcquire("a")
	p.TryAcquire("b")
	p.StepAside("a")
	p.StepAside("b")
	releaseFirst, _ := p.TryAcquire("first")
	p.TryAcquire("second")
	served := make(chan ids.WorkspaceID, 3)
	p.Notify("c", func(Release) { served <- "c" })
	stepBack := func(ws ids.WorkspaceID) {
		if err := p.StepBack(context.Background(), ws); err != nil {
			t.Errorf("StepBack of %s = %v, want nil", ws, err)
		}
		served <- ws
	}
	go stepBack("a")
	<-lined
	go stepBack("b")
	<-lined

	// Act.
	releaseFirst()

	// Assert.
	if first := <-served; first != "a" || p.Holds("b") || p.Waiting() != 2 {
		t.Fatalf("%s was served first, b holds %v with %d waiting; want a served, b and c in line", first, p.Holds("b"), p.Waiting())
	}
	p.StepAside("a")
	if second := <-served; second != "b" || p.Waiting() != 1 {
		t.Fatalf("%s was served second with %d waiting; want b served before c", second, p.Waiting())
	}
}
