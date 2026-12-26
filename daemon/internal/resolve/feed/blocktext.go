package feed

import (
	"strings"

	"zettel/daemon/internal/state/displaystate"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/prose"
)

// THE TEXT OF AN OPEN BLOCK, response and thinking alike, is kept here from two
// kinds of frame (docs/optimization/STORE.md, "In the daemon"):
//
//   - A START says everything that has arrived so far. The store serves it to a
//     book opened in the middle of a block, so a block can start more than once.
//   - A FRAGMENT says where it begins: the length, in UTF-8 bytes, of the text
//     before it. It is placed there, never appended blindly.
//
// A FRAGMENT PAST THE TEXT HELD IS A BROKEN GUARANTEE: the store hands out a
// block's start with its text before any fragment a reader could miss the text
// of. It is recorded, and the bubble stands as it is until the block's next start
// or its closing frame, which restates the whole. The watch is never opened again
// for it: the new one could miss a write to a line already served.

// holdsStart answers whether a start carrying TEXT adds nothing to a block
// already begun: the same start served again.
func (p *proseState) holdsStart(text string) bool {
	return p.begun && strings.HasPrefix(p.markdown, text)
}

// takeStart takes a start's TEXT as the block's text so far. A start whose text
// is a beginning of the text held leaves it as it is, so a start never shortens
// a block. One that changes the text begins the measuring of its arrival speed
// again: its text came all at once.
func (p *proseState) takeStart(text string) {
	p.begun = true
	if strings.HasPrefix(p.markdown, text) {
		return
	}
	p.markdown = text
	p.gapRecorded = false
	resetPacing(p)
}

// arrivingBubble is an open block's bubble with all the text it holds, prose and
// reasoning alike. PACED says it carries the speed the page reveals new text at.
func (r *resolver) arrivingBubble(s *wsState, fold *proseState, pace revealSource, paced bool) *frontendv1.FeedResponse_Update {
	update := &frontendv1.FeedResponseUpdate{
		Prose: &frontendv1.FeedResponseProse{Prose: r.parsedProse(s, fold.markdown, prose.Arriving)},
	}
	if paced {
		update.RevealPace = r.revealPace(pace)
	}
	return &frontendv1.FeedResponse_Update{Update: update}
}

// takeFragment places one fragment of AGENT's block UNIT in its fold, and
// answers whether the fold took it. BEGINSAT is the length of the block's text
// before the fragment, nil from a shim too old to state one, whose fragment is
// appended.
func (r *resolver) takeFragment(s *wsState, agent *conversationv1.AgentId, unit string, kind displaystate.RevealKind, fold *proseState, beginsAt *uint64, text string) bool {
	fold.begun = true
	if beginsAt != nil {
		held, begins := uint64(len(fold.markdown)), *beginsAt
		if begins != held {
			ctx := dlog.Context{
				"unit": unit, "kind": string(kind), "agent": agent.GetValue(),
				"begins_at": begins, "bytes": len(text), "held_bytes": held,
			}
			if begins < held && uint64(len(text)) <= held-begins {
				r.logger(s.id).Debug("daemon.feed.fragment_covered",
					"a streamed fragment is already in the text held; it adds nothing", ctx)
				return false
			}
			r.fragmentMisplaced(s, fold, ctx)
			return false
		}
	}
	fold.markdown += text
	return true
}

// fragmentMisplaced records a fragment that does not begin where the held text
// ends: some of the block's text never reached this resolver.
//
// ONE ERROR PER GAP: every fragment after a hole is past it too, so the rest are
// recorded at DEBUG until a start that brings more text ends the gap (takeStart).
func (r *resolver) fragmentMisplaced(s *wsState, fold *proseState, ctx dlog.Context) {
	log := r.logger(s.id)
	switch {
	case s.plane != planeLive:
		// A PAGE HOLDS ROWS, NOT A STREAM: a row that is a fragment was written
		// by a store too old to hold the text, and no row holds the rest.
		log.Info("daemon.feed.fragment_without_its_text",
			"a page's row holds a fragment whose earlier text no row holds; it adds nothing to the bubble", ctx)
	case fold.gapRecorded:
		log.Debug("daemon.feed.fragment_misplaced",
			"another streamed fragment is past the text held; the gap was already recorded", ctx)
	default:
		fold.gapRecorded = true
		log.Error("daemon.feed.fragment_misplaced",
			"a streamed fragment does not begin where the text held ends; the bubble stands as it is until the block's next start or its closing frame", ctx)
	}
}
