package feed

import (
	"context"
	"reflect"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/viewquiet"
)

// quietGate puts the harness's resolver behind a quiet gate, followed as the
// constructor follows Deps.Quiet.
func (h *harness) quietGate() *viewquiet.Gate {
	gate := viewquiet.New(nil)
	h.resolver.deps.Quiet = gate
	gate.Follow(QuietViewName, h.resolver.followQuiet)
	return gate
}

func TestAQuietFeedHoldsItsRowsAndReleasesEachOnceAtItsCurrentState(t *testing.T) {
	// Arrange
	h := newHarness(t)
	gate := h.quietGate()
	_, token := h.openPage(rootFeed(), "reader-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tail, err := h.resolver.Tail(ctx, testWorkspace, rootFeed(), token)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	rows := tailRows(ctx, tail)
	gate.Set(true)
	h.deliverPrompt("turn-1", "while the lid is closed")
	h.deliverPrompt("turn-2", "also while closed")

	// Act
	gate.Set(false)
	h.deliverPrompt("turn-3", "after the lid opened")

	// Assert: the held rows come once each, then the live one, nothing else.
	var got []string
	for range 3 {
		got = append(got, (<-rows).GetId().GetValue())
	}
	want := []string{h.promptRowID("turn-1"), h.promptRowID("turn-2"), h.promptRowID("turn-3")}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tail rows = %q, want %q", got, want)
	}
}

func TestAQuietFeedStillFilesItsLog(t *testing.T) {
	// Arrange
	h := newHarness(t)
	gate := h.quietGate()
	_, token := h.openPage(rootFeed(), "reader-1")
	gate.Set(true)
	h.deliverPrompt("turn-1", "while the lid is closed")

	// Act: a tail opened from the earlier pin replays the logged row.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	gate.Set(false)
	tail, err := h.resolver.Tail(ctx, testWorkspace, rootFeed(), token)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}

	// Assert
	if row := <-tailRows(ctx, tail); row.GetId().GetValue() != h.promptRowID("turn-1") {
		t.Fatalf("replayed row = %q, want turn-1's", row.GetId().GetValue())
	}
}

func TestHoldQuietKeepsEachRowOnceAtItsLatestAndEveryHeldChange(t *testing.T) {
	// Arrange
	f := &feedState{}
	row := func(id, text string) Publication {
		return Publication{Row: &frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: id}, Order: &frontendv1.FeedRowOrder{Key: text}}}
	}
	held := Publication{Held: &zettelv1.WatchFeedHeldChange{}}

	// Act
	holdQuiet(f, row("a", "first"))
	holdQuiet(f, row("b", "only"))
	holdQuiet(f, held)
	holdQuiet(f, row("a", "latest"))
	holdQuiet(f, held)

	// Assert
	var got []string
	for _, pub := range f.quietHeld {
		switch {
		case pub == nil:
		case pub.Row != nil:
			got = append(got, pub.Row.GetId().GetValue()+":"+pub.Row.GetOrder().GetKey())
		default:
			got = append(got, "held")
		}
	}
	want := []string{"b:only", "held", "a:latest", "held"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("held = %q, want %q", got, want)
	}
}

func TestAQuietFeedReleasesATabBeforeTheTabsItHolds(t *testing.T) {
	// Arrange: a merge's tests tab and its run are drawn while the lid is
	// closed, and the tests tab is drawn again after the run.
	h := newHarness(t)
	gate := h.quietGate()
	lease := ids.LeaseID("lease-7")
	merge := feedid.Feed{Merge: &lease}
	_, token := h.openPage(merge, "reader-1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	tail, err := h.resolver.Tail(ctx, testWorkspace, merge, token)
	if err != nil {
		t.Fatalf("Tail: %v", err)
	}
	rows := tailRows(ctx, tail)
	tab := func(sub, words string, parent *frontendv1.FeedId) *frontendv1.FeedId {
		id := h.resolver.rowID(testWorkspace, merge, feedid.RowKey{Kind: feedid.KindMergeTab, ID: "lease-7", Sub: sub})
		row := &frontendv1.FeedRow{Id: id, Row: &frontendv1.FeedRow_MergeTab{MergeTab: &frontendv1.FeedMergeTab{
			Label: &frontendv1.FeedMergeTabLabel{Words: &frontendv1.FeedMergeTabLabel_Text{Text: words}, Round: 1},
		}}}
		if parent != nil {
			row.Parent = &frontendv1.FeedRowParent{Row: parent}
		}
		h.resolver.UpsertSynthesized(testWorkspace, merge, row)
		return id
	}
	gate.Set(true)
	tests := tab("tests:1", "tests", nil)
	run := tab("tests_run:1", "run 1", tests)
	tab("tests:1", "tests settled", nil)

	// Act
	gate.Set(false)

	// Assert
	var got []string
	for range 2 {
		row := <-rows
		got = append(got, row.GetId().GetValue()+" "+row.GetMergeTab().GetLabel().GetText())
	}
	want := []string{tests.GetValue() + " tests settled", run.GetValue() + " run 1"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("tail rows = %q, want %q", got, want)
	}
}

func TestParentsFirstOrdersHeldPublications(t *testing.T) {
	row := func(id, parent string) Publication {
		r := &frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: id}}
		if parent != "" {
			r.Parent = &frontendv1.FeedRowParent{Row: &frontendv1.FeedId{Value: parent}}
		}
		return Publication{Row: r}
	}
	removal := func(id string) Publication {
		return Publication{Row: &frontendv1.FeedRow{Id: &frontendv1.FeedId{Value: id},
			Row: &frontendv1.FeedRow_Removed{Removed: &frontendv1.FeedRowRemoved{}}}}
	}
	change := Publication{Held: &zettelv1.WatchFeedHeldChange{}}
	tests := []struct {
		name string
		pubs []Publication
		want []string
	}{
		{name: "nothing held", pubs: nil, want: nil},
		{name: "rows with no parent keep their order", pubs: []Publication{row("a", ""), change, row("b", "")}, want: []string{"a", "held", "b"}},
		{name: "a parent drawn again goes before its child", pubs: []Publication{row("p", ""), row("c", "p"), row("p", "")}, want: []string{"p", "c"}},
		{name: "every ancestor goes first", pubs: []Publication{row("c", "p"), row("p", "g"), row("g", "")}, want: []string{"g", "p", "c"}},
		{name: "a parent not held is the reader's already", pubs: []Publication{row("c", "p"), row("a", "")}, want: []string{"c", "a"}},
		{name: "a parent's removal stays where it was made", pubs: []Publication{row("c", "p"), removal("p")}, want: []string{"c", "p"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := &feedState{}
			for _, pub := range tt.pubs {
				holdQuiet(f, pub)
			}

			// Act
			ordered := parentsFirst(f.quietHeld, f.quietSlot)

			// Assert
			var got []string
			for _, pub := range ordered {
				if pub.Row == nil {
					got = append(got, "held")
					continue
				}
				got = append(got, pub.Row.GetId().GetValue())
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("ordered = %q, want %q", got, tt.want)
			}
		})
	}
}
