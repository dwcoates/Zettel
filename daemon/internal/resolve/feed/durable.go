package feed

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"sync/atomic"

	"zettel/logging/logsite"
	frontendv1 "zettel/proto/frontend/v1"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/feedorder"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/wsm"
)

// The operation this file's records carry.
const opDurable = "daemon.feed.durable"

// durableWrite is one durable row encoded as published, not yet written.
type durableWrite struct {
	write func(context.Context) error
	// failed records a write that failed.
	failed func(error)
}

// run writes the row, off the resolver's mutex, and tells RECORDED (nil for
// none) of a write that succeeded. A nil write is one there was nothing to
// make of (encodeDurable), and does nothing.
func (w *durableWrite) run(recorded func()) {
	if w == nil {
		return
	}
	if err := w.write(context.Background()); err != nil {
		w.failed(err)
		return
	}
	if recorded != nil {
		recorded()
	}
}

// queueDurable queues WRITE on the current hold, so it runs once the lock is
// released, in the order the holds released (storework.go). The caller holds
// the lock.
func (r *resolver) queueDurable(write *durableWrite) {
	if write == nil {
		return
	}
	r.afterUnlock(func(storeHold) { write.run(nil) })
}

// encodeDurable answers the write of one durable row, as just published and at
// its order key, through to Deps.DurableRows. SETTLEDFROM is the pin key the
// row stood at before this publication settled it, empty for every other
// publication. The row is encoded here, under the lock, as published; nil is a
// daemon with no such store, a row the record holds already, or a row that
// cannot be encoded, which is recorded here. The answer beside it is whether
// the row had to be written. The caller holds the lock and runs or queues the
// write.
//
// A FAILED RECORD IS AN ERROR, AND THE ROW STANDS: it is drawn for every reader
// of this daemon, and only a new daemon would miss it.
//
// A ROW THE RECORD HOLDS EXACTLY AS PUBLISHED IS NOT WRITTEN AGAIN, and the
// answer is false: the merge queue redraws every merge's bubble whenever one
// of them moves, and most of them moved nowhere. Only a write of this
// resolver's that is known to have landed says so (recordedRow), so a row
// whose write failed, is still queued, or is held by a read-only handle is
// written by its next draw. So is one drawn while another daemon's rows are
// read (TakeDurableRows), and one written under an earlier claim on the
// workspace: a daemon that held it in between may have written the row since. A
// publication that SETTLES a pinned row always writes: it moves the row's key.
func (r *resolver) encodeDurable(s *wsState, feed feedid.Feed, id, settledFrom string) (*durableWrite, bool) {
	if r.deps.DurableRows == nil {
		return nil, false
	}
	f := r.feed(s, feed)
	published, rank := f.rows[id], f.rank[id]
	fields := dlog.Context{"feed": f.key, "row": id, "key": rank.key, "settled_from": settledFrom}
	log := r.logger(s.id)
	encoded, err := proto.Marshal(published)
	if err != nil {
		fields["cause"] = err.Error()
		log.Error(opDurable, "a durable row could not be encoded; a new daemon will not draw it", fields)
		return nil, true
	}
	next := &recordedRow{digest: sha256.Sum256(encoded), rank: rank, claim: r.deps.DurableRows.ServingClaim(s.id)}
	if settledFrom == "" && s.taking == nil && s.recorded[id].holds(next) {
		return nil, false
	}
	s.noteRecorded(id, next)
	row := wsm.DurableFeedRow{
		Workspace: s.id, RowID: id, Plane: int(rank.plane), OrderKey: rank.key, SettledFrom: settledFrom, Row: encoded,
	}
	return &durableWrite{
		write: func(ctx context.Context) error {
			landed, err := r.deps.DurableRows.PutDurableFeedRow(ctx, row)
			if err != nil {
				return err
			}
			next.landed.Store(landed)
			return nil
		},
		failed: func(err error) {
			fields["cause"] = err.Error()
			log.Error(opDurable, "a durable row could not be recorded; a new daemon will not draw it", fields)
		},
	}, true
}

// recordedRow is one durable row's record as this daemon last knew it, written
// by it or read from the store. A row's newest write REPLACES it as the write is
// queued, so a row drawn again while its write is under way is never judged
// against an older one.
type recordedRow struct {
	// digest is the SHA-256 of the encoded row, which stands for its bytes.
	digest [sha256.Size]byte
	rank   rowRank
	// claim is this daemon's claim on the workspace as the write was queued
	// (DurableRows.ServingClaim), zero for a row read from the store.
	claim uint64
	// restored marks a row this daemon drew from the record and has not
	// published itself since.
	restored bool
	// landed is set, off the lock, once the store answered that a write of this
	// daemon's put the row in the record.
	landed atomic.Bool
}

