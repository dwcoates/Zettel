package feed

import (
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/resolve/ladder"
)

// fileLiveEnding records a turn's ending for the banner, when it was drawn on
// the live plane. ended is the row's ending exactly as drawn.
func (r *resolver) fileLiveEnding(s *wsState, turn ids.TurnID, ended *frontendv1.FeedTurnEnded, failure *conversationv1.AgentFailure) {
	if s.plane != planeLive {
		return
	}
	ending := TurnEnding{
		Failure: ladder.ClassifyFailure(failure),
		Error:   erroredLine(ended.GetErrored()),
	}
	if answer := ended.GetConcluded().GetAnswer().GetValue(); answer != "" {
		ending.Answer = s.answerMarkdown[answer]
	}
	s.liveEndings[turn] = ending
	r.logger(s.id).Debug("daemon.feed.live_ending_filed",
		"a live turn's ending was filed for its desktop banner", dlog.Context{
			"turn": string(turn), "outcome": terminalArm(ended), "failure_class": ending.Failure.String(),
			"answer_runes": len([]rune(ending.Answer)),
		})
}

// erroredLine composes an errored ending's one line: the headline the feed
// draws, then the vendor's sentence after a colon when there is one.
func erroredLine(errored *frontendv1.FeedTurnEndedErrored) string {
	if errored == nil {
		return ""
	}
	line := errored.GetHeadline().GetText()
	message := errored.GetMessage().GetText()
	switch {
	case message == "" || message == line:
		return line
	case line == "":
		return message
	default:
		return line + ": " + message
	}
}

// TakeTurnEnding answers the ending a live turn filed, and forgets it. False
// is a turn whose ending was not drawn live in this feed: a /clear whose
// divider stands in for its terminal, or a feed that never saw the turn.
func (r *resolver) TakeTurnEnding(ws ids.WorkspaceID, turn ids.TurnID) (TurnEnding, bool) {
	r.prime(ws)
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.workspaces[ws]
	if !ok {
		return TurnEnding{}, false
	}
	ending, ok := s.liveEndings[turn]
	delete(s.liveEndings, turn)
	return ending, ok
}
