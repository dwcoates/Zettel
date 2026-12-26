package server

import (
	"context"
	"sync"

	frontendv1 "zettel/proto/frontend/v1"
	learnv1 "zettel/proto/learn/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/publish"
)

// WHAT THE NEXT PROMPT REFERS TO, told to Emacs as state
// (zettel.v1.HostWorkspaceNextPromptReference), so a prompt the daemon did not
// take is held with what it referred to when it was sent.
//
// The question, the highlight and the selection each have their own holder
// (response_question.go, response_text.go, select_feed_row.go). Every one of
// them states its change here WHILE IT HOLDS ITS OWN LOCK, so the order the
// changes are published in is the order they were made. nextPrompts takes no
// other lock while it holds its own, so no order of the two can deadlock.

// nextPrompts is what each workspace's next prompt refers to.
type nextPrompts struct {
	mu   sync.Mutex
	held map[ids.WorkspaceID]*nextPrompt
	// released are the workspaces whose entry went for good (release).
	released map[ids.WorkspaceID]bool
}

// nextPrompt is one workspace's: what it holds, and the topic told what its
// next prompt refers to of it.
type nextPrompt struct {
	parts nextPromptParts
	topic publish.Topic[*zettelv1.HostWorkspaceNextPromptReference]
}

// nextPromptParts is everything a workspace holds that its next prompt could
// refer to, each nil when nothing of its kind is held.
type nextPromptParts struct {
	question  *frontendv1.FeedId
	highlight *responseHighlight
	selection *frontendv1.FeedId
}

func newNextPrompts() *nextPrompts {
	return &nextPrompts{held: map[ids.WorkspaceID]*nextPrompt{}, released: map[ids.WorkspaceID]bool{}}
}

// reference is the one PARTS the daemon acts on, in the order SubmitPrompt
// takes them: the question, then the highlight, then the selection.
func (p nextPromptParts) reference() *zettelv1.HostWorkspaceNextPromptReference {
	switch {
	case p.question != nil:
		return &zettelv1.HostWorkspaceNextPromptReference{Reference: &zettelv1.HostWorkspaceNextPromptReference_Question{
			Question: &zettelv1.HostWorkspaceNextPromptReferenceQuestion{Row: p.question},
		}}
	case p.highlight != nil:
		return &zettelv1.HostWorkspaceNextPromptReference{Reference: &zettelv1.HostWorkspaceNextPromptReference_ResponseWords{
			ResponseWords: &zettelv1.HostWorkspaceNextPromptReferenceResponseWords{Row: p.highlight.row, Words: p.highlight.words},
		}}
	case p.selection != nil:
		return &zettelv1.HostWorkspaceNextPromptReference{Reference: &zettelv1.HostWorkspaceNextPromptReference_Reply{
			Reply: &zettelv1.HostWorkspaceNextPromptReferenceReply{Row: p.selection},
		}}
	}
	return noReference()
}

// noReference is a next prompt that refers to nothing.
func noReference() *zettelv1.HostWorkspaceNextPromptReference {
	return &zettelv1.HostWorkspaceNextPromptReference{Reference: &zettelv1.HostWorkspaceNextPromptReference_None{
		None: &zettelv1.HostWorkspaceNextPromptReferenceNone{},
	}}
}

// change applies CHANGE to what WS holds and publishes what its next prompt
// now refers to; a change that leaves the reference as it was publishes
// nothing (publish.Topic drops an equal value).
func (n *nextPrompts) change(ws ids.WorkspaceID, change func(*nextPromptParts)) {
	n.mu.Lock()
	defer n.mu.Unlock()
	next := n.ofLocked(ws)
	change(&next.parts)
	next.topic.Publish(next.parts.reference())
}

// ofLocked answers WS's next prompt, minting it on first use with its
// topic already told what it refers to, so a subscriber is always handed a
// value first. A released workspace whose entry went is answered a retired
// one, kept nowhere, as perWorkspace answers. The caller holds n.mu.
func (n *nextPrompts) ofLocked(ws ids.WorkspaceID) *nextPrompt {
	if n.released[ws] && n.held[ws] == nil {
		next := &nextPrompt{}
		next.topic.RetireWhenIdle(func() {})
		return next
	}
	next, minted := entryOf(n.held, ws)
	if minted {
		next.topic.Publish(next.parts.reference())
	}
	return next
}

// release drops WS's next prompt with its topic's last subscriber, at once
// when it has none, and mints it no other.
func (n *nextPrompts) release(ws ids.WorkspaceID) {
	n.mu.Lock()
	n.released[ws] = true
	next := n.held[ws]
	n.mu.Unlock()
	if next == nil {
		return
	}
	next.topic.RetireWhenIdle(func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		delete(n.held, ws)
	})
}

// subscribe follows what WS's next prompt refers to, from what it is now.
func (n *nextPrompts) subscribe(ctx context.Context, ws ids.WorkspaceID) (<-chan *zettelv1.HostWorkspaceNextPromptReference, func()) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.ofLocked(ws).topic.SubscribeStream(ctx)
}

// chatReference is what a chat thread's next question refers to: the answer it
// is asked of, and nothing while the thread has none.
func chatReference(from *learnv1.NodeParent) *zettelv1.HostWorkspaceNextPromptReference {
	node := from.GetNode()
	if node == nil {
		return noReference()
	}
	return &zettelv1.HostWorkspaceNextPromptReference{Reference: &zettelv1.HostWorkspaceNextPromptReference_ChatNode{
		ChatNode: &zettelv1.HostWorkspaceNextPromptReferenceChatNode{Node: node.GetNode(), Quote: node.GetQuote()},
	}}
}

// nextPromptPush is REFERENCE as the host watch's push.
func nextPromptPush(reference *zettelv1.HostWorkspaceNextPromptReference) *zettelv1.WatchHostWorkspaceResponse {
	return &zettelv1.WatchHostWorkspaceResponse{
		Push: &zettelv1.WatchHostWorkspaceResponse_NextPromptReference{NextPromptReference: reference},
	}
}