// holds reports whether R landed in the record and is NEXT, byte for byte, at
// the same order key and under the same claim. A nil R is a row never written,
// and a workspace this daemon does not serve (claim zero) may have been written
// by the one that does.
func (r *recordedRow) holds(next *recordedRow) bool {
	return r != nil && r.landed.Load() && next.claim != 0 && r.digest == next.digest && r.rank == next.rank && r.claim == next.claim
}

// restoreDurable draws a workspace's recorded durable rows again, each on its
// own feed and at the order key it was first drawn at, so the rows stand where
// they stood before this daemon. It runs once, as the workspace's feed state is
// born, from the rows PRIMED read off the lock (prime.go). The caller holds
// the lock.
func (r *resolver) restoreDurable(s *wsState, primed *primedBirth) {
	if r.deps.DurableRows == nil {
		return
	}
	log := r.logger(s.id)
	rows, err := primed.durable, primed.durableErr
	if err != nil {
		log.Error(opDurable, "the durable rows could not be read; none is drawn again", dlog.Context{"cause": err.Error()})
		return
	}
	if drawn, _ := r.drawRecorded(s, rows); drawn > 0 {
		log.Info(opDurable, "drew this workspace's durable rows again, each where it stood", dlog.Context{"rows": drawn})
	}
}

// drawRecorded draws ROWS on S as they are recorded, each on its own feed, at
// its own order key and first drawn when it was, and answers how many it drew
// and how many it could not read. The caller holds the lock.
//
// A ROW THAT CANNOT BE READ BACK IS AN ERROR and is drawn nowhere; the others
// are still drawn.
func (r *resolver) drawRecorded(s *wsState, rows []wsm.DurableFeedRow) (drawn, unread int) {
	for _, stored := range rows {
		ok, unreadable := r.drawStored(s, stored)
		if ok {
			drawn++
		}
		if unreadable {
			unread++
		}
	}
	return drawn, unread
}

// drawStored draws one durable row as the store records it, at the order key
// recorded there, and reports whether it drew it, and whether it could not be
// read back, which is recorded at ERROR here. A row standing here already
// takes the recorded content, and the recorded key when another daemon settled
// it from its pin (pinAsRecorded). The caller holds the lock.
func (r *resolver) drawStored(s *wsState, stored wsm.DurableFeedRow) (drawn, unread bool) {
	log := r.logger(s.id)
	undecodable := logsite.Msg("a durable row could not be decoded and is drawn nowhere")
	fields := dlog.Context{"row": stored.RowID, "key": stored.OrderKey}
	rank := rowRank{plane: rowPlane(stored.Plane), key: stored.OrderKey}
	s.noteRecorded(stored.RowID, &recordedRow{digest: sha256.Sum256(stored.Row), rank: rank, restored: true})
	// A MERGE HEAD STORED WITH ITS RETIRED LABEL is read as layout 175
	// will rewrite it, so a head the layout step has not yet reached
	// is drawn rather than refused.
	row, raw, err := wsm.DecodeDurableFeedRow(stored.Row)
	if err != nil {
		fields["cause"] = err.Error()
		log.Log(dlog.LevelError, opDurable, undecodable, fields)
		return false, true
	}
	if retiredMergeTab(row) {
		log.Info(opDurable, "a durable merge tab of a kind this daemon no longer draws is not drawn again", fields)
		return false, false
	}
	// A ROW CARRYING FIELDS THIS BUILD HAS NO DESCRIPTOR FOR is refused
	// alone: served, the webapp refuses the whole page it is on. A retired
	// shape is re-encoded by a wsm layout step, so one reaching here is a
	// retirement no step carried over.
	if carriesUnknownFields(raw, row) {
		log.Error(opDurable, "a durable row carries fields this build has no descriptor for and is drawn nowhere", fields)
		return false, true
	}
	ref, err := r.deps.Decode(row.GetId())
	if err != nil {
		fields["cause"] = err.Error()
		log.Error(opDurable, "a durable row's id names no feed and is drawn nowhere", fields)
		return false, true
	}
	// A restored merge head is repainted with the daemon's default unless
	// the reader folded it (mergefold.go).
	r.resettleRestoredMergeFold(s, row)
	if err := reserveOrder(r.feed(s, ref.Feed), stored.OrderKey); err != nil {
		fields["cause"] = err.Error()
		log.Error(opDurable, "a durable row's order key cannot be read and the row is drawn nowhere", fields)
		return false, true
	}
	// The row keeps the instant it was first drawn, which its hover
	// stamp recorded, rather than this daemon's (hover.go).
	recordRestoredDrawn(r.feed(s, ref.Feed), row.GetId().GetValue(), row)
	r.upsert(s, placement{feed: ref.Feed, inherit: &rank, pin: pinAsRecorded}, row, true)
	return true, false
}

