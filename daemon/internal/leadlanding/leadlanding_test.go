package leadlanding

import (
	"strings"
	"testing"
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

const lead = ids.WorkspaceID("lead")

// began is when every test's landing began, and clockNow the book's clock.
var (
	began    = time.UnixMilli(1_000)
	clockNow = time.UnixMilli(9_000)
)

// push is one row the book drew.
type push struct {
	row    *frontendv1.FeedRow
	pinned bool
}

// fakeFeed records every row drawn and answers the last of each.
type fakeFeed struct{ pushes []push }

func (f *fakeFeed) PublishedRow(ws ids.WorkspaceID, feed feedid.Feed, id *frontendv1.FeedId) (*frontendv1.FeedRow, bool) {
	if ws != lead || !feed.Root {
		panic("a landing was read off a feed that is not the lead's root")
	}
	for i := len(f.pushes) - 1; i >= 0; i-- {
		if f.pushes[i].row.GetId().GetValue() == id.GetValue() {
			return f.pushes[i].row, true
		}
	}
	return nil, false
}

func (f *fakeFeed) draw(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow, pinned bool) {
	if ws != lead || !feed.Root {
		panic("a landing was drawn off the lead's root feed")
	}
	f.pushes = append(f.pushes, push{row: row, pinned: pinned})
}

func (f *fakeFeed) UpsertDurable(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow) bool {
	f.draw(ws, feed, row, false)
	return true
}

func (f *fakeFeed) UpsertDurablePinned(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow) bool {
	f.draw(ws, feed, row, true)
	return true
}

// last answers the last push and its bubble.
func (f *fakeFeed) last(t *testing.T) (push, *frontendv1.FeedLanding) {
	t.Helper()
	if len(f.pushes) == 0 {
		t.Fatal("no bubble was drawn")
	}
	p := f.pushes[len(f.pushes)-1]
	return p, p.row.GetActivity().GetLanding()
}

// newBook is a book over an empty feed.
func newBook(t *testing.T) (*Book, *fakeFeed) {
	t.Helper()
	feed := &fakeFeed{}
	b, err := New(feed, func() time.Time { return clockNow }, dlog.NewTestLogger())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b, feed
}

// liveGate, passedGate and failedGate are gate attempt N in each state.
func liveGate(n uint32) *frontendv1.FeedFixGate {
	return &frontendv1.FeedFixGate{Head: gateHead(n), State: &frontendv1.FeedFixGate_Live{Live: live(2_000)}}
}

func passedGate(n uint32) *frontendv1.FeedFixGate {
	return &frontendv1.FeedFixGate{Head: gateHead(n), State: &frontendv1.FeedFixGate_Settled{Settled: succeeded(2_000, 5_000)}}
}

func failedGate(n uint32) *frontendv1.FeedFixGate {
	return &frontendv1.FeedFixGate{Head: gateHead(n), State: &frontendv1.FeedFixGate_Settled{Settled: failed(2_000, 5_000, "2 suites failed")}}
}

func gateHead(n uint32) *frontendv1.FeedFixGateHead {
	return &frontendv1.FeedFixGateHead{Label: &frontendv1.FeedFixGateLabel{Text: "testing"}, Attempt: n, MaxAttempts: 3}
}

// reloadLive and reloadDone are a hot reload in each state.
func reloadLive() *frontendv1.FeedHotReload {
	return &frontendv1.FeedHotReload{State: &frontendv1.FeedHotReload_Live{Live: live(6_000)}}
}

func reloadDone() *frontendv1.FeedHotReload {
	return &frontendv1.FeedHotReload{State: &frontendv1.FeedHotReload_Settled{Settled: succeeded(6_000, 8_000)}}
}

// tabIDs joins a bubble's tab ids.
func tabIDs(l *frontendv1.FeedLanding) string {
	var out []string
	for _, tab := range l.GetTabs() {
		out = append(out, tab.GetId().GetValue())
	}
	return strings.Join(out, ",")
}

func TestNewRefusesAMissingDependency(t *testing.T) {
	now, log := func() time.Time { return clockNow }, dlog.NewTestLogger()
	tests := []struct {
		name string
		feed Feed
		now  func() time.Time
		log  dlog.Logger
		want string
	}{
		{"no feed", nil, now, log, "feed"},
		{"no clock", &fakeFeed{}, nil, log, "clock"},
		{"no logger", &fakeFeed{}, now, nil, "logger"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := New(tt.feed, tt.now, tt.log)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("New = %v, want a refusal naming %q", err, tt.want)
			}
		})
	}
}

