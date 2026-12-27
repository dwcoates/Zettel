package feed

import (
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"
)

// logFeed is a feed with nothing but a publication log.
func logFeed(retention int) *feedState {
	return &feedState{runs: map[string]*rowRun{}, retention: retention}
}

// saidRow is a response row saying TEXT at KEY.
func saidRow(id, key, text string) *frontendv1.FeedRow {
	return &frontendv1.FeedRow{
		Id:       &frontendv1.FeedId{Value: id},
		Order:    &frontendv1.FeedRowOrder{Key: key},
		Revision: &frontendv1.FeedRowRevision{Digest: text},
		Row:      &frontendv1.FeedRow_Activity{Activity: &frontendv1.FeedTurnActivity{Unit: &frontendv1.FeedTurnActivity_Response{Response: &frontendv1.FeedResponse{}}}},
	}
}

// cutRow is a separation that cut the context above KEY.
func cutRow(id, key, text string) *frontendv1.FeedRow {
	return &frontendv1.FeedRow{
		Id:       &frontendv1.FeedId{Value: id},
		Order:    &frontendv1.FeedRowOrder{Key: key},
		Revision: &frontendv1.FeedRowRevision{Digest: text},
		Row: &frontendv1.FeedRow_Separation{Separation: &frontendv1.FeedSessionSeparation{
			Kind: &frontendv1.FeedSessionSeparation_Cleared{},
		}},
	}
}

func said(id, key, text string) Publication { return Publication{Row: saidRow(id, key, text)} }

func gone(id, key string) Publication {
	return Publication{Row: removalRow(id, key, &frontendv1.FeedRowRemoved{})}
}

// heldWith is a held-section change naming ITEM as what the section holds,
// carrying ROWS.
func heldWith(item string, rows ...*frontendv1.FeedRow) Publication {
	return Publication{Held: &zettelv1.WatchFeedHeldChange{
		Held: &frontendv1.FeedHeld{Items: []*frontendv1.FeedHeldItem{{Id: &frontendv1.FeedId{Value: item}}}},
		Rows: rows,
	}}
}

// pageReader applies publications as a page does (src/webapp/src/feed/feed-view.ts):
// a row it holds is replaced where it stands, or moved once when it leaves the
// feed's bottom; a row it never held goes in at its key, unless that is above
// everything it holds while older pages remain, which is history it has not
// loaded; a first drawn cut drops every row above it; a removal drops the row.
type pageReader struct {
	rows []*frontendv1.FeedRow
	held string
	// olderPages is whether the page has older pages still to load.
	olderPages bool
}

func (p *pageReader) at(id string) int {
	return slices.IndexFunc(p.rows, func(row *frontendv1.FeedRow) bool { return row.GetId().GetValue() == id })
}

func (p *pageReader) insert(row *frontendv1.FeedRow) int {
	at := 0
	for at < len(p.rows) && p.rows[at].GetOrder().GetKey() <= row.GetOrder().GetKey() {
		at++
	}
	p.rows = slices.Insert(p.rows, at, row)
	return at
}

func (p *pageReader) upsert(row *frontendv1.FeedRow) {
	at := p.at(row.GetId().GetValue())
	switch {
	case row.GetRemoved() != nil:
		if at >= 0 {
			p.rows = slices.Delete(p.rows, at, at+1)
		}
		return
	case at >= 0 && p.rows[at].GetOrder().GetKey() == row.GetOrder().GetKey():
		p.rows[at] = row
		return
	case at >= 0:
		p.rows = slices.Delete(p.rows, at, at+1)
		p.insert(row)
		return
	case p.olderPages && len(p.rows) > 0 && row.GetOrder().GetKey() < p.rows[0].GetOrder().GetKey():
		return
	}
	if at := p.insert(row); cutsContext(row) {
		p.rows = p.rows[at:]
	}
}

func (p *pageReader) apply(pubs []Publication) {
	for _, pub := range pubs {
		for _, row := range rowsOf(pub) {
			p.upsert(row)
		}
		if pub.Held != nil {
			p.held = pub.Held.GetHeld().GetItems()[0].GetId().GetValue()
		}
	}
}