// noteRecorded keeps ROW as what the record of durable row ID holds. The caller
// holds the lock.
func (s *wsState) noteRecorded(id string, row *recordedRow) {
	s.recorded[id] = row
	if s.taking != nil && !row.restored {
		s.taking[id] = true
	}
}

// writeNextDraw has durable row ID written by its next draw, whatever the
// record holds. The entry is REPLACED, so a write still under way lands on the
// one it replaced; what it knew of the record stays, for installTaken. The
// caller holds the lock.
func (s *wsState) writeNextDraw(id string) {
	if known, ok := s.recorded[id]; ok {
		s.recorded[id] = &recordedRow{digest: known.digest, rank: known.rank, restored: known.restored}
	}
}

// TakeDurableRows draws what another daemon recorded for WS since this one
// last read its durable rows (api.go).
//
// THE READ IS A QUEUED STORE STEP (storework.go), so every row this daemon
// published before it is recorded by the time it runs, and the store's answer
// is the newest of both daemons'. A row this daemon publishes while the read
// runs is newer than that answer: it is marked in wsState.taking, under the
// lock its publication holds, and keeps what was published.
//
// A ROW RESTORED HERE THAT THE STORE NO LONGER HOLDS was dropped by the other
// daemon's reset (forgetDurable), and is retired.
func (r *resolver) TakeDurableRows(ws ids.WorkspaceID) {
	r.prime(ws)
	if r.deps.DurableRows == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	s, ok := r.factState(ws)
	if !ok {
		return
	}
	if s.taking != nil {
		panic(fmt.Sprintf("feed: workspace %s's durable rows were taken twice at once; one daemon's claim of a workspace takes them once", ws))
	}
	s.taking = map[string]bool{}
	r.afterUnlock(func(hold storeHold) {
		rows, err := r.deps.DurableRows.DurableFeedRows(context.Background(), ws)
		hold.settle(func() {
			published := s.taking
			s.taking = nil
			log := r.logger(ws)
			if err != nil {
				log.Error(opDurable, "the durable rows another daemon recorded could not be read; the rows it drew since this daemon's first read are not drawn", dlog.Context{"cause": err.Error()})
				return
			}
			if r.workspaces[ws] != s {
				log.Info(opDurable, "the workspace's feed was reset while its durable rows were read; none of them is drawn", dlog.Context{"rows": len(rows)})
				return
			}
			r.installTaken(s, rows, published)
		})
	})
}

// installTaken draws each of ROWS whose record differs from the one this
// daemon knew, and retires each restored row ROWS no longer holds, leaving
// alone every row in PUBLISHED. The caller holds the lock.
func (r *resolver) installTaken(s *wsState, rows []wsm.DurableFeedRow, published map[string]bool) {
	log := r.logger(s.id)
	held := make(map[string]bool, len(rows))
	drawn, retired := 0, 0
	for _, stored := range rows {
		held[stored.RowID] = true
		known, ok := s.recorded[stored.RowID]
		if published[stored.RowID] || ok && known.rank.key == stored.OrderKey && known.digest == sha256.Sum256(stored.Row) {
			continue
		}
		if ok, _ := r.drawStored(s, stored); ok {
			drawn++
		}
	}
	for id, known := range s.recorded {
		if held[id] || published[id] {
			continue
		}
		if !known.restored {
			// A row this daemon drew itself stands, and the record lost it.
			s.writeNextDraw(id)
			continue
		}
		delete(s.recorded, id)
		ref, err := r.deps.Decode(&frontendv1.FeedId{Value: id})
		if err != nil {
			log.Error(opDurable, "a dropped durable row's id names no feed, so it cannot be retired", dlog.Context{"row": id, "cause": err.Error()})
			continue
		}
		if r.retire(s, ref.Feed, id) {
			retired++
		}
	}
	log.Info(opDurable, "took the durable rows another daemon recorded since this one read them",
		dlog.Context{"rows": len(rows), "drawn": drawn, "retired": retired})
}

