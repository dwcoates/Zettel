package feed

import (
	"context"

	"zettel/daemon/internal/state/displaystate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/feedid"
	"zettel/daemon/internal/ids"
)

// WHAT THIS DAEMON'S OWN WORK RECORDS FOR A WORKSPACE IT RELEASED IS STILL
// RECORDED (release.go). A merge, a child, a hot reload or an agent of a
// daemon left running after a deploy draws into the feed of a workspace
// another daemon now serves, and the record is the only way the row reaches
// it: the serving daemon draws it when it next reads its rows. Dropped, a
// merge bubble the store holds live would run forever.
//
// THE ROW IS DRAWN ON A STATE MADE FOR THE ONE WRITE and never stored, through
// the one draw every durable row takes (drawDurable), so there is no second
// way to rank or encode a row. Its publications are held and never released
// (wsState.holdingPushes): no tail follows it.
//
// WHAT THE STATE KNOWS IS WHAT THE STORE HOLDS (standRecorded): the row as
// recorded, which gives it its rank, the reader's fold and the moment it was
// first drawn, and the places of its feed's other recorded rows, which a new
// row's key follows and never repeats. The rows of the conversation itself are
// not there. So a row recorded for the first time in an agent's book is keyed
// at the moment it is made, as in a feed whose newest page is not loaded
// (mintOrder), and one in any other feed follows the newest recorded row,
// where the served feed would have it follow the newest row of any kind.
//
// THE READ, THE DRAW AND THE WRITE ARE ONE STEP of the store queue, so two
// late writes of one row see each other's record and can never be reordered.

// recordedRows is what the store holds for a workspace, read for one late
// write.
type recordedRows struct {
	rows []displaystate.DurableFeedRow
	err  error
}

// rank answers where row ID is recorded.
func (d recordedRows) rank(id string) rankRead {
	for _, row := range d.rows {
		if row.RowID == id {
			return rankRead{plane: row.Plane, key: row.OrderKey, found: true}
		}
	}
	return rankRead{err: d.err}
}

// lateDraw draws one late write's row on S, a state made for it alone, and
// answers the row's write, nil for none.
type lateDraw func(s *wsState, recorded recordedRows) *durableWrite

// recordLate queues the late write of durable ROW at AT for released WS, asked
// for by CALL. Called with r.mu held.
func (r *resolver) recordLate(ws ids.WorkspaceID, call string, at placement, row *frontendv1.FeedRow) {
	r.afterUnlock(func(hold storeHold) { r.recordReleased(hold, ws, call, r.lateRow(at, row)) })
}

// recordLateSent queues the late write of the sent row COMPOSE draws for
// released SENDER, whose text links as it did before the release: the pull
// requests the sender named are read for this write and lent to it. Called
// with r.mu held.
func (r *resolver) recordLateSent(sender ids.WorkspaceID, at placement, compose func(*wsState) *frontendv1.FeedRow) {
	mark, _ := r.releasedMark(sender)
	r.afterUnlock(func(hold storeHold) {
		pulls := r.readPulls(context.Background(), sender)
		r.recordReleased(hold, sender, "SentPrompt", func(s *wsState, recorded recordedRows) *durableWrite {
			defer r.lendPulls(sender, mark, pulls)()
			return r.lateRow(at, compose(s))(s, recorded)
		})
	})
}

// foldReleased queues the reader's FOLDED on merge head ID of released WS, and
// sets OUTCOME once its write has run: THE FOLD IS KEPT ONLY WHEN THE STORE
// TOOK IT, since nothing else holds it here. Called with r.mu held.
func (r *resolver) foldReleased(ws ids.WorkspaceID, id *frontendv1.FeedId, folded bool, outcome *MergeFoldOutcome) {
	root := feedid.Feed{Root: true}
	r.afterUnlock(func(hold storeHold) {
		unkept := MergeFoldNoHead
		kept := r.recordReleased(hold, ws, "SetMergeFold", func(s *wsState, recorded recordedRows) *durableWrite {
			if recorded.err != nil {
				r.logger(ws).Error(opRelease,
					"the rows of a workspace this daemon released could not be read; a merge bubble's fold was not recorded",
					dlog.WithCause(dlog.Context{"row": id.GetValue(), "folded": folded}, recorded.err))
				unkept = MergeFoldStoreFailed
				return nil
			}
			if !r.standRecorded(s, root, recorded, id.GetValue()) {
				unkept = MergeFoldStoreFailed
				return nil
			}
			if _, ok := r.foldMergeHead(s, id, folded); !ok {
				return nil
			}
			// The head is held, so only its write can fail from here.
			unkept = MergeFoldStoreFailed
			write, _ := r.encodeDurable(s, root, id.GetValue(), "")
			return write
		})
		if kept {
			*outcome = MergeFoldKept
		} else {
			*outcome = unkept
		}
	})
}

