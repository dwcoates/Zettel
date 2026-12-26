package keyedmutex

import (
	"context"
	"slices"
	"sync"
	"testing"
)

func TestFor(t *testing.T) {
	cases := []struct {
		name  string
		first string
		then  string
		same  bool
	}{
		{name: "the same key answers the same mutex", first: "a", then: "a", same: true},
		{name: "another key answers another mutex", first: "a", then: "b", same: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			var set Set[string]

			// Act.
			first, then := set.For(tc.first), set.For(tc.then)

			// Assert.
			if first == nil || then == nil {
				t.Fatalf("answered %p and %p, want a mutex for each key", first, then)
			}
			if (first == then) != tc.same {
				t.Fatalf("mutexes for %q and %q are the same: %v, want %v", tc.first, tc.then, first == then, tc.same)
			}
		})
	}
}

func TestKeysAnswersEveryKeyNamed(t *testing.T) {
	// Arrange.
	var set Set[string]
	none := set.Keys()
	set.Lock("a")()
	set.For("b")
	set.Lock("a")()

	// Act.
	got := set.Keys()

	// Assert.
	slices.Sort(got)
	if len(none) != 0 || !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("keys = %q before any was named and %q after, want none and a, b", none, got)
	}
}

func TestLockHoldsTheKeysMutexUntilReleased(t *testing.T) {
	// Arrange.
	var set Set[string]

	// Act.
	release := set.Lock("a")

	// Assert.
	if set.For("a").TryLock() {
		t.Fatal("the key's mutex was free while held")
	}
	if !set.For("b").TryLock() {
		t.Fatal("another key's mutex was held by the first key's lock")
	}
	release()
	if !set.For("a").TryLock() {
		t.Fatal("the key's mutex stayed held after its release")
	}
}

func TestLockContextTakesAFreeMutexThoughItsContextEnded(t *testing.T) {
	// Arrange.
	var set Set[string]
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	release, held := set.LockContext(ctx, "a")

	// Assert.
	if !held || set.For("a").TryLock() {
		t.Fatalf("held %v, want the free mutex taken", held)
	}
	release()
	if !set.For("a").TryLock() {
		t.Fatal("the key's mutex stayed held after its release")
	}
}

// waitedOn is a context that closes waiting the first time its end is waited
// for, which LockContext does only once it found the mutex taken.
type waitedOn struct {
	context.Context
	once    sync.Once
	waiting chan struct{}
}

func (w *waitedOn) Done() <-chan struct{} {
	w.once.Do(func() { close(w.waiting) })
	return w.Context.Done()
}

func TestLockContextIsHandedTheMutexItWaitsFor(t *testing.T) {
	// Arrange.
	var set Set[string]
	first := set.Lock("a")
	held := make(chan bool, 1)
	ctx := &waitedOn{Context: context.Background(), waiting: make(chan struct{})}
	go func() {
		release, ok := set.LockContext(ctx, "a")
		if ok {
			release()
		}
		held <- ok
	}()
	<-ctx.waiting

	// Act.
	first()

	// Assert.
	if !<-held {
		t.Fatal("the waiter was not handed the mutex")
	}
}

func TestLockContextGivesBackAMutexItsCallerLeft(t *testing.T) {
	// Arrange.
	var set Set[string]
	first := set.Lock("a")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	release, held := set.LockContext(ctx, "a")
	first()

	// Assert: the wait left behind gives the mutex back, or this never returns.
	if held || release != nil {
		t.Fatalf("held %v, want the wait ended with its context", held)
	}
	set.Lock("a")()
}

func TestTryLockAnswersWithoutWaiting(t *testing.T) {
	cases := []struct {
		name  string
		taken bool
	}{
		{name: "a free mutex is held until its release"},
		{name: "a held mutex is left to its holder", taken: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			var set Set[string]
			if tc.taken {
				defer set.Lock("a")()
			}

			// Act.
			release, held := set.TryLock("a")

			// Assert.
			if held == tc.taken || (release != nil) != held {
				t.Fatalf("held %v with a release %v, want held %v", held, release != nil, !tc.taken)
			}
			if set.For("a").TryLock() {
				t.Fatal("the key's mutex was free while held")
			}
			if !held {
				return
			}
			release()
			if !set.For("a").TryLock() {
				t.Fatal("the key's mutex stayed held after its release")
			}
		})
	}
}
