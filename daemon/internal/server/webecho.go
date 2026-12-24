package server

import (
	conversationv1 "zettel/proto/conversation/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/prompthandler"
)

// A PROMPT'S ECHO IS TIMED BY THE PAGE THAT DRAWS IT (prompt_echo and
// held_prompt_echo in proto/vocab/latencies.json). The editor stamps the
// instant the person's send command began
// (SubmitPromptRequest.submitted_at_unix_ms); the daemon hands it back to the
// workspace's page once the submission drew its prompt row or its held card,
// and the page measures from that instant to its own draw. The daemon pairs
// nothing and measures nothing here: it only carries the start instant through
// the channel the interaction already travels, and says which draw ends it.

// echoPushOf answers the push a submission's page is handed to time its echo,
// and whether it is handed one: only for a send the editor stamped, accepted,
// that draws a prompt. A held prompt's first draw is its card, so its push is
// HeldPromptEcho; a delivered prompt and one folded into the running turn are
// drawn by the acceptance mirror before Submit answers (PromptEcho). A command
// mints no prompt row.
func echoPushOf(req *zettelv1.SubmitPromptRequest, outcome prompthandler.Outcome) (*zettelv1.WatchWebWorkspaceResponse, bool) {
	if req.SubmittedAtUnixMs == nil ||
		outcome.Recognition != prompthandler.RecognizedNone ||
		outcome.Turn == "" ||
		outcome.Disposition.RefusedArm != "" {
		return nil, false
	}
	turn := &conversationv1.TurnId{Value: string(outcome.Turn)}
	if outcome.Disposition.Parked() {
		return &zettelv1.WatchWebWorkspaceResponse{Push: &zettelv1.WatchWebWorkspaceResponse_HeldPromptEcho{
			HeldPromptEcho: &zettelv1.WebWorkspaceHeldPromptEcho{Turn: turn, SubmittedAtUnixMs: req.GetSubmittedAtUnixMs()},
		}}, true
	}
	return &zettelv1.WatchWebWorkspaceResponse{Push: &zettelv1.WatchWebWorkspaceResponse_PromptEcho{
		PromptEcho: &zettelv1.WebWorkspacePromptEcho{Turn: turn, SubmittedAtUnixMs: req.GetSubmittedAtUnixMs()},
	}}, true
}

// pushPromptEcho hands ws's page the echo of a submission that has one
// (echoPushOf). With no page listening it is gone: no page saw the echo
// happen.
func (s *server) pushPromptEcho(log dlog.Logger, ws ids.WorkspaceID, req *zettelv1.SubmitPromptRequest, outcome prompthandler.Outcome) {
	push, ok := echoPushOf(req, outcome)
	if !ok {
		return
	}
	events := s.webEventStream(ws)
	listening := events.Subscribers()
	events.Emit(push)
	log.Debug("daemon.server.prompt_echo", "handed the page a prompt's submit instant to time its echo",
		dlog.Context{"turn": string(outcome.Turn), "submitted_at_unix_ms": req.GetSubmittedAtUnixMs(), "held": outcome.Disposition.Parked(), "pages": listening})
}