func TestEveryPhaseOfALandingIsATabOfItsOneBubble(t *testing.T) {
	// Arrange
	b, feed := newBook(t)

	// Act
	b.Testing(lead, began, liveGate(1))
	b.Testing(lead, began, failedGate(1))
	b.Testing(lead, began, liveGate(2))
	b.Testing(lead, began, passedGate(2))
	b.Landed(lead, began)
	b.End(lead, began, Deployed)
	b.Reloading(lead, b.TakeLanded(lead), 6_000, reloadLive())
	b.Reloading(lead, 1_000, 6_000, reloadDone())

	// Assert
	for _, p := range feed.pushes {
		if p.row.GetId().GetValue() != feed.pushes[0].row.GetId().GetValue() {
			t.Fatalf("the landing was drawn on rows %q and %q, want one", feed.pushes[0].row.GetId().GetValue(), p.row.GetId().GetValue())
		}
	}
	p, l := feed.last(t)
	if got := tabIDs(l); got != "testing-1,testing-2,reloading-6000" {
		t.Fatalf("tabs %q, want each attempt then the reload", got)
	}
	if p.pinned || l.GetHead().GetLabel().GetText() != "landing" || l.GetHead().GetBadge().GetText() != "reloaded" {
		t.Fatalf("pinned %v head %v, want a landing settled reloaded where it stands", p.pinned, l.GetHead())
	}
	if s := l.GetSettled(); s.GetStartedAtMs() != 1_000 || s.GetEndedAtMs() != 8_000 || s.GetSucceeded() == nil {
		t.Fatalf("settled %v, want the whole landing's span", s)
	}
}

func TestABubbleIsPinnedWhileTheLeadIsAtIt(t *testing.T) {
	// Arrange
	b, feed := newBook(t)

	// Act
	b.Testing(lead, began, failedGate(1))

	// Assert
	if p, l := feed.last(t); !p.pinned || l.GetLive().GetStartedAtMs() != 1_000 {
		t.Fatalf("pinned %v live %v, want it pinned and live from the landing's start", p.pinned, l.GetLive())
	}
}

func TestTheNextLandingIsAnotherBubble(t *testing.T) {
	// Arrange
	b, feed := newBook(t)
	b.Testing(lead, began, passedGate(1))
	b.End(lead, began, Deployed)
	first := feed.pushes[0].row.GetId().GetValue()

	// Act
	b.Testing(lead, began.Add(time.Hour), liveGate(1))

	// Assert
	if p, l := feed.last(t); p.row.GetId().GetValue() == first || tabIDs(l) != "testing-1" {
		t.Fatalf("row %q tabs %q, want a bubble of its own", p.row.GetId().GetValue(), tabIDs(l))
	}
}

func TestADeployThatCarriesNoLandingDrawsItsOwnBubble(t *testing.T) {
	// Arrange
	b, feed := newBook(t)

	// Act
	b.Reloading(lead, 0, 6_000, reloadLive())

	// Assert
	p, l := feed.last(t)
	ref, err := feedid.Decode(p.row.GetId())
	if err != nil || ref.Row.Kind != feedid.KindHotReload || ref.Row.ID != "6000" {
		t.Fatalf("row %+v (%v), want the deploy's own", ref, err)
	}
	if l.GetHead().GetLabel().GetText() != "hot-reloading" || l.GetLive().GetStartedAtMs() != 6_000 || tabIDs(l) != "reloading-6000" {
		t.Fatalf("bubble %v, want a hot-reloading one counting from the deploy", l)
	}
}

func TestALandingIsTakenByOneDeployAlone(t *testing.T) {
	// Arrange
	b, _ := newBook(t)
	b.Landed(lead, began)

	// Act
	first, second, other := b.TakeLanded(lead), b.TakeLanded(lead), b.TakeLanded("other")

	// Assert
	if first != 1_000 || second != 0 || other != 0 {
		t.Fatalf("taken %d, then %d, and %d by another lead; want 1000 once", first, second, other)
	}
}

