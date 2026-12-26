package feed

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/storereader"
)

// ErrTargetNotFound is a LoadThrough whose walk reached the conversation's
// start without drawing its target: no entry of the conversation corresponds
// to it. The pages already handed over stay loaded.
var ErrTargetNotFound = errors.New("feed: the walk reached the conversation's start without drawing the target row")

// LoadThrough answers LoadFeedThrough (endpoint_load_feed_through.proto):
// walk the ROOT feed older from directly above OLDESTHELD — the order key of
// the oldest row the reader holds — one page at a time, each read from the
// store when the daemon does not hold it, until TARGET has been served,
// handing every page to EMIT as it is served. It answers the target as the
// daemon serves it.
//
// THE WALK BEGINS WHERE A GetFeedPage `older_than` WOULD, so the pages join
// what the reader holds with no gap and no repeat. A reader holding no row
// (OLDESTHELD nil) begins at the top, so its first page is the newest.
//
// It fails with ErrTargetNotFound when the walk reaches the start without the
// target, ErrHistoryUnavailable (wrapped) when a page could not be read or no
// source is up to read the next one from, and EMIT's own error when the page
// could not be handed over. Pages already handed over stay loaded either way.
func (r *resolver) LoadThrough(ctx context.Context, ws ids.WorkspaceID, oldestHeld *string, target *frontendv1.FeedId, emit func(*frontendv1.FeedPage) error) (*frontendv1.FeedId, error) {
	r.prime(ws)
	addr := feedid.Feed{Root: true}
	served := func(w *walk) bool { return r.targetServed(ws, addr, w, target) }
	return r.walkThrough(ctx, ws, addr, oldestHeld, target, served, emit)
}

// FindRow loads the feed ROW is on, newest page first, until the resolver holds
// ROW, for a caller that needs its text and drew no page. It fails exactly as
// LoadThrough does: ErrTargetNotFound says the conversation holds no such row
// (a row that does not decode, or is another workspace's, included), and
// ErrHistoryUnavailable that it could not be told, because a page could not be
// read or no source is up to read one from.
//
// A FEED THAT IS NO AGENT'S BOOK is loaded by the pages that draw its rows. Every
// row of a merge tab is a turn of the main agent's drawn at another address, and
// it is drawn there when the root's page holding the turn is read (planOpening).
// A detached shell's output is drawn when the page holding the call that started
// it is read (publishShell), and that call may be any agent's, so the root's
// pages are read first and then each agent's.
func (r *resolver) FindRow(ctx context.Context, ws ids.WorkspaceID, row *frontendv1.FeedId) error {
	r.prime(ws)
	ref, err := r.deps.Decode(row)
	if err != nil {
		return fmt.Errorf("%w: %q does not decode: %w", ErrTargetNotFound, row.GetValue(), err)
	}
	if ref.WS != ws {
		return fmt.Errorf("%w: %q is a row of workspace %q, not %q", ErrTargetNotFound, row.GetValue(), ref.WS, ws)
	}
	held := func(*walk) bool { return r.rowDelivered(ws, ref.Feed, row) }
	// A SUBAGENT THE STORE HOLDS NOTHING FOR has no page to read the row from.
	// Waiting for one could be waiting forever, so the row counts as gone.
	walk := func(book feedid.Feed) error {
		_, err := r.walkThrough(ctx, ws, book, nil, row, held, func(*frontendv1.FeedPage) error { return nil })
		if book.Agent != nil && storereader.IsUnknownAgent(err) {
			return fmt.Errorf("%w: the store holds nothing for agent %q", ErrTargetNotFound, book.Agent.GetValue())
		}
		return err
	}
	if _, isBook := bookTarget(ref.Feed); isBook {
		return walk(ref.Feed)
	}
	err = walk(feedid.Feed{Root: true})
	if ref.Feed.Shell == nil {
		return err
	}
	// AN AGENT'S BOOK NAMES THE AGENTS IT STARTED, so the agents are read again
	// after each one, until every agent known has been walked. One book that
	// could not be read leaves the row untold rather than gone.
	unread, walked := error(nil), map[string]bool{}
	for {
		switch {
		case err == nil:
			return nil
		case !errors.Is(err, ErrTargetNotFound):
			unread = errors.Join(unread, err)
		}
		book, more := r.nextAgentBook(ws, walked)
		if !more {
			break
		}
		err = walk(book)
	}
	if unread != nil {
		return unread
	}
	// A RELEASE MID-SEARCH ENDS IT WITH BOOKS UNWALKED, so the row is the
	// serving daemon's to find rather than gone.
	if r.isReleased(ws) {
		return ErrReleased
	}
	return ErrTargetNotFound
}

