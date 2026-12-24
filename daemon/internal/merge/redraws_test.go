package merge

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"zettel/daemon/internal/wsm"
)

const redrawnRepo = wsm.RepoKey("/repos/zettel/.git")

// heldRedraw starts a redraw of REPO that stands until RELEASE is closed, and
// answers once it runs. ENDED yields its error.
func heldRedraw(s *sharedRedraws, ctx context.Context, repo wsm.RepoKey, fails error) (release chan struct{}, ended chan error) {
	release, ended = make(chan struct{}), make(chan error, 1)
	started := make(chan struct{})
	go func() {
		ended <- s.do(ctx, repo, func(context.Context) error {
			close(started)
			<-release
			return fails
		})
	}()
	<-started
	return release, ended
}

func TestCallersWaitingTogetherShareOneRedraw(t *testing.T) {
	failed := errors.New("the store is gone")
	for _, tt := range []struct {
		name string
		err  error
	}{{name: "a redraw that ends"}, {name: "a redraw that fails", err: failed}} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: one redraw running, and the next one opened behind it.
			s := &sharedRedraws{}
			ctx := context.Background()
			release, ended := heldRedraw(s, ctx, redrawnRepo, nil)
			mine, opened := s.join(redrawnRepo)
			const callers = 50
			var joined, answered sync.WaitGroup
			errs := make([]error, callers)
			for i := range callers {
				joined.Add(1)
				answered.Add(1)
				go func() {
					defer answered.Done()
					shared, own := s.join(redrawnRepo)
					joined.Done()
					if own {
						errs[i] = errors.New("opened a redraw of its own")
						return
					}
					<-shared.done
					errs[i] = shared.err
				}()
			}
			joined.Wait()
			var draws atomic.Int32

			// Act
			close(release)
			err := s.run(ctx, redrawnRepo, mine, func(context.Context) error {
				draws.Add(1)
				return tt.err
			})
			answered.Wait()

			// Assert
			if first := <-ended; !opened || first != nil || !errors.Is(err, tt.err) || draws.Load() != 1 {
				t.Fatalf("opened %v, first %v, run = %v after %d draws; want one draw answering %v", opened, first, err, draws.Load(), tt.err)
			}
			for i, got := range errs {
				if !errors.Is(got, tt.err) {
					t.Fatalf("caller %d was answered %v, want the shared redraw's %v", i, got, tt.err)
				}
			}
		})
	}
}

func TestACallerDuringARedrawIsAnsweredByALaterOne(t *testing.T) {
	// Arrange: a redraw that may have read the store before the caller's write.
	s := &sharedRedraws{}
	release, ended := heldRedraw(s, context.Background(), redrawnRepo, nil)
	drawn := make(chan struct{})
	answered := make(chan error, 1)

	// Act
	go func() {
		answered <- s.do(context.Background(), redrawnRepo, func(context.Context) error {
			close(drawn)
			return nil
		})
	}()

	// Assert: only the running redraw's end lets the caller's own start.
	select {
	case <-drawn:
		t.Fatal("the caller's redraw ran beside the one running")
	default:
	}
	close(release)
	if first, second := <-ended, <-answered; first != nil || second != nil {
		t.Fatalf("redraws = (%v, %v), want both ended", first, second)
	}
	<-drawn
}

func TestQueuesAreRedrawnApart(t *testing.T) {
	// Arrange
	s := &sharedRedraws{}
	release, ended := heldRedraw(s, context.Background(), redrawnRepo, nil)

	// Act: another queue's redraw is not behind the one standing.
	err := s.do(context.Background(), "/repos/other/.git", func(context.Context) error { return nil })

	// Assert
	close(release)
	if first := <-ended; err != nil || first != nil {
		t.Fatalf("redraws = (%v, %v), want both ended", err, first)
	}
}

func TestARedrawCutByAnothersContextIsAskedForAgain(t *testing.T) {
	for _, tt := range []struct {
		name      string
		ended     bool
		wantDraws int32
		want      error
	}{
		{name: "the caller still wants it", wantDraws: 1},
		{name: "the caller's own context ended too", ended: true, want: context.Canceled},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: a waiting redraw whose owner's context ends under it.
			s := &sharedRedraws{}
			theirs, end := context.WithCancel(context.Background())
			mine, _ := s.join(redrawnRepo)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tt.ended {
				cancel()
			}
			var draws atomic.Int32
			answered := make(chan error, 1)
			joined := make(chan struct{})
			go func() {
				shared, own := s.join(redrawnRepo)
				close(joined)
				if own {
					answered <- errors.New("opened a redraw of its own")
					return
				}
				answered <- s.await(ctx, redrawnRepo, shared, func(context.Context) error {
					draws.Add(1)
					return nil
				})
			}()
			<-joined

			// Act
			err := s.run(theirs, redrawnRepo, mine, func(ctx context.Context) error {
				end()
				return ctx.Err()
			})

			// Assert
			if got := <-answered; !errors.Is(err, context.Canceled) || !errors.Is(got, tt.want) || draws.Load() != tt.wantDraws {
				t.Fatalf("owner %v, caller %v after %d draws; want the caller answered %v after %d", err, got, draws.Load(), tt.want, tt.wantDraws)
			}
		})
	}
}

func TestRepublishingAQueueSharesTheRedrawWaiting(t *testing.T) {
	// Arrange: a redraw of the queue another caller opened, ended.
	h := newHarness(t)
	drawn := &redraw{done: make(chan struct{}), err: errors.New("the shared redraw's answer")}
	close(drawn.done)
	h.o.redraws.queues = map[wsm.RepoKey]*queueRedraws{redrawnRepo: {waiting: drawn}}

	// Act
	err := h.o.republishQueue(context.Background(), redrawnRepo)

	// Assert
	if !errors.Is(err, drawn.err) {
		t.Fatalf("republishQueue = %v, want the shared redraw's answer %v", err, drawn.err)
	}
}
