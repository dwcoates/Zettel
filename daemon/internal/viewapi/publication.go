package viewapi

import (
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// Publication is one entry of a feed's publication log: what a tail delivers,
// in the order the feed published it. EXACTLY ONE of Row and Held is set.
//
// A ROW AND A HELD-SECTION CHANGE SHARE ONE LOG because a held item settling
// into a row is ONE change of the root feed (feed_held.proto): carried on one
// log under one watch-token pin, a reader can never apply the row without the
// section it left, or the section without the row it became.
type Publication struct {
	// Row is a row upsert or a row removal.
	Row *frontendv1.FeedRow
	// Held is a change of the root feed's held section, with the rows that
	// moved between the section and the feed in the same change. Only the
	// root feed publishes one.
	Held *zettelv1.WatchFeedHeldChange
	// FirstTextReceivedAtMs is set beside a Row that first draws a prompt's
	// first response text, as it is handed to the tails open at that moment:
	// when the shim received the text, in Unix milliseconds. Zero on every
	// other publication, and on every one a tail is handed late (firsttext.go).
	FirstTextReceivedAtMs int64
}

// Untimed answers PUB as whatever keeps it for a later tail takes it.
func (pub Publication) Untimed() Publication {
	pub.FirstTextReceivedAtMs = 0
	return pub
}
