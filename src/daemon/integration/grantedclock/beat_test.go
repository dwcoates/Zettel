package grantedclock

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBeatReadsOncePerTickForEveryOpenBound(t *testing.T) {
	// Arrange: bounds of one, two and three seconds on one source.
	src := &scriptedSource{reads: []reading{{}, {wall: 1500 * time.Millisecond}, {wall: 2500 * time.Millisecond}}}
	poll := make(chan time.Time)
	b := beatOn(src.now, src.stall, poll)
	var bounds []context.Context
	for _, bound := range []time.Duration{time.Second, 2 * time.Second, 3 * time.Second} {
		ctx, cancel := b.withBound(context.Background(), bound)
		defer cancel()
		bounds = append(bounds, ctx)
	}

	// Act
	tick(poll)
	<-bounds[0].Done()
	second := bounds[1].Err()
	tick(poll)
	<-bounds[1].Done()

	// Assert: one read to start, and one a tick.
	if second != nil || bounds[2].Err() != nil {
		t.Fatalf("the 2s bound ended with %v at 1.5s and the 3s one with %v at 2.5s, want neither", second, bounds[2].Err())
	}
	if src.taken() != 3 {
		t.Fatalf("the beat read its source %d times for three bounds over two ticks, want 3", src.taken())
	}
}

func TestBeatGivesALaterBoundItsOwnInterval(t *testing.T) {
	// Arrange: a bound opened two seconds after the beat's first. The reading
	// before it is taken twice, so the first of the two has been fully read.
	opened := reading{wall: 2 * time.Second, stall: time.Second}
	src := &scriptedSource{reads: []reading{{}, opened, opened, {wall: 4500 * time.Millisecond, stall: time.Second}}}
	poll := make(chan time.Time)
	b := beatOn(src.now, src.stall, poll)
	first, cancelFirst := b.withBound(context.Background(), time.Hour)
	defer cancelFirst()
	tick(poll)
	tick(poll)
	later, cancelLater := b.withBound(context.Background(), 2*time.Second)
	defer cancelLater()

	// Act
	tick(poll)
	<-later.Done()

	// Assert
	var runOut *RunOutError
	want := Span{Wall: 2500 * time.Millisecond, Granted: 2500 * time.Millisecond}
	if why := Explain(later); !errors.As(why, &runOut) || runOut.Span != want {
		t.Fatalf("Explain() = %v, want the later bound run out at %+v", why, want)
	}
	if first.Err() != nil {
		t.Fatalf("the first bound ended with %v, want it open", first.Err())
	}
}

func TestBeatRunsOnlyWhileABoundIsOpen(t *testing.T) {
	tests := []struct {
		name string
		// end ends the beat's one bound.
		end func(cancel, cancelParent context.CancelFunc, poll chan<- time.Time)
	}{
		{name: "after its cancel", end: func(cancel, _ context.CancelFunc, _ chan<- time.Time) { cancel() }},
		{name: "after its parent's end", end: func(_, cancelParent context.CancelFunc, _ chan<- time.Time) { cancelParent() }},
		{name: "after its bound ran out", end: func(_, _ context.CancelFunc, poll chan<- time.Time) { tick(poll) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			src := &scriptedSource{reads: []reading{{}, {wall: 2 * time.Second}}}
			poll := make(chan time.Time)
			stopped := make(chan struct{}, 1)
			b := newBeat(func() (Stall, error) { return src.stall, nil }, src.now, func() (<-chan time.Time, func()) {
				return poll, func() { stopped <- struct{}{} }
			})
			parent, cancelParent := context.WithCancel(context.Background())
			defer cancelParent()
			_, cancel := b.withBound(parent, time.Second)
			defer cancel()

			// Act
			tt.end(cancel, cancelParent, poll)
			<-stopped
			reads := src.taken()
			_, cancelNext := b.withBound(context.Background(), time.Second)
			defer cancelNext()

			// Assert: the next bound starts the beat again from a reading of its
			// own time.
			if src.taken() != reads+1 {
				t.Fatalf("the next bound took %d reads to start, want 1", src.taken()-reads)
			}
		})
	}
}

func TestBeatEndsEveryBoundWhenItsSourceFails(t *testing.T) {
	// Arrange
	unreadable := errors.New("EIO")
	src := &scriptedSource{reads: []reading{{}}, errs: map[int]error{1: unreadable}}
	poll := make(chan time.Time)
	b := beatOn(src.now, src.stall, poll)
	one, cancelOne := b.withBound(context.Background(), time.Hour)
	defer cancelOne()
	two, cancelTwo := b.withBound(context.Background(), time.Hour)
	defer cancelTwo()

	// Act
	tick(poll)

	// Assert
	for _, ctx := range []context.Context{one, two} {
		<-ctx.Done()
		if ctx.Err() != context.Canceled || !errors.Is(Explain(ctx), unreadable) {
			t.Fatalf("a bound ended with %v (%v), want context.Canceled for the failed read", ctx.Err(), Explain(ctx))
		}
	}
}

func TestBeatRefusesABoundWhenItsSourceCannotBeFound(t *testing.T) {
	// Arrange
	missing := errors.New("no timebase")
	b := newBeat(func() (Stall, error) { return nil, missing }, time.Now, nil)

	// Act
	ctx, cancel := b.withBound(context.Background(), time.Hour)
	defer cancel()

	// Assert
	if ctx.Err() != context.Canceled || !errors.Is(Explain(ctx), missing) {
		t.Fatalf("the bound ended with %v (%v), want context.Canceled for the missing source", ctx.Err(), Explain(ctx))
	}
}