func TestEndSettlesTheBubble(t *testing.T) {
	tests := []struct {
		name     string
		gate     *frontendv1.FeedFixGate
		standing Standing
		badge    string
		summary  string
		endedMS  int64
	}{
		{name: "deployed", gate: passedGate(1), standing: Deployed, badge: "landed", endedMS: 5_000},
		{name: "given up after a failed gate", gate: failedGate(1), standing: GivenUp, badge: "failed", summary: "2 suites failed", endedMS: 5_000},
		{name: "given up after a passed gate", gate: passedGate(1), standing: GivenUp, badge: "failed", summary: summaryGivenUp, endedMS: 5_000},
		{name: "given up while its gate ran, which settles the gate too", gate: liveGate(1), standing: GivenUp, badge: "failed", summary: summaryCutGate, endedMS: 9_000},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b, feed := newBook(t)
			b.Testing(lead, began, tt.gate)

			// Act
			b.End(lead, began, tt.standing)

			// Assert
			p, l := feed.last(t)
			s := l.GetSettled()
			if p.pinned || l.GetHead().GetBadge().GetText() != tt.badge || s.GetFailed().GetSummary() != tt.summary || s.GetEndedAtMs() != tt.endedMS {
				t.Fatalf("pinned %v bubble %v, want it settled %s %q at %d", p.pinned, l, tt.badge, tt.summary, tt.endedMS)
			}
			if l.GetTabs()[0].GetTesting().GetSettled() == nil {
				t.Fatalf("the gate's tab is %v, want it settled", l.GetTabs()[0])
			}
		})
	}
}

func TestEndLeavesABubbleThatIsNotTheLeadsToSettle(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(b *Book)
	}{
		{"one never drawn", func(*Book) {}},
		{"one already settled", func(b *Book) {
			b.Testing(lead, began, passedGate(1))
			b.End(lead, began, Deployed)
		}},
		{"one whose deploy reloads", func(b *Book) {
			b.Testing(lead, began, passedGate(1))
			b.Reloading(lead, 1_000, 6_000, reloadLive())
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b, feed := newBook(t)
			tt.arrange(b)
			drawn := len(feed.pushes)

			// Act
			b.End(lead, began, GivenUp)

			// Assert
			if len(feed.pushes) != drawn {
				t.Fatalf("drew %d more, want none", len(feed.pushes)-drawn)
			}
		})
	}
}

func TestEndRefusesAStandingThatEndsNothing(t *testing.T) {
	// Arrange
	b, _ := newBook(t)
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("a landing was ended still under way")
		}
	}()

	// Act
	b.End(lead, began, UnderWay)
}

func TestOpenReadsABubbleStillOnItsLeadsPart(t *testing.T) {
	tests := []struct {
		name       string
		draw       func(b *Book)
		wantOpen   bool
		wantPassed bool
	}{
		{"a gate running", func(b *Book) { b.Testing(lead, began, liveGate(1)) }, true, false},
		{"a gate failed, being fixed", func(b *Book) { b.Testing(lead, began, failedGate(1)) }, true, false},
		{"a gate passed, landing", func(b *Book) { b.Testing(lead, began, passedGate(1)) }, true, true},
		{"settled", func(b *Book) {
			b.Testing(lead, began, passedGate(1))
			b.End(lead, began, Deployed)
		}, false, false},
		{"its deploy reloading", func(b *Book) { b.Reloading(lead, 1_000, 6_000, reloadLive()) }, false, false},
		{"a deploy's own bubble", func(b *Book) { b.Reloading(lead, 0, 6_000, reloadLive()) }, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			b, feed := newBook(t)
			tt.draw(b)
			p, _ := feed.last(t)

			// Act
			started, passed, open := Open(p.row.GetId().GetValue(), p.row)

			// Assert
			if open != tt.wantOpen || passed != tt.wantPassed || (open && !started.Equal(began)) {
				t.Fatalf("Open = (%v, %v, %v), want open %v passed %v", started, passed, open, tt.wantOpen, tt.wantPassed)
			}
		})
	}
}

func TestStartOfReadsOnlyALandingsRow(t *testing.T) {
	id := func(feed feedid.Feed, kind feedid.RowKind, key string) string {
		return feedid.Encode(feedid.Ref{WS: lead, Feed: feed, Row: feedid.RowKey{Kind: kind, ID: key}}).GetValue()
	}
	tests := []struct {
		name string
		id   string
		want int64
		ok   bool
	}{
		{"a landing's row", id(root, feedid.KindLanding, "1000"), 1_000, true},
		{"a deploy's own row", id(root, feedid.KindHotReload, "1000"), 0, false},
		{"a landing keyed by no instant", id(root, feedid.KindLanding, "x"), 0, false},
		{"an id that is none", "nonsense", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got, ok := StartOf(tt.id)

			// Assert
			if got != tt.want || ok != tt.ok {
				t.Fatalf("StartOf = (%d, %v), want (%d, %v)", got, ok, tt.want, tt.ok)
			}
		})
	}
}
