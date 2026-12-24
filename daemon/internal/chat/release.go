package chat

import (
	"errors"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/publish"

	frontendv1 "zettel/proto/frontend/v1"
)

// ErrReleased is a gesture on a thread another daemon serves for good, whose
// graph this one dropped.
var ErrReleased = errors.New("chat: the thread was handed to a successor daemon")

// ReleaseWorkspace drops the graph and the view held of a thread another
// daemon serves for good (rollout.Deps.ReleaseWorkspace), with the last
// subscriber to its view, at once when it has none. It is told of every
// workspace handed over for good, once each, and most are no thread.
//
// THE OUTLINE THE SIDEBAR WAS LAST HANDED STAYS: this daemon's roster still
// lists the thread for the pages on its other workspaces, and draws it as it
// was. An outline is the few levels around the shown run (OutlineWindow).
//
// NOTHING BRINGS A RELEASED THREAD BACK HERE. A gesture that reaches one is
// refused ErrReleased rather than read learn again, and a job still under way
// for one (a recording, an abbreviation) writes learn and draws nothing.
func (s *Service) ReleaseWorkspace(id ids.WorkspaceID) {
	const op = "daemon.chat.release_workspace"
	s.mu.Lock()
	if !s.released.Mark(s.deps.Log(id), op, id) {
		s.mu.Unlock()
		return
	}
	t, held := s.threads[id]
	if !held {
		s.released.Drop(id)
	}
	s.mu.Unlock()
	if !held {
		return
	}
	t.topic.RetireWhenIdle(func() {
		s.mu.Lock()
		delete(s.threads, id)
		s.released.Drop(id)
		s.mu.Unlock()
		s.deps.Log(id).Info(op, "dropped a thread's graph; another daemon serves the thread for good",
			dlog.Context{"thread": string(id)})
	})
}

// held answers a thread's state, creating it, and ErrReleased for one whose
// state went with its release. Called under s.mu.
func (s *Service) held(id ids.WorkspaceID) (*thread, error) {
	if s.released.Dropped(id) {
		return nil, ErrReleased
	}
	return s.state(id), nil
}

// topicOf answers a thread's view topic, a retired one for a thread whose
// state went with its release. Called under s.mu.
func (s *Service) topicOf(id ids.WorkspaceID) *publish.Topic[*frontendv1.ChatView] {
	t, err := s.held(id)
	if err != nil {
		return publish.NewRetired[*frontendv1.ChatView]()
	}
	return t.topic
}