// state spells what the page shows, for comparison.
func (p *pageReader) state() string {
	var b strings.Builder
	for _, row := range p.rows {
		fmt.Fprintf(&b, "%s@%s=%s ", row.GetId().GetValue(), row.GetOrder().GetKey(), row.GetRevision().GetDigest())
	}
	return b.String() + "held=" + p.held
}

// deliverable is PUBS without the upserts of rows Tail withholds: those that
// stand above the newest standing cut once every one of FULL is published, each
// judged at the key it has by then (withheldFromPush).
func deliverable(pubs, full []Publication) []Publication {
	keys, newestCut := map[string]string{}, ""
	for _, pub := range full {
		for _, row := range rowsOf(pub) {
			keys[row.GetId().GetValue()] = row.GetOrder().GetKey()
			if row.GetRemoved() != nil {
				delete(keys, row.GetId().GetValue())
			}
		}
	}
	for _, pub := range full {
		if key, stands := keys[pub.Row.GetId().GetValue()]; stands && cutsContext(pub.Row) {
			newestCut = max(newestCut, key)
		}
	}
	var out []Publication
	for _, pub := range pubs {
		key, stands := keys[pub.Row.GetId().GetValue()]
		if pub.Row == nil || pub.Row.GetRemoved() != nil || !stands || key >= newestCut {
			out = append(out, pub)
		}
	}
	return out
}

// rowsOf is every row one publication carries, in order.
func rowsOf(pub Publication) []*frontendv1.FeedRow {
	if pub.Row != nil {
		return []*frontendv1.FeedRow{pub.Row}
	}
	return pub.Held.GetRows()
}

// assertEveryPinAgrees files FULL in a log and, for a page that stopped at
// each position in turn, compares what the log's replay leaves it showing
// with what every publication after that position, in order, would.
func assertEveryPinAgrees(t *testing.T, full []Publication) {
	t.Helper()
	f := logFeed(len(full))
	for _, pub := range full {
		appendLog(f, pub)
	}
	for pin := range len(full) + 1 {
		for _, olderPages := range []bool{false, true} {
			readers := [2]pageReader{}
			replay, _ := f.replayAfter(uint64(pin))
			for i, rest := range [][]Publication{full[pin:], replay} {
				readers[i].olderPages = olderPages
				readers[i].apply(deliverable(full[:pin], full[:pin]))
				readers[i].apply(deliverable(rest, full))
			}
			if want, got := readers[0].state(), readers[1].state(); got != want {
				t.Fatalf("a page pinned after %d (older pages: %t) shows\n  %s\nwhere the full log shows\n  %s\nof\n%s", pin, olderPages, got, want, spell(full))
			}
		}
	}
}

