package workspace

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/state/workspacestate"
)

// waitSignal is a context that says each time something waits on it. A publish
// waits on its caller's context only after it has joined the waiting publish,
// so a test learns from it that the join is made.
type waitSignal struct {
	context.Context
	waited chan struct{}
}

func (w waitSignal) Done() <-chan struct{} {
	w.waited <- struct{}{}
	return w.Context.Done()
}

// published is what one publish answered, or panicked with.
type published struct {
	reg    sidebarapi.Registry
	shared bool
	err    error
	raised any
}

// publishing runs one publish of P on its own goroutine under CTX, and answers
// once it waits: its answer comes on the channel, and waited says each further
// wait.
func publishing(ctx context.Context, p *rosterPublishes, run func() (sidebarapi.Registry, error)) (answer <-chan published, waited <-chan struct{}) {
	signal := waitSignal{Context: ctx, waited: make(chan struct{}, 4)}
	out := make(chan published, 1)
	go func() {
		var got published
		defer func() {
			got.raised = recover()
			out <- got
		}()
		got.reg, got.shared, got.err = p.publish(signal, run)
	}()
	<-signal.waited
	return out, signal.waited
}

// registryNaming is a registry holding the workspace NAME, to tell reads apart.
func registryNaming(name string) sidebarapi.Registry {
	return sidebarapi.Registry{Workspaces: []workspacestate.Workspace{{ID: ids.WorkspaceID(name)}}}
}

// unread fails the test when a publish served by another's read reads itself.
func unread(t *testing.T) func() (sidebarapi.Registry, error) {
	return func() (sidebarapi.Registry, error) {
		t.Error("a publish another's read served read the registry itself")
		return sidebarapi.Registry{}, nil
	}
}

func TestPublishesThatWaitTogetherAreServedByOneLaterRead(t *testing.T) {
	// Arrange: a read is under way.
	p := newRosterPublishes()
	reading, finish := make(chan struct{}), make(chan struct{})
	first, _ := publishing(context.Background(), p, func() (sidebarapi.Registry, error) {
		close(reading)
		<-finish
		return registryNaming("first"), nil
	})
	<-reading

	// Act: three publishes are asked meanwhile, then the read ends.
	second, _ := publishing(context.Background(), p, func() (sidebarapi.Registry, error) { return registryNaming("second"), nil })
	third, _ := publishing(context.Background(), p, unread(t))
	fourth, _ := publishing(context.Background(), p, unread(t))
	close(finish)

	// Assert: none is served by the read begun before it was asked.
	if got := <-first; got.shared || got.err != nil || got.reg.Workspaces[0].ID != "first" {
		t.Fatalf("the first publish = %+v, want its own read", got)
	}
	for i, tt := range []struct {
		answer <-chan published
		shared bool
	}{{second, false}, {third, true}, {fourth, true}} {
		if got := <-tt.answer; got.shared != tt.shared || got.err != nil || got.reg.Workspaces[0].ID != "second" {
			t.Fatalf("waiting publish %d = %+v, want the second read, shared %t", i, got, tt.shared)
		}
	}
}

func TestAReadThatFailsAnswersEveryPublishItWasToServe(t *testing.T) {
	// Arrange.
	p := newRosterPublishes()
	p.turn <- struct{}{}
	gone := errors.New("the database is gone")
	leading, _ := publishing(context.Background(), p, func() (sidebarapi.Registry, error) { return sidebarapi.Registry{}, gone })
	following, _ := publishing(context.Background(), p, unread(t))

	// Act.
	<-p.turn

	// Assert.
	for _, answer := range []<-chan published{leading, following} {
		if got := <-answer; !errors.Is(got.err, gone) {
			t.Fatalf("publish = %+v, want the read's failure", got)
		}
	}
}

func TestAReadThatPanicsPanicsEveryPublishItWasToServeAndGivesItsTurnBack(t *testing.T) {
	// Arrange.
	p := newRosterPublishes()
	p.turn <- struct{}{}
	leading, _ := publishing(context.Background(), p, func() (sidebarapi.Registry, error) { panic("a roster invariant") })
	following, _ := publishing(context.Background(), p, unread(t))

	// Act.
	<-p.turn

	// Assert.
	for _, answer := range []<-chan published{leading, following} {
		if got := <-answer; got.raised != "a roster invariant" {
			t.Fatalf("publish = %+v, want the install's panic", got)
		}
	}
	if _, _, err := p.publish(context.Background(), func() (sidebarapi.Registry, error) { return registryNaming("next"), nil }); err != nil {
		t.Fatalf("the publish after a panic = %v, want it served", err)
	}
}

