package feed

import (
	"zettel/daemon/internal/state/promptstate"
	"zettel/logging/logsite"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

// A PROMPT ANOTHER WORKSPACE'S AGENT SENT (PROMPT_ORIGIN_AGENT_SENT, through
// `zettel workspace prompt`) is headed the way every agent-to-agent
// prompt is (agentaddress.go): a left arrow, then the sending workspace's
// name. The sender is a DAEMON fact, recorded on the turn (promptstate.Turn.SentBy):
// the prompt queue hands it here as it records the turn (SenderTurn), a
// replay reads it back (Deps.TurnSenders), and a turn an earlier daemon
// opened is read from its record at prime (openturns.go), all into the same
// table, so the live row and every replayed one are headed from one fact.

// unnamedWorkspaceSender is the stand-in for a sending workspace the daemon
// recorded but cannot name. An identity is never invented to fill it.
const unnamedWorkspaceSender = "another workspace"

// SenderTurn records the workspace whose agent sent TURN's prompt, nil for a
// prompt no agent sent.
func (r *resolver) SenderTurn(ws ids.WorkspaceID, turn ids.TurnID, sender *ids.WorkspaceID) {
	r.prime(ws)
	if sender != nil {
		r.readNames(*sender)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.factState(ws)
	if !ok {
		return
	}
	s.senderTurn(turn, sender)
	if sender != nil {
		r.logger(ws).Debug("daemon.feed.turn_sender", "the feed took the workspace that sent a turn's prompt", dlog.Context{
			"turn": string(turn), "sent_by": string(*sender)})
	}
}

// senderTurn stores TURN's sender, or forgets it when it has none.
func (s *wsState) senderTurn(turn ids.TurnID, sender *ids.WorkspaceID) {
	if turn == "" {
		return
	}
	if sender == nil {
		delete(s.turnSenders, turn)
		return
	}
	s.turnSenders[turn] = *sender
}

// PromptHeader answers the header TURN's prompt is drawn under in WS: the
// sending workspace for a prompt of origin PROMPT_ORIGIN_AGENT_SENT, nil for
// every other origin, whose prompt is the user-prompt row.
func (r *resolver) PromptHeader(ws ids.WorkspaceID, turn ids.TurnID, origin conversationv1.PromptOrigin) *frontendv1.FeedAgentPromptAddress {
	r.prime(ws)
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.factState(ws)
	if !ok {
		// AS A WORKSPACE WITH NO RECORDED SENDER ANSWERS (promptHeader).
		if origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT {
			return nil
		}
		return receivedFromWorkspace(unnamedWorkspaceSender, false)
	}
	return r.promptHeader(s, turn, origin)
}

// promptHeader is PromptHeader with r.mu held.
//
// AN AGENT-SENT TURN WITH NO RECORDED SENDER is drawn under the unnamed arm,
// which says the daemon cannot name the sender, and recorded at ERROR: every
// agent-sent turn is recorded with its sender (wsm refuses one without), so
// the gap is a failed read of the turn records (recordedSenders or
// restoreOpenTurns has recorded it) or a defect, never a prompt with no
// sender.
func (r *resolver) promptHeader(s *wsState, turn ids.TurnID, origin conversationv1.PromptOrigin) *frontendv1.FeedAgentPromptAddress {
	if origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT {
		return nil
	}
	sender, known := s.turnSenders[turn]
	if !known {
		return r.senderHeader(s, turn, nil)
	}
	return r.senderHeader(s, turn, &sender)
}

// heldPromptHeader answers the header a HELD prompt's card is drawn under: the
// one its row will carry once it settles (promptHeader), read off the sender
// the hold itself records (promptstate.HeldPrompt.SentBy), since a hold's turn has no
// turn record in the feed yet. Nil for a prompt no agent sent. The caller
// holds r.mu.
func (r *resolver) heldPromptHeader(s *wsState, h promptstate.HeldPrompt) *frontendv1.FeedAgentPromptAddress {
	if h.Origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_AGENT_SENT.String() {
		return nil
	}
	return r.senderHeader(s, h.Turn, h.SentBy)
}

// senderHeader is the header of TURN's prompt, sent by workspace SENDER: its
// name, or the unnamed arm when the daemon cannot name it. A nil SENDER is
// recorded at ERROR, since every agent-sent prompt is recorded with its sender.
func (r *resolver) senderHeader(s *wsState, turn ids.TurnID, sender *ids.WorkspaceID) *frontendv1.FeedAgentPromptAddress {
	if sender == nil {
		r.logger(s.id).Error("daemon.feed.turn_sender_missing",
			"an agent-sent prompt has no recorded sender in the feed; it is headed by a workspace the daemon cannot name",
			dlog.Context{"turn": string(turn)})
		return receivedFromWorkspace(unnamedWorkspaceSender, false)
	}
	name, named := r.workspaceName(*sender, s.id)
	if !named {
		return receivedFromWorkspace(unnamedWorkspaceSender, false)
	}
	return receivedFromWorkspace(name, true)
}

// recordedSenders reads the recorded sender of every turn a history page
// names, BEFORE the resolver's lock is taken. A FAILED READ IS RECORDED, NEVER
// SWALLOWED, and the page still draws: an agent-sent prompt of the page is
// headed by a workspace the daemon cannot name until the next replay.
func (r *resolver) recordedSenders(ws ids.WorkspaceID, turns []ids.TurnID) map[ids.TurnID]ids.WorkspaceID {
	return readRecorded(r, ws, turns, r.deps.TurnSenders, "daemon.feed.turn_senders_unreadable",
		logsite.Msg("the replayed turns' recorded senders could not be read; their agent-sent prompts are headed by a workspace the daemon cannot name"))
}

// THE SENDER'S END OF A PROMPT ITS AGENT SENT ANOTHER WORKSPACE. The daemon
// takes the send itself (zettel.v1.SubmitPrompt naming `sent_by`), so it
// draws the sent row in the sender's root feed at that moment, headed by the
// recipient workspace's name then a right arrow, as a send reaching another
// workspace is (sentToPeerSession), or by every recipient's name when the one
// send went to several (sentToWorkspaces). The row is DURABLE, so a restart draws it
// where it stood, and it carries NO turn: it is the daemon's record of the
// send, and a durable row stamped with a turn would keep that turn's working
// wave after the turn ended.

// SentFate is how an agent-sent prompt fared, as the sender's row states it.
type SentFate struct {
	// Queued reports the prompt was held behind the recipient's running work.
	Queued bool
	// Refused, when set, is the daemon's sentence for why the send was
	// refused; nothing reached the recipient.
	Refused *string
}

// SentTo is one workspace an agent's prompt was put to: its workspace name, and
// how the send fared there.
type SentTo struct {
	Name string
	Fate SentFate
}

// SentPrompt draws the row SENDER's feed shows for a prompt its agent sent
// every workspace of TO, under the send's idempotency KEY. ONE SEND IS ONE ROW
// however many workspaces it went to: a call naming more of them redraws it.
// A send to nobody is a bug in the caller.
func (r *resolver) SentPrompt(sender ids.WorkspaceID, key string, said *conversationv1.UserSaid, to []SentTo) {
	r.prime(sender)
	if len(to) == 0 {
		panic("feed: a sent prompt names no workspace it was sent to")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	at := placement{feed: feedid.Feed{Root: true}, pin: pinSettle}
	s, ok := r.stateOf(sender)
	if !ok {
		r.recordLateSent(sender, at, func(s *wsState) *frontendv1.FeedRow {
			return r.sentRow(s, key, said, to)
		})
		return
	}
	row := r.sentRow(s, key, said, to)
	last := to[len(to)-1]
	r.logger(sender).Debug("daemon.feed.sent_prompt",
		"a prompt this workspace's agent sent was drawn as its sent row, naming every workspace it was put to so far",
		dlog.Context{"recipients": len(to), "recipient": last.Name, "idempotency_key": key, "queued": last.Fate.Queued, "refused": last.Fate.Refused != nil})
	var written bool
	r.upsertDurable(s, at, row, &written)
}

// sentRow composes SentPrompt's row for sender S. Called with r.mu held.
func (r *resolver) sentRow(s *wsState, key string, said *conversationv1.UserSaid, to []SentTo) *frontendv1.FeedRow {
	prompt := &frontendv1.FeedAgentPrompt{
		Body: &frontendv1.FeedAgentPromptBody{Blocks: agentBlocks(r.drawUserBlocks(s, said.GetContent()))},
	}
	if len(to) > 1 {
		prompt.Address = sentToWorkspaces(to)
	} else {
		prompt.Address = sentToPeerSession(to[0].Name, &frontendv1.FeedAgentPromptAddressPeerSession{
			Recipient: &frontendv1.FeedAgentPromptAddressPeerSession_Workspace{Workspace: &frontendv1.FeedAgentPromptAddressPeerSessionWorkspace{}},
		})
		switch fate := to[0].Fate; {
		case fate.Refused != nil:
			prompt.Delivery = &frontendv1.FeedAgentPrompt_Refused{Refused: sentRefused(*fate.Refused)}
		case fate.Queued:
			prompt.Delivery = &frontendv1.FeedAgentPrompt_QueuedToLive{QueuedToLive: &frontendv1.FeedAgentPromptQueuedToLive{}}
		}
	}
	return &frontendv1.FeedRow{
		Id:  r.rowID(s.id, feedid.Feed{Root: true}, feedid.RowKey{Kind: feedid.KindPrompt, ID: key, Sub: "sent"}),
		Row: &frontendv1.FeedRow_AgentPrompt{AgentPrompt: prompt},
	}
}

// sentToWorkspaces is the header of a prompt that went out to every workspace
// of TO at once.
func sentToWorkspaces(to []SentTo) *frontendv1.FeedAgentPromptAddress {
	workspaces := &frontendv1.FeedAgentPromptAddressWorkspaces{}
	for _, t := range to {
		recipient := &frontendv1.FeedAgentPromptAddressWorkspacesRecipient{Name: &frontendv1.FeedAgentPromptAddressName{Text: t.Name}}
		switch {
		case t.Fate.Refused != nil:
			recipient.Delivery = &frontendv1.FeedAgentPromptAddressWorkspacesRecipient_Refused{Refused: sentRefused(*t.Fate.Refused)}
		case t.Fate.Queued:
			recipient.Delivery = &frontendv1.FeedAgentPromptAddressWorkspacesRecipient_QueuedToLive{QueuedToLive: &frontendv1.FeedAgentPromptQueuedToLive{}}
		}
		workspaces.Recipients = append(workspaces.Recipients, recipient)
	}
	return &frontendv1.FeedAgentPromptAddress{
		Direction: &frontendv1.FeedAgentPromptAddress_Sent{Sent: &frontendv1.FeedAgentPromptAddressSent{
			Recipient: &frontendv1.FeedAgentPromptAddressSent_Workspaces{Workspaces: workspaces},
		}},
	}
}

// sentRefused is a refused send's WHY as the row states it.
func sentRefused(why string) *frontendv1.FeedAgentPromptRefused {
	return &frontendv1.FeedAgentPromptRefused{Reason: &frontendv1.FeedAgentPromptRefusalReason{Text: why}}
}
