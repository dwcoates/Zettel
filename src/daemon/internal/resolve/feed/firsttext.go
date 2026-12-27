package feed

import (
	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
)

// THE FIRST TEXT OF A PROMPT'S ANSWER IS TIMED BY THE PAGE THAT DRAWS IT
// (first_text_drawn in src/proto/vocab/latencies.json). The shim stamps the instant
// it received the text on the fragment that carries it
// (conversation.v1.AgentResponseUpdate.first_text_received_at_unix_ms); the
// publication that first draws that fragment carries the instant to every tail
// open at that moment, and nothing keeps it: not the row, not the feed's log,
// not the quiet gate's held rows. So a page that reads the row later, from a
// page, a re-open or a resumed watch, is handed no instant to time.

// firstText is the instant the fragment being drawn carries, and the row it
// draws.
type firstText struct {
	row          string
	receivedAtMs int64
}

// noteFirstText keeps RESPONSE's receipt instant for the publication of ROW,
// when it carries one and is drawn as it arrives. A history replay draws the
// text again rather than for the first time.
func (s *wsState) noteFirstText(row *frontendv1.FeedId, response *conversationv1.AgentResponse) {
	update := response.GetUpdate()
	if s.plane != planeLive || update == nil || update.FirstTextReceivedAtUnixMs == nil {
		return
	}
	s.firstText = &firstText{row: row.GetValue(), receivedAtMs: update.GetFirstTextReceivedAtUnixMs()}
}

// takeFirstText answers the instant ROW's publication carries, zero for none.
// It is taken once.
func (s *wsState) takeFirstText(row *frontendv1.FeedId) int64 {
	if s.firstText == nil || s.firstText.row != row.GetValue() {
		return 0
	}
	at := s.firstText.receivedAtMs
	s.firstText = nil
	return at
}

// dropFirstText forgets the instant once the fragment carrying it is drawn: a
// row the feed did not publish then (withheld, unchanged) is not timed when it
// is published for another reason later.
func (s *wsState) dropFirstText() { s.firstText = nil }
