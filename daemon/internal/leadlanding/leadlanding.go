// Package leadlanding draws A MERGE QUEUE LEAD'S LANDING (frontend.v1.FeedLanding;
// owner ruling, 2026-12-25): one bubble in the lead's root feed for its gate
// attempts and for the hot reload of the deploy that carries it, a tab each.
//
// THE BOOK IS THE BUBBLE'S ONE AUTHOR. The merge orchestrator hands it each
// gate attempt and tells it how the landing ends, and the deploy's hot reload
// (hotreload.Tracker) hands it the reload. Each hands over ITS OWN TAB alone;
// the book puts it beside the tabs the bubble already has and resolves the
// head, so neither writer can draw over the other.
//
// THE TABS ARE READ BACK FROM THE FEED, never kept here: the feed's rows
// outlive the daemon, so a landing goes on in the bubble an earlier daemon
// drew.
package leadlanding

import (
	"errors"
	"strconv"
	"sync"
	"time"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

// opLanding is the operation every record of the bubble is made under.
const opLanding = "daemon.landing"

// Feed is where the bubbles are drawn. The feed resolver is the production one.
type Feed interface {
	// PublishedRow answers a row as it stands published, read-only.
	PublishedRow(ws ids.WorkspaceID, feed feedid.Feed, id *frontendv1.FeedId) (*frontendv1.FeedRow, bool)
	UpsertDurable(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow) bool
	UpsertDurablePinned(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedRow) bool
}

// Book draws every landing's bubble.
type Book struct {
	feed Feed
	now  func() time.Time
	log  dlog.Logger

	// mu makes each draw one read of the bubble and one write of it.
	mu sync.Mutex
	// landed is the landing each lead has landed that no deploy's hot reload
	// has joined yet, by its start, epoch ms.
	landed map[ids.WorkspaceID]int64
}

// New builds a Book drawing in FEED on clock NOW.
func New(feed Feed, now func() time.Time, log dlog.Logger) (*Book, error) {
	switch {
	case feed == nil:
		return nil, errors.New("leadlanding: a feed to draw the bubbles in is required")
	case now == nil:
		return nil, errors.New("leadlanding: a clock is required")
	case log == nil:
		return nil, errors.New("leadlanding: a logger is required")
	}
	return &Book{feed: feed, now: now, log: log, landed: map[ids.WorkspaceID]int64{}}, nil
}

// Testing draws gate attempt GATE of the landing lead WS began at STARTED: a
// tab of its own, or the attempt's own tab again. The bubble is pinned to the
// feed's bottom while the lead is at it.
func (b *Book) Testing(ws ids.WorkspaceID, started time.Time, gate *frontendv1.FeedFixGate) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := rowOf(started.UnixMilli())
	l := b.with(ws, key, labelLanding, testingTab(gate))
	resolve(l, started.UnixMilli(), UnderWay)
	b.feed.UpsertDurablePinned(ws, root, feedid.RootCardRow(ws, key, unit(l)))
}

// Landed records that lead WS's landing begun at STARTED is on the main
// branch: the next deploy carries it, and its hot reload is drawn in the
// landing's bubble (TakeLanded).
func (b *Book) Landed(ws ids.WorkspaceID, started time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.landed[ws] = started.UnixMilli()
}

// TakeLanded answers the start, epoch ms, of the landing of WS a deploy
// beginning now carries, and forgets it, so one deploy alone joins it. Zero is
// a deploy that carries none.
func (b *Book) TakeLanded(ws ids.WorkspaceID) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	started := b.landed[ws]
	delete(b.landed, ws)
	return started
}

// Reloading draws the hot reload RELOAD of the deploy that began at DEPLOYMS in
// lead WS's feed: as a tab of the landing begun at LANDINGMS, or, at zero, in a
// bubble of its own, keyed by the deploy.
func (b *Book) Reloading(ws ids.WorkspaceID, landingMS, deployMS int64, reload *frontendv1.FeedHotReload) {
	b.mu.Lock()
	defer b.mu.Unlock()
	key, label, started := rowOf(landingMS), labelLanding, landingMS
	if landingMS == 0 {
		key, label, started = feedid.RowKey{Kind: feedid.KindHotReload, ID: strconv.FormatInt(deployMS, 10)}, labelReloading, deployMS
	}
	l := b.with(ws, key, label, reloadingTab(deployMS, reload))
	resolve(l, started, Deployed)
	b.feed.UpsertDurable(ws, root, feedid.RootCardRow(ws, key, unit(l)))
}