// TestAPublishWhoseReaderGoesAwayIsServedByAnother covers the two moments the
// publish that is to read can lose its caller: before its read, and during it.
func TestAPublishWhoseReaderGoesAwayIsServedByAnother(t *testing.T) {
	tests := []struct {
		name string
		// lose takes the reading caller away, given its cancel, the channel its
		// read closes as it begins, and its answer.
		lose func(p *rosterPublishes, cancel context.CancelFunc, reading <-chan struct{}, answer <-chan published) published
	}{
		{name: "while it waits its turn", lose: func(p *rosterPublishes, cancel context.CancelFunc, _ <-chan struct{}, answer <-chan published) published {
			cancel()
			got := <-answer
			<-p.turn
			return got
		}},
		{name: "while it reads", lose: func(p *rosterPublishes, cancel context.CancelFunc, reading <-chan struct{}, answer <-chan published) published {
			<-p.turn
			<-reading
			cancel()
			return <-answer
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			p := newRosterPublishes()
			p.turn <- struct{}{}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			reading := make(chan struct{})
			leading, _ := publishing(ctx, p, func() (sidebarapi.Registry, error) {
				close(reading)
				<-ctx.Done()
				return sidebarapi.Registry{}, ctx.Err()
			})
			following, _ := publishing(context.Background(), p, func() (sidebarapi.Registry, error) { return registryNaming("own"), nil })

			// Act.
			lost := tt.lose(p, cancel, reading, leading)

			// Assert.
			if !errors.Is(lost.err, context.Canceled) {
				t.Fatalf("the publish that lost its caller = %+v, want its context's end", lost)
			}
			if got := <-following; got.err != nil || got.shared || len(got.reg.Workspaces) != 1 {
				t.Fatalf("the publish that waited beside it = %+v, want a read of its own", got)
			}
		})
	}
}

func TestAPublishStopsWaitingWhenItsCallerGoesAway(t *testing.T) {
	// Arrange: a publish waits its turn, and another beside it.
	p := newRosterPublishes()
	p.turn <- struct{}{}
	leading, _ := publishing(context.Background(), p, func() (sidebarapi.Registry, error) { return registryNaming("led"), nil })
	ctx, cancel := context.WithCancel(context.Background())
	following, _ := publishing(ctx, p, unread(t))

	// Act.
	cancel()

	// Assert.
	if got := <-following; !errors.Is(got.err, errPublishWaitEnded) || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("publish = %+v, want its wait ended by its context", got)
	}
	<-p.turn
	if got := <-leading; got.err != nil || got.reg.Workspaces[0].ID != "led" {
		t.Fatalf("the publish it waited beside = %+v, want it untouched", got)
	}
}

func TestARosterPublishRecordsHowLongItTookAndWhetherItWasShared(t *testing.T) {
	// Arrange: a clock that moves 5ms at each reading.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	v := f.mutable(t)
	now := fixedNow
	v.now = func() time.Time {
		now = now.Add(5 * time.Millisecond)
		return now
	}

	// Act.
	err := v.RepublishRoster(context.Background(), "a branch was recounted")

	// Assert.
	if err != nil {
		t.Fatalf("RepublishRoster: %v", err)
	}
	record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRepublishRoster, Message: "republished the roster registry"})
	if !ok || record.Context["took_ms"] != int64(5) || record.Context["shared"] != false {
		t.Fatalf("records = %+v, want the publish with its 5ms, not shared", f.log.logger.Records())
	}
}

func TestARosterPublishWhoseCallerWentAwayIsRecordedAndInstallsNothing(t *testing.T) {
	// Arrange: another publish holds the turn.
	f := newFixture(t)
	v := f.mutable(t)
	v.publishes.turn <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act.
	err := v.RepublishRoster(ctx, "a branch was recounted")

	// Assert.
	if !errors.Is(err, errPublishWaitEnded) {
		t.Fatalf("RepublishRoster = %v, want its wait ended", err)
	}
	if installed := f.sidebar.snapshotRegistries(); len(installed) != 0 {
		t.Fatalf("installed %d rosters, want none", len(installed))
	}
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opRepublishRoster, Message: "the roster was not republished for this caller: its context ended while it waited its turn"}); !ok {
		t.Fatalf("records = %+v, want the ended wait recorded", f.log.logger.Records())
	}
}
