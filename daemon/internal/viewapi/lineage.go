package viewapi

import (
	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
)

// A FORK'S INHERITED PAST IS ITS PARENT'S BOOK (docs/design/protobuf-design/
// fork-lineage.md).
//
// A forked workspace's own book holds only what the fork itself said: the file
// plane never stores the records the vendor's fork copied from the parent. The
// conversation it inherited is read from the PARENT's book, bounded to the fork
// point, and — when the parent is itself a fork — from the grandparent's below
// that, one segment per generation. The root feed's page walk reads the fork's
// own book to its start and then each segment in turn (book.go).
//
// INHERITED ROWS ARE DRAWN BY THE SAME FUNCTIONS AS EVERY OTHER ROW, so they
// read exactly as the parent's feed draws them (the owner's principle): their
// final answers, caps and turn endings come from the parent's own prompts and
// terminals, which are on those pages. Two things alone mark them:
//
//   - They are drawn in the inherited PLANE, which orders them below everything
//     the fork has of its own and keeps them off the live push: pages serve
//     them, as a reader's "load more" asks for them.
//   - Their agent is a segment's book rather than the fork's main agent, and it
//     is a ROOT agent all the same: the parent's main agent's rows are the root
//     feed's rows in the fork too (agentFeed, rootFeedAgent).

// LineageSegment is one generation of a fork's inherited past: a book, read up
// to a bound, without the turns the fork did not inherit.
type LineageSegment struct {
	// Workspace is the workspace whose turns the book's entries are: the
	// parent, whose durable turn records (closes) describe them.
	Workspace ids.WorkspaceID
	// Book is the agent the parent's history is filed under.
	Book *conversationv1.AgentId
	// ThroughMs is the inclusive upper bound, epoch ms, on the places of the
	// book's inherited entries.
	ThroughMs int64
	// Uninherited are the parent's turns open at the fork, and those rolled
	// back before it: an entry of one of them is not the fork's, wherever it is
	// placed.
	Uninherited map[ids.TurnID]bool
}
