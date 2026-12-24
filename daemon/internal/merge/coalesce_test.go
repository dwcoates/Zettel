package merge

import (
	"context"
	"sync"
	"testing"
)

// coalesceRig is a coalescer whose runs the test holds: each run reports that
// it started, and ends when the test lets it.
type coalesceRig struct {
	c       coalescer[string]
	workers sync.WaitGroup
	started chan context.Context
	end     chan bool
}

func newCoalesceRig() *coalesceRig {
	return &coalesceRig{started: make(chan context.Context, 8), end: make(chan bool)}
}

func (r *coalesceRig) request(key string) (<-chan struct{}, bool) {
	return r.c.request(key, func(work func()) {
		r.workers.Add(1)
		go func() {
			defer r.workers.Done()
			work()
		}()
	}, func(ctx context.Context) bool {
		r.started <- ctx
		return <-r.end
	})
}

// isClosed reports whether DONE, which nothing is ever sent on, is closed.
func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

func TestRequestsDuringARunFoldIntoOneMoreRun(t *testing.T) {
	// Arrange
	r := newCoalesceRig()
	first, _ := r.request("repo")
	<-r.started

	// Act: three requests while the first run is under way.
	var folded []<-chan struct{}
	for range 3 {
		done, ok := r.request("repo")
		if !ok {
			t.Fatal("a request was refused")
		}
		folded = append(folded, done)
	}
	r.end <- false
	<-first
	<-r.started
	for _, done := range folded {
		if isClosed(done) {
			t.Fatal("a request made during a run was answered before a later run ended")
		}
	}
	r.end <- false
	for _, done := range folded {
		<-done
	}
	r.workers.Wait()

	// Assert
	if extra := len(r.started); extra != 0 {
		t.Fatalf("%d further runs started, want three requests folded into one", extra)
	}
}

func TestARunThatAsksForAnotherGetsOne(t *testing.T) {
	// Arrange
	r := newCoalesceRig()
	asked, _ := r.request("repo")

	// Act
	<-r.started
	r.end <- true
	<-r.started

	// Assert: who asked is answered with the run that asked for no other.
	if isClosed(asked) {
		t.Error("the request was answered though its run asked for another")
	}
	r.end <- false
	<-asked
	r.workers.Wait()
	if extra := len(r.started); extra != 0 {
		t.Fatalf("%d further runs started, want one", extra)
	}
}

func TestARunThatAsksForAnotherSharesTheOneAlreadyOwed(t *testing.T) {
	// Arrange: a run under way, and one more owed for a request since.
	r := newCoalesceRig()
	asked, _ := r.request("repo")
	<-r.started
	owed, _ := r.request("repo")

	// Act
	r.end <- true
	<-r.started

	// Assert: one more run answers both, once it ended.
	if isClosed(asked) || isClosed(owed) {
		t.Error("a request was answered before the run it waits on ended")
	}
	r.end <- false
	<-asked
	<-owed
	r.workers.Wait()
	if extra := len(r.started); extra != 0 {
		t.Fatalf("%d further runs started, want the two folded into one", extra)
	}
}

func TestCutAnswersARequestWhoseRunAskedForAnother(t *testing.T) {
	// Arrange: the first run asked for another beside the one owed, which runs.
	r := newCoalesceRig()
	asked, _ := r.request("repo")
	<-r.started
	r.request("repo")
	r.end <- true
	<-r.started
	idle := r.c.refuse()

	// Act
	r.c.cut()

	// Assert
	<-asked
	r.end <- false
	<-idle[0]
	r.workers.Wait()
}

func TestKeysAreWorkedSideBySide(t *testing.T) {
	// Arrange
	r := newCoalesceRig()

	// Act: both runs are under way before either ends.
	r.request("one")
	r.request("two")
	<-r.started
	<-r.started

	// Assert
	r.end <- false
	r.end <- false
	r.workers.Wait()
}

func TestRefusingStillFinishesTheRunsAskedFor(t *testing.T) {
	// Arrange
	r := newCoalesceRig()
	r.request("repo")
	<-r.started
	owed, _ := r.request("repo")

	// Act
	idle := r.c.refuse()
	_, taken := r.request("repo")
	r.end <- false
	<-r.started
	r.end <- false

	// Assert
	<-owed
	if len(idle) != 1 {
		t.Fatalf("%d workers were answered, want the one at work", len(idle))
	}
	<-idle[0]
	if taken {
		t.Fatal("a request was taken after the refusal")
	}
	r.workers.Wait()
}

func TestCutEndsTheRunUnderWayAndDropsTheOneOwed(t *testing.T) {
	// Arrange
	r := newCoalesceRig()
	r.request("repo")
	ctx := <-r.started
	owed, _ := r.request("repo")
	idle := r.c.refuse()

	// Act
	r.c.cut()

	// Assert: the run's context ended, and asking for another run gets none.
	<-owed
	<-ctx.Done()
	r.end <- true
	<-idle[0]
	r.workers.Wait()
	if extra := len(r.started); extra != 0 {
		t.Fatalf("%d further runs started after the cut", extra)
	}
}

func TestAnIdleCoalescerHasNothingToWaitFor(t *testing.T) {
	// Arrange
	r := newCoalesceRig()
	r.request("repo")
	<-r.started
	r.end <- false
	r.workers.Wait()

	// Act
	idle := r.c.refuse()

	// Assert
	if len(idle) != 0 {
		t.Fatalf("%d workers were answered, want none once every run ended", len(idle))
	}
}