// spell lists publications, one a line, for a failure to show.
func spell(pubs []Publication) string {
	var b strings.Builder
	for at, pub := range pubs {
		fmt.Fprintf(&b, "  %d held=%t", at+1, pub.Held != nil)
		for _, row := range rowsOf(pub) {
			fmt.Fprintf(&b, " %s@%s=%s removed=%t", row.GetId().GetValue(), row.GetOrder().GetKey(), row.GetRevision().GetDigest(), row.GetRemoved() != nil)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func TestAReplayLeavesEveryPinShowingWhatTheFullLogWould(t *testing.T) {
	cases := []struct {
		name string
		full []Publication
	}{
		{"a row that streamed", []Publication{said("a", "k1", "1"), said("a", "k1", "2"), said("a", "k1", "3")}},
		{"two rows streaming in turn", []Publication{said("a", "k1", "1"), said("b", "k2", "1"), said("a", "k1", "2"), said("b", "k2", "2")}},
		{"a row removed after it streamed", []Publication{said("a", "k1", "1"), said("a", "k1", "2"), gone("a", "k1")}},
		{"a row removed and drawn again", []Publication{said("a", "k1", "1"), gone("a", "k1"), said("a", "k2", "2"), said("a", "k2", "3")}},
		{"a row that settled from the bottom", []Publication{said("a", "k1", "1"), said("p", "z", "1"), said("b", "k2", "1"), said("p", "k3", "2"), said("c", "k4", "1"), said("p", "k3", "3")}},
		{"a row that settled above the only other row, itself at the bottom", []Publication{said("p", "z1", "1"), said("q", "z2", "1"), said("q", "k1", "2"), said("q", "k1", "3")}},
		// The page's oldest row leaves between two versions of the one after it:
		// handed over at its last version's place, that row would sort above
		// everything the page then holds and be taken for unloaded history.
		{"the oldest row removed between two versions of the next", []Publication{said("a", "k1", "1"), said("c", "k3", "1"), said("b", "k2", "1"), gone("a", "k1"), said("b", "k2", "2")}},
		// The page is emptied between two versions of a row it took for
		// unloaded history the first time.
		{"the only row removed between two versions of an older one", []Publication{said("c", "k3", "1"), said("b", "k2", "1"), gone("c", "k3"), said("b", "k2", "2"), said("d", "k4", "1"), said("b", "k2", "3")}},
		{"the only row removed by a held change between two versions of an older one", []Publication{said("c", "k3", "1"), said("b", "k2", "1"), heldWith("c", removalRow("c", "k3", &frontendv1.FeedRowRemoved{})), said("b", "k2", "2"), said("d", "k4", "1"), said("b", "k2", "3")}},
		{"a cut restated after rows below it", []Publication{said("a", "k1", "1"), cutRowPub("x", "k2", "1"), said("b", "k3", "1"), cutRowPub("x", "k2", "2"), said("b", "k3", "2")}},
		{"a cut removed after a row above it was restated", []Publication{said("a", "k1", "1"), cutRowPub("x", "k2", "1"), said("a", "k1", "2"), gone("x", "k2")}},
		{"a cut removed again", []Publication{said("a", "k1", "1"), cutRowPub("x", "k2", "1"), gone("x", "k2"), said("b", "k3", "1")}},
		{"a held item settling into a row that then changes", []Publication{heldWith("h1"), heldWith("none", saidRow("h1", "k1", "1")), said("h1", "k1", "2"), said("h1", "k1", "3")}},
		// The section takes the row away and gives it back, and only then does
		// it change again: handed over in its first place, the change would be
		// undone by the older version the section carried.
		{"a held change carrying a row between two of its versions", []Publication{said("a", "k1", "1"), heldWith("a", removalRow("a", "k1", &frontendv1.FeedRowRemoved{})), heldWith("none", saidRow("a", "k1", "2")), said("a", "k1", "3")}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) { assertEveryPinAgrees(t, tc.full) })
	}
}

func cutRowPub(id, key, text string) Publication { return Publication{Row: cutRow(id, key, text)} }

// TestAReplayAgreesWithTheFullLogOverMixedPublications draws two hundred feeds
// from fixed seeds: rows streaming, settling, leaving and coming back, cuts
// drawn, restated and removed, and held-section changes that carry rows.
func TestAReplayAgreesWithTheFullLogOverMixedPublications(t *testing.T) {
	for seed := range 200 {
		assertEveryPinAgrees(t, mixedPublications(rand.New(rand.NewSource(int64(seed)))))
	}
}

// mixedPublications draws forty publications of one feed. A row keeps its key
// once placed, except the one move a pinned row makes, as the daemon does.
func mixedPublications(rng *rand.Rand) []Publication {
	keys := map[string]string{}
	cuts := map[string]string{}
	placed := 0
	place := func() string { placed++; return fmt.Sprintf("k%03d", placed) }
	var full []Publication
	for version := range 40 {
		id := fmt.Sprintf("row-%d", rng.Intn(6))
		text := fmt.Sprint(version)
		key, standing := keys[id]
		if !standing {
			key = place()
			if rng.Intn(4) == 0 {
				key = "z-" + id
			}
		} else if strings.HasPrefix(key, "z-") && rng.Intn(2) == 0 {
			key = place()
		}
		switch roll := rng.Intn(10); {
		case roll == 0 && standing:
			delete(keys, id)
			full = append(full, gone(id, key))
		case roll == 1 && standing:
			delete(keys, id)
			full = append(full, heldWith(id, removalRow(id, key, &frontendv1.FeedRowRemoved{})))
		case roll == 2:
			keys[id] = key
			full = append(full, heldWith("none-"+text, saidRow(id, key, text)))
		case roll == 3:
			cut := fmt.Sprintf("cut-%d", rng.Intn(3))
			at, stands := cuts[cut]
			if !stands {
				at = place()
			}
			if stands && rng.Intn(2) == 0 {
				delete(cuts, cut)
				full = append(full, gone(cut, at))
				continue
			}
			cuts[cut] = at
			full = append(full, cutRowPub(cut, at, text))
		default:
			keys[id] = key
			full = append(full, said(id, key, text))
		}
	}
	return full
}

func TestAReplayHandsOverAStreamedRowOnce(t *testing.T) {
	// Arrange
	f := logFeed(10)
	for _, text := range []string{"1", "2", "3"} {
		appendLog(f, said("a", "k1", text))
	}

	// Act
	replay, superseded := f.replayAfter(1)

	// Assert
	if len(replay) != 1 || replay[0].Row.GetRevision().GetDigest() != "3" || superseded != 1 {
		t.Fatalf("replayed %v leaving out %d, want the newest version alone, leaving out 1", replay, superseded)
	}
}

func TestTheLogHoldsOnlyTheNewestVersionOfAStreamedRow(t *testing.T) {
	// Arrange
	f := logFeed(1000)
	rows := map[*frontendv1.FeedRow]bool{}

	// Act
	for version := range 500 {
		appendLog(f, said("a", "k1", fmt.Sprint(version)))
	}

	// Assert: five hundred places, one row.
	for _, entry := range f.log {
		rows[entry.run.newest] = true
		if entry.pub.Row != nil {
			t.Fatalf("the place of sequence %d still holds its own row", entry.seq)
		}
	}
	if len(f.log) != 500 || len(rows) != 1 {
		t.Fatalf("the log has %d places holding %d rows, want 500 holding 1", len(f.log), len(rows))
	}
}

// TestSupersededUpsertsStillCountTowardTheRetention holds the log's oldest
// place to naming the pins it can answer, which Tail refuses the rest by.
func TestSupersededUpsertsStillCountTowardTheRetention(t *testing.T) {
	// Arrange
	f := logFeed(3)

	// Act
	appendLog(f, said("a", "k1", "1"))
	for _, text := range []string{"1", "2", "3"} {
		appendLog(f, said("b", "k2", text))
	}

	// Assert
	if len(f.log) != 3 || f.log[0].seq != 2 {
		t.Fatalf("the log starts at %d with %d places, want 2 with 3", f.log[0].seq, len(f.log))
	}
}

func TestATrimmedPlaceIsClearedFromTheLogsStorage(t *testing.T) {
	// Arrange
	f := logFeed(1)
	appendLog(f, said("a", "k1", "1"))
	f.log = slices.Grow(f.log, 1)
	storage := f.log[:1]

	// Act
	appendLog(f, said("b", "k2", "1"))

	// Assert
	if storage[0] != nil {
		t.Fatalf("the trimmed place still holds %v", storage[0])
	}
}

// TestATailPinnedBeforeAStreamedRowIsHandedItsNewestVersionOnce holds Tail to
// the log's replay, and its record to counting what it left out.
func TestATailPinnedBeforeAStreamedRowIsHandedItsNewestVersionOnce(t *testing.T) {
	// Arrange
	h := newHarness(t)
	_, token := h.openPage(rootFeed(), "reader-1")
	h.deliverPrompt("turn-1", "go")
	h.streamProse("unit-1", "one", " two", " three")
	h.resolver.mu.Lock()
	f := h.resolver.feed(h.resolver.state(testWorkspace), rootFeed())
	newest := map[string]*frontendv1.FeedRow{}
	for id, row := range f.rows {
		newest[id] = row
	}
	published := f.seq
	h.resolver.mu.Unlock()

	// Act
	rows := h.tailFrom(rootFeed(), token)
	seen := map[string]bool{}
	for range newest {
		row := <-rows
		id := row.GetId().GetValue()

		// Assert: each standing row once, exactly as it stands.
		if seen[id] || !proto.Equal(row, newest[id]) {
			t.Fatalf("the tail handed over %v (handed before: %v), want %v once", row, seen[id], newest[id])
		}
		seen[id] = true
	}
	if uint64(len(newest)) >= published {
		t.Fatalf("%d rows took %d publications; the case needs a row published more than once", len(newest), published)
	}
	if !h.hasRecordWith("debug", "daemon.feed.tail_opened", "superseded", int(published)-len(newest)) {
		t.Fatalf("records = %+v, want the tail's opening to count the versions it left out", h.records())
	}
}
