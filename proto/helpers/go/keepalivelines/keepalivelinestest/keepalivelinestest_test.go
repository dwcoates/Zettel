package keepalivelinestest

import (
	"testing"

	"google.golang.org/protobuf/proto"

	storev1 "zettel/proto/store/v1"
)

func cursor(offset int64, keepalive *storev1.CursorKeepalive) *storev1.CursorState {
	return &storev1.CursorState{FileId: "f", Offset: offset, Keepalive: keepalive}
}

func TestKeptServesTheLinesOnlyWhileTheyAreComplete(t *testing.T) {
	lines := func(deltas ...uint64) *storev1.CursorKeepalive {
		return &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Lines{Lines: &storev1.CursorKeepaliveLines{OffsetDeltas: deltas}}}
	}
	unchanged := &storev1.CursorKeepalive{Statement: &storev1.CursorKeepalive_Unchanged{Unchanged: &storev1.CursorKeepaliveUnchanged{}}}
	cases := []struct {
		name            string
		before, advance *storev1.CursorState
		want            *storev1.CursorKeepalive
	}{
		{name: "a file's first statement", advance: cursor(100, lines(10)), want: lines(10)},
		{name: "a new set", before: cursor(100, lines(10)), advance: cursor(200, lines(10, 90)), want: lines(10, 90)},
		{name: "unchanged", before: cursor(100, lines(10)), advance: cursor(200, unchanged), want: lines(10)},
		{name: "unchanged with no set held", before: cursor(100, nil), advance: cursor(200, unchanged)},
		{name: "unchanged as a file's first advance", advance: cursor(200, unchanged)},
		{name: "neither", before: cursor(100, lines(10)), advance: cursor(200, nil)},
		{name: "neither, at the same offset", before: cursor(100, lines(10)), advance: cursor(100, nil), want: lines(10)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			kept := Kept(tc.before, tc.advance)

			// Assert.
			if !proto.Equal(kept.GetKeepalive(), tc.want) || (kept.GetKeepalive() == nil) != (tc.want == nil) {
				t.Errorf("kept = %v, want %v", kept.GetKeepalive(), tc.want)
			}
			if kept.GetOffset() != tc.advance.GetOffset() {
				t.Errorf("offset = %d, want the advance's %d", kept.GetOffset(), tc.advance.GetOffset())
			}
		})
	}
}
