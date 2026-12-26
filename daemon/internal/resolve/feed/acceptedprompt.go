package feed

import (
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// DrawAcceptedPrompt draws an accepted prompt's row the instant the prompt queue
// accepts it, so the person sees what they said without waiting for the shim.
//
// IT IS THE ONLY DRAW A LIVE SESSION GETS: nothing brings a delivered user
// prompt back on the watch, so it draws through the same functions a replayed
// prompt does (PromptRow, DrawUserBlocks). A draw of its own once dropped every
// image block, for the whole live session. The sentinel spans are STRIPPED from
// the drawn text; the full text stays on the record and on what the shim
// received. An origin that draws no row (PromptRowHidden) draws none here.
func (r *resolver) DrawAcceptedPrompt(ws ids.WorkspaceID, turn ids.TurnID, origin conversationv1.PromptOrigin, said *conversationv1.UserSaid) {
	r.prime(ws)
	if PromptRowHidden(origin) {
		return
	}
	// THE HEADER IS THE FEED'S, read off the sender the queue handed over with
	// the turn (HandTurn), so this row and the replayed draw name one sender.
	header := r.PromptHeader(ws, turn, origin)
	link := func(parsed *frontendv1.ParsedProse) { r.DrawLinks(ws, parsed) }
	blocks := DrawUserBlocks(said.GetContent(), r.deps.StripSentinels, r.resolveImage, link, r.RecentCodeSpans(ws), r.deps.Log.Global())
	row := PromptRow(origin, header, said, blocks)
	row.Turn = &conversationv1.TurnId{Value: string(turn)}
	// THE ACCEPTED PROMPT LANDS WHERE ITS TURN DRAWS, never unconditionally on
	// the root feed: a merge's own prompt belongs in its tab and the user's on
	// the root, and the resolver's own draw of the same row key lands there too,
	// so the accepted row and the draw are one row.
	r.UpsertAtTurnAddress(ws, turn, feedid.RowKey{Kind: feedid.KindPrompt, ID: string(turn)}, row)
}