// nextAgentBook answers the feed of an agent of WS not yet in WALKED, by the
// agents' ids in order, and marks it walked; false when none is left.
func (r *resolver) nextAgentBook(ws ids.WorkspaceID, walked map[string]bool) (feedid.Feed, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.factState(ws)
	if !ok {
		return feedid.Feed{}, false
	}
	for _, agent := range slices.Sorted(maps.Keys(s.agentFeeds)) {
		if !walked[agent] {
			walked[agent] = true
			return s.feedAddrs[s.agentFeeds[agent]], true
		}
	}
	return feedid.Feed{}, false
}

// walkThrough is LoadThrough's walk of the feed ADDR, which ends once SERVED
// says it reached TARGET. SERVED is called with r.mu held.
// Its callers have primed WS.
func (r *resolver) walkThrough(ctx context.Context, ws ids.WorkspaceID, addr feedid.Feed, oldestHeld *string, target *frontendv1.FeedId, served func(*walk) bool, emit func(*frontendv1.FeedPage) error) (*frontendv1.FeedId, error) {
	mu, ok := r.loadMu(ws)
	if !ok {
		return nil, ErrReleased
	}
	mu.Lock()
	defer mu.Unlock()
	w := &walk{oldest: oldestHeld, top: oldestHeld == nil}

	step := pageStep{}
	pages := 0
	for {
		r.mu.Lock()
		if served(w) {
			r.mu.Unlock()
			r.lockedLogger(ws).Info("daemon.feed.load_through_reached",
				"a walk to a target row reached it; every page between was handed to the reader",
				dlog.Context{"target": target.GetValue(), "pages": pages})
			return target, nil
		}
		page, _, plan, err := r.stepPage(ws, addr, w, &step)
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if plan != nil {
			got, err := r.load(ctx, *plan)
			step.retired = append(step.retired, got.retired...)
			if err != nil {
				if !errors.Is(err, ErrNoHistorySource) {
					return nil, err
				}
				step.noSource = true
			}
			continue
		}
		if step.exhausted {
			r.lockedLogger(ws).Info("daemon.feed.load_through_not_found",
				"a walk to a target row reached the conversation's start without drawing it",
				dlog.Context{"target": target.GetValue(), "pages": pages, "no_source": step.noSource})
			return nil, ErrTargetNotFound
		}
		if step.unsourced {
			// NO SOURCE IS NOT THE CONVERSATION'S START: the target may lie on a
			// page no shim is up to read, so the walk is history unavailable,
			// never not found.
			r.lockedLogger(ws).Info("daemon.feed.load_through_no_source",
				"a walk to a target row ran out of held rows with no source up to read older ones",
				dlog.Context{"target": target.GetValue(), "pages": pages})
			return nil, fmt.Errorf("%w: %w", ErrHistoryUnavailable, ErrNoHistorySource)
		}
		carryRetired(page, &step)
		if err := emit(page); err != nil {
			return nil, fmt.Errorf("feed: a page of the walk to %q could not be handed over: %w", target.GetValue(), err)
		}
		pages++
	}
}

// targetServed reports whether walk W reaches TARGET: it is a row of the feed
// that delivery serves, at or above the oldest row the reader holds. Called
// with r.mu held.
func (r *resolver) targetServed(ws ids.WorkspaceID, feed feedid.Feed, w *walk, target *frontendv1.FeedId) bool {
	if w.top || w.oldest == nil {
		return false
	}
	s, ok := r.stateOf(ws)
	if !ok {
		return false
	}
	rank, held := r.feed(s, feed).rank[target.GetValue()]
	return held && rank.key >= *w.oldest && r.rowDelivered(ws, feed, target)
}

// rowDelivered reports whether the feed holds ROW and delivery serves it.
// Called with r.mu held.
func (r *resolver) rowDelivered(ws ids.WorkspaceID, feed feedid.Feed, row *frontendv1.FeedId) bool {
	s, ok := r.stateOf(ws)
	if !ok {
		return false
	}
	f := r.feed(s, feed)
	id := row.GetValue()
	if _, held := f.rank[id]; !held || f.nonDurable[id] {
		return false
	}
	durable, _ := r.deliverable(s, f, "load_through")
	for _, delivered := range durable {
		if delivered == id {
			return true
		}
	}
	return false
}

// LoadOlder loads the ROOT feed's next older store page for a feature that
// reads held rows past the oldest one loaded (selection stepping). No reader's
// page delivers it, so it is a pushed load (loadPushed). False when nothing
// older can be loaded.
func (r *resolver) LoadOlder(ctx context.Context, ws ids.WorkspaceID) (bool, error) {
	r.prime(ws)
	return r.loadPushed(ctx, ws, feedid.Feed{Root: true}, false)
}
