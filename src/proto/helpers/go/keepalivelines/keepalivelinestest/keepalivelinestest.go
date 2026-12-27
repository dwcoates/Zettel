// Package keepalivelinestest is what a fake store needs to keep a cursor's
// keep-alive lines as the real one does.
package keepalivelinestest

import (
	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
)

// Kept is the cursor a store serves after `advance`, when it served `before`
// until then (nil for a file it had no cursor of). Neither argument is changed.
//
// An advance that states the lines is served with them. One that says
// "unchanged" is served with the lines the store served before, and one that
// says neither is served with them only if it did not move the offset.
func Kept(before, advance *storev1.CursorState) *storev1.CursorState {
	kept := proto.Clone(advance).(*storev1.CursorState)
	if advance.GetKeepalive().GetLines() != nil {
		return kept
	}
	kept.Keepalive = nil
	unmoved := before != nil && before.GetOffset() == advance.GetOffset()
	if advance.GetKeepalive().GetUnchanged() != nil || unmoved {
		kept.Keepalive = proto.Clone(before.GetKeepalive()).(*storev1.CursorKeepalive)
	}
	return kept
}