// forgetDurable drops a workspace's recorded durable rows, as a reset drops
// the rows themselves, once the lock is released (storework.go). The caller
// holds the lock.
func (r *resolver) forgetDurable(ws ids.WorkspaceID) {
	if r.deps.DurableRows == nil {
		return
	}
	log := r.logger(ws)
	r.writeAfterUnlock(func(ctx context.Context) error { return r.deps.DurableRows.ClearDurableFeedRows(ctx, ws) },
		func(err error) {
			log.Error(opDurable, "the durable rows could not be forgotten; a new daemon would draw the reset conversation's rows again",
				dlog.Context{"cause": err.Error()})
		}, nil)
}

// reserveOrder advances a feed's key counters past a key restored into it, so
// a row this daemon mints later can never take a restored row's key or sort
// above it: the counters live only in memory, and a new daemon's start at zero.
func reserveOrder(f *feedState, key string) error {
	if base, n, follower, err := feedorder.SplitFollower(key); follower {
		if err != nil {
			return err
		}
		if f.followers[base] < n {
			f.followers[base] = n
		}
		return nil
	}
	const subWidth = 8
	if len(key) <= subWidth {
		return fmt.Errorf("the order key %q is too short to be an entry key", key)
	}
	base := key[:len(key)-subWidth]
	sub, err := strconv.ParseUint(key[len(key)-subWidth:], 16, 32)
	if err != nil {
		return fmt.Errorf("the order key %q has no entry index: %w", key, err)
	}
	if uint64(f.entryRows[base]) <= sub {
		f.entryRows[base] = uint32(sub) + 1
	}
	return nil
}

// retiredMergeTab reports whether ROW is a merge tab recorded with a kind
// arm frontend.v1.FeedMergeTab has retired (the conflicts and fixes tabs, now
// parts of a commit's and a run's subtabs): it decodes with no kind, and no
// client can draw it.
// carriesUnknownFields reports whether ROW, decoded from RAW, carries anywhere
// in it a field this build has no descriptor for: proto.Equal compares unknown
// fields, so the row differs from RAW decoded with them discarded.
func carriesUnknownFields(raw []byte, row *frontendv1.FeedRow) bool {
	known := &frontendv1.FeedRow{}
	if err := (proto.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(raw, known); err != nil {
		return true
	}
	return !proto.Equal(row, known)
}

func retiredMergeTab(row *frontendv1.FeedRow) bool {
	tab := row.GetMergeTab()
	return tab != nil && tab.GetKind() == nil
}

// rankRead is the store's answer for where one durable row is recorded
// (DurableRows.DurableFeedRowRank), read off the lock.
type rankRead struct {
	plane int
	key   string
	found bool
	err   error
}

// recordedRank is AT for the first draw in this daemon of durable row ID on
// feed F: the rank the store records it at (READ), when it records it. A
// ROW'S ORDER KEY IS FIXED FOR ITS WHOLE LIFE (wsm.PutDurableFeedRow), but
// this daemon's memory of it is only what it restored as the workspace's feed
// state was born, and another daemon may record the row after that (a
// handover: both daemons write for the workspace until its transfer lands).
// Drawn at a key of its own, the row's record was refused and a new daemon
// never drew it again (2026-11-16, merge-queue-active-clock's merge head, 46
// times). A read that failed is an ERROR, and the row is drawn at a key of
// its own, whose record the store refuses if it disagrees. The caller holds
// the lock; the read was made before it was taken (upsertDurable).
func (r *resolver) recordedRank(s *wsState, f *feedState, id string, at placement, read rankRead) placement {
	fields := dlog.Context{"row": id}
	if read.err != nil {
		fields["cause"] = read.err.Error()
		r.logger(s.id).Error(opDurable, "could not read where a durable row is recorded; it is drawn at a key of its own", fields)
		return at
	}
	if !read.found {
		return at
	}
	if err := reserveOrder(f, read.key); err != nil {
		fields["cause"], fields["key"] = err.Error(), read.key
		r.logger(s.id).Error(opDurable, "a durable row's recorded order key cannot be read; it is drawn at a key of its own", fields)
		return at
	}
	r.logger(s.id).Info(opDurable, "a durable row this daemon never drew is drawn where the store records it", withKey(fields, read.key))
	at.inherit = &rowRank{plane: rowPlane(read.plane), key: read.key}
	return at
}

// withKey is FIELDS naming KEY.
func withKey(fields dlog.Context, key string) dlog.Context {
	fields["key"] = key
	return fields
}