// End settles the bubble of the landing lead WS began at STARTED as STANDING
// (Deployed or GivenUp) and leaves it where it stands. One whose deploy
// already reloads is the reload's to settle, and one never drawn has nothing
// to settle.
func (b *Book) End(ws ids.WorkspaceID, started time.Time, standing Standing) {
	if standing != Deployed && standing != GivenUp {
		panic("leadlanding: a landing ends deployed or given up")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	fields := dlog.Context{dlog.KeyWorkspaceID: string(ws), "landing_started_ms": started.UnixMilli(), "deployed": standing == Deployed}
	key := rowOf(started.UnixMilli())
	drawn := b.drawn(ws, key)
	if drawn == nil {
		b.log.Debug(opLanding, "a landing that drew no bubble ended", fields)
		return
	}
	last := len(drawn.GetTabs()) - 1
	gate := newest(drawn).GetTesting()
	if gate == nil || drawn.GetSettled() != nil {
		return
	}
	l := &frontendv1.FeedLanding{Head: headOf(drawn.GetHead().GetLabel().GetText())}
	l.Tabs = append(l.Tabs, drawn.GetTabs()[:last]...)
	l.Tabs = append(l.Tabs, testingTab(closeGate(gate, b.now().UnixMilli(), summaryCutGate)))
	resolve(l, started.UnixMilli(), standing)
	b.feed.UpsertDurable(ws, root, feedid.RootCardRow(ws, key, unit(l)))
	b.log.Info(opLanding, "the merge queue lead's landing ended; its bubble is settled", fields)
}

// root is the lead's root feed, where every bubble stands.
var root = feedid.Feed{Root: true}

// rowOf keys the bubble of the landing begun at STARTEDMS.
func rowOf(startedMS int64) feedid.RowKey {
	return feedid.RowKey{Kind: feedid.KindLanding, ID: strconv.FormatInt(startedMS, 10)}
}

// unit is L as the activity its row carries.
func unit(l *frontendv1.FeedLanding) *frontendv1.FeedTurnActivity {
	return &frontendv1.FeedTurnActivity{Unit: &frontendv1.FeedTurnActivity_Landing{Landing: l}}
}

// drawn answers the bubble KEY of WS as it stands, nil when none does. The
// caller holds b.mu and changes nothing of it.
func (b *Book) drawn(ws ids.WorkspaceID, key feedid.RowKey) *frontendv1.FeedLanding {
	row, found := b.feed.PublishedRow(ws, root, feedid.Encode(feedid.Ref{WS: ws, Feed: root, Row: key}))
	if !found {
		return nil
	}
	return row.GetActivity().GetLanding()
}

// with answers the bubble KEY of WS, labeled LABEL, with TAB in place of its
// tab of the same id, or after its last. The caller holds b.mu.
func (b *Book) with(ws ids.WorkspaceID, key feedid.RowKey, label string, tab *frontendv1.FeedLandingTab) *frontendv1.FeedLanding {
	l := &frontendv1.FeedLanding{Head: headOf(label)}
	placed := false
	for _, had := range b.drawn(ws, key).GetTabs() {
		if had.GetId().GetValue() == tab.GetId().GetValue() {
			had, placed = tab, true
		}
		l.Tabs = append(l.Tabs, had)
	}
	if !placed {
		l.Tabs = append(l.Tabs, tab)
	}
	return l
}

// Open reads row ID of a feed, carrying ROW, as a landing's bubble still
// standing on its lead's part: the landing's start, and whether its newest
// gate passed. False is any other row.
func Open(id string, row *frontendv1.FeedRow) (started time.Time, passed, open bool) {
	l := row.GetActivity().GetLanding()
	ms, isLanding := StartOf(id)
	if !isLanding || l.GetLive() == nil {
		return time.Time{}, false, false
	}
	gate := newest(l).GetTesting()
	if gate == nil {
		return time.Time{}, false, false
	}
	return time.UnixMilli(ms), gate.GetSettled().GetSucceeded() != nil, true
}

// StartOf answers the start, epoch ms, of the landing whose bubble row ID is,
// false when ID is no landing's.
func StartOf(id string) (int64, bool) {
	ref, err := feedid.Decode(&frontendv1.FeedId{Value: id})
	if err != nil || !ref.Feed.Root || ref.Row.Kind != feedid.KindLanding {
		return 0, false
	}
	ms, err := strconv.ParseInt(ref.Row.ID, 10, 64)
	return ms, err == nil
}