// recordLateRollback queues the record of TURNS as rolled back for released
// WS, whose serving daemon refuses their rows from its next start on. Called
// with r.mu held.
func (r *resolver) recordLateRollback(ws ids.WorkspaceID, turns []ids.TurnID) *storeOutcome {
	if r.deps.RolledBack == nil {
		r.noteRefused(ws, "RollBackTurns")
		return &storeOutcome{}
	}
	log := r.logger(ws)
	fields := dlog.Context{"turns": len(turns), "first": firstTurn(turns)}
	return r.writeAfterUnlock(func(ctx context.Context) error { return r.deps.RolledBack.RecordRolledBackTurns(ctx, ws, turns) },
		func(err error) {
			log.Error(opRelease,
				"rolled-back turns of a workspace this daemon released could not be recorded; the daemon that serves it will draw them", dlog.WithCause(fields, err))
		}, func() {
			log.Debug(opRelease, "rolled-back turns of a workspace this daemon released were recorded for the daemon that serves it", fields)
		})
}

// lateRow is the late draw of durable ROW at AT: the publication the row's
// caller asked for, over the row as the store holds it.
func (r *resolver) lateRow(at placement, row *frontendv1.FeedRow) lateDraw {
	return func(s *wsState, recorded recordedRows) *durableWrite {
		id := row.GetId().GetValue()
		r.standRecorded(s, at.feed, recorded, id)
		f := r.feed(s, at.feed)
		placed := at
		if _, stands := f.rank[id]; !stands {
			placed = r.recordedRank(s, f, id, at, recorded.rank(id))
		}
		write, _ := r.drawDurable(s, placed, row)
		return write
	}
}

// recordReleased makes one late write for released WS, asked for by CALL: DRAW
// draws the row on a state made here, dropped as it returns. It is one step of
// the store queue, run through HOLD, and answers whether the store took a
// write; a write it refused is recorded at ERROR here.
func (r *resolver) recordReleased(hold storeHold, ws ids.WorkspaceID, call string, draw lateDraw) (written bool) {
	if r.deps.DurableRows == nil {
		hold.settle(func() { r.noteRefused(ws, call) })
		return false
	}
	var recorded recordedRows
	recorded.rows, recorded.err = r.deps.DurableRows.DurableFeedRows(context.Background(), ws)
	var write *durableWrite
	hold.settle(func() {
		s := newWSState(ws, r.deps.Now())
		s.holdingPushes = true
		write = draw(s, recorded)
	})
	write.run(func() {
		written = true
		r.releasedLogger(ws).Debug(opRelease,
			"a durable row of a workspace this daemon released was recorded for the daemon that serves it",
			dlog.Context{"call": call})
	})
	return written
}

// standRecorded stands what the store holds of FEED on S: row ID drawn as it
// is recorded, and every other row's place alone, which is all a write of ID
// reads of them. A place that cannot be read is recorded at ERROR and left
// out. False is a row ID that is recorded and cannot be read back, which
// drawRecorded has recorded at ERROR. Called with r.mu held.
func (r *resolver) standRecorded(s *wsState, feed feedid.Feed, recorded recordedRows, id string) (readable bool) {
	key := r.feedKey(s.id, feed)
	readable = true
	for _, stored := range recorded.rows {
		if stored.RowID == id {
			_, unread := r.drawRecorded(s, r.readBack([]displaystate.DurableFeedRow{stored}))
			readable = unread == 0
			continue
		}
		ref, err := r.deps.Decode(&frontendv1.FeedId{Value: stored.RowID})
		if err == nil {
			if r.feedKey(s.id, ref.Feed) != key {
				continue
			}
			err = reserveOrder(r.feed(s, feed), stored.OrderKey)
		}
		if err != nil {
			r.logger(s.id).Error(opRelease,
				"the place of a recorded row could not be read; a late row of its feed is ranked without it",
				dlog.WithCause(dlog.Context{"row": stored.RowID, "key": stored.OrderKey}, err))
			continue
		}
		r.feed(s, feed).insert(stored.RowID, rowRank{plane: rowPlane(stored.Plane), key: stored.OrderKey})
	}
	return readable
}
