package chat

import (
	"context"
	"errors"
	"testing"

	learnv1 "zettel/proto/learn/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// holds reports whether the service keeps the test thread.
func (f *fixture) holds() bool {
	f.svc.mu.Lock()
	defer f.svc.mu.Unlock()
	_, held := f.svc.threads[thr]
	return held
}

// TestReleaseWorkspaceDropsTheThread covers when a thread's graph goes: at
// once with nobody watching its view, and with the last subscriber otherwise.
func TestReleaseWorkspaceDropsTheThread(t *testing.T) {
	tests := []struct {
		name            string
		release         ids.WorkspaceID
		watched, leaves bool
		held            bool
	}{
		{name: "nobody watches its view", release: thr},
		{name: "a page still watches", release: thr, watched: true, held: true},
		{name: "the last page has left", release: thr, watched: true, leaves: true},
		{name: "another workspace was released", release: "thread-2", held: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.learn.seed("", 0)
			f.open()
			leave := func() {}
			if tt.watched {
				ctx, cancel := context.WithCancel(context.Background())
				t.Cleanup(cancel)
				views := f.svc.Topic(thr).Subscribe(ctx)
				leave = func() {
					cancel()
					for range views { // the channel closes once the subscriber is gone
					}
				}
			}

			// Act
			f.svc.ReleaseWorkspace(tt.release)
			if tt.leaves {
				leave()
			}

			// Assert
			if held := f.holds(); held != tt.held {
				t.Fatalf("the thread is held = %v, want %v", held, tt.held)
			}
		})
	}
}

// TestAGestureOnAReleasedThreadIsRefused covers every call that reaches a
// thread after its release: each is refused, and none reads learn into a new
// state.
func TestAGestureOnAReleasedThreadIsRefused(t *testing.T) {
	ctx := context.Background()
	calls := map[string]func(s *Service) error{
		"a watch opening":        func(s *Service) error { return s.Open(ctx, thr) },
		"a question submitted":   func(s *Service) error { return s.Asked(ctx, thr, &learnv1.NodeParent{}) },
		"where to ask from":      func(s *Service) error { _, err := s.Ask(ctx, thr); return err },
		"a sibling switch":       func(s *Service) error { return s.SwitchSibling(ctx, thr, "n1", Next) },
		"a highlight":            func(s *Service) error { return s.Select(ctx, thr, nil) },
		"a node shown":           func(s *Service) error { return s.Show(ctx, thr, "n1") },
		"its sightings":          func(s *Service) error { return s.Sightings(ctx, thr, []NodeID{"n1"}) },
		"the records read again": func(s *Service) error { return s.refresh(ctx, thr) },
	}
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.learn.seed("", 0)
			f.open()
			f.svc.ReleaseWorkspace(thr)

			// Act
			err := call(f.svc)

			// Assert
			if !errors.Is(err, ErrReleased) {
				t.Fatalf("the call answered %v, want %v", err, ErrReleased)
			}
			if f.holds() {
				t.Fatal("the call rebuilt the released thread")
			}
		})
	}
}

// TestALateEdgeRebuildsNoReleasedThread covers what the service is told rather
// than asked: the feed's edges, the jobs they left under way, and a stream
// that subscribes.
func TestALateEdgeRebuildsNoReleasedThread(t *testing.T) {
	tests := []struct {
		name string
		act  func(t *testing.T, f *fixture)
	}{
		{name: "an answer as it grows", act: func(_ *testing.T, f *fixture) { f.svc.AnswerProse(thr, "t1", "so far") }},
		{name: "a turn's end", act: func(_ *testing.T, f *fixture) { f.svc.TurnEnded(thr, "t1") }},
		{name: "an abbreviation a failed recording puts back", act: func(_ *testing.T, f *fixture) {
			value := "short"
			f.svc.holdMinted(thr, "t1", &value)
		}},
		{name: "a stream that subscribes", act: func(t *testing.T, f *fixture) {
			if _, open := <-f.svc.Topic(thr).Subscribe(context.Background()); open {
				t.Fatal("a released thread served a view")
			}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.open()
			f.svc.ReleaseWorkspace(thr)

			// Act
			tt.act(t, f)

			// Assert
			if f.holds() {
				t.Fatal("a late edge rebuilt the released thread")
			}
		})
	}
}

// TestAnAnswerUnderWayIsStillRecorded covers the recording a turn's answer
// left under way: learn is told, since the turn ended here, and nothing is
// drawn.
func TestAnAnswerUnderWayIsStillRecorded(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.turns.ask("t1", "why", "", "")
	f.open()
	f.deferJobs()
	f.svc.TurnAnswered(thr, "t1", "because")
	f.svc.ReleaseWorkspace(thr)

	// Act
	for _, job := range f.jobs {
		job()
	}

	// Assert
	if len(f.learn.nodes) != 1 {
		t.Fatalf("learn holds %d nodes, want the answered question recorded", len(f.learn.nodes))
	}
	if f.holds() {
		t.Fatal("the recording rebuilt the released thread")
	}
}

// TestAnAbbreviationOutlivesItsThread covers the job that finds its thread
// gone, whichever way the abbreviation ended.
func TestAnAbbreviationOutlivesItsThread(t *testing.T) {
	for name, failure := range map[string]error{"minted": nil, "failed": errors.New("the model did not answer")} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.open()
			f.abbrev.err = failure
			f.svc.ReleaseWorkspace(thr)

			// Act
			f.svc.abbreviate(context.Background(), abbreviation{thread: thr, turn: "t1", question: "why does it"})

			// Assert
			if f.holds() {
				t.Fatal("the abbreviation rebuilt the released thread")
			}
			if len(f.abbrev.asked) != 1 {
				t.Fatalf("asked = %v, want the one question", f.abbrev.asked)
			}
		})
	}
}

// TestReleasingAThreadTwiceIsRecorded covers the defect.
func TestReleasingAThreadTwiceIsRecorded(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.open()
	f.svc.ReleaseWorkspace(thr)

	// Act
	f.svc.ReleaseWorkspace(thr)

	// Assert
	if _, ok := dlog.FindRecord(f.log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.chat.release_workspace"}); !ok {
		t.Fatalf("records = %+v, want the second release at ERROR", f.log.Records())
	}
}
