package feed

import (
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// WHERE EVERY ROW LANDED IS RECORDED ONCE PER HOLD OF THE RESOLVER'S MUTEX.
// Every row is placed under that mutex, and one entry into the resolver (a
// history page replayed, a workspace's durable rows restored, a subagent's
// transcript folded in, one live frame) places its rows in one hold. So the
// hold is the run: it collects the rows it places, and its release writes them
// (heldMutex.release), whichever way the entry returned, a panic's unwinding
// included. There is no timer and nothing to remember to flush; only a process
// that dies inside a hold loses the lines of the rows that hold had placed.
//
// Written a record a row, these were 101,000 records and 81 MB of the daemon's
// log in ten hours, some 500 of each record's 800 bytes the envelope every
// record repeats, and half of the rows were placed in runs (2026-12-24).
//
// A RUN IS AS LONG AS THE ROWS ONE HOLD PLACES: one history page's, or one
// workspace's durable rows, at about 200 bytes a row. The longest run in those
// ten hours was 730 rows, some 150 KB. bin/logs-reader.go reads a line of any
// length (eachLine), so a run is never split.

// opRowPlaced is the operation a placement is recorded under, a lone row's and
// a run's alike, so one row is found by its id whichever record names it.
const opRowPlaced = "daemon.feed.row_placed"

// placedRow is one row's first placement in its feed's order.
type placedRow struct {
	ws    ids.WorkspaceID
	feed  string
	row   string
	plane string
	key   string
	how   string
	index int
	seq   uint64
	turn  string
	quiet bool
	// supersedes is the thinking row this placement superseded
	// (superseded.go), and provesInterim the response it proved interim
	// (interim.go); each empty when it did neither.
	supersedes    string
	provesInterim string
}

// notePlaced adds P to the current hold's placements and answers it, so the
// caller states on it what else the placement changed before the hold ends.
// Called with r.mu held.
func (r *resolver) notePlaced(p *placedRow) *placedRow {
	if !r.mu.Held() {
		panic("feed: a row was placed outside a hold of the resolver's mutex")
	}
	r.mu.placed = append(r.mu.placed, p)
	return p
}

// recordPlaced writes the rows one hold placed: a record for each workspace it
// placed rows of, in the order it first placed one. Called with r.mu held.
func (r *resolver) recordPlaced(placed []*placedRow) {
	var order []ids.WorkspaceID
	runs := map[ids.WorkspaceID][]*placedRow{}
	for _, p := range placed {
		if _, seen := runs[p.ws]; !seen {
			order = append(order, p.ws)
		}
		runs[p.ws] = append(runs[p.ws], p)
	}
	for _, ws := range order {
		run := runs[ws]
		if len(run) == 1 {
			r.logger(ws).Info(opRowPlaced, "a row was placed in the feed order at first draw",
				dlog.Merge(run[0].own(), run[0].shareable()))
			continue
		}
		r.logger(ws).With(runContext(run)).Info(opRowPlaced, "{count} rows were placed in the feed order at first draw, in one entry into the resolver",
			dlog.Context{"count": len(run)})
	}
}

// runContext is a run's evidence: what every row of it shares stated once,
// beside ROWS, which states for each row, in placement order, everything else.
func runContext(run []*placedRow) dlog.Context {
	shared := run[0].shareable()
	for _, p := range run[1:] {
		for field, value := range p.shareable() {
			if shared[field] != value {
				delete(shared, field)
			}
		}
	}
	rows := make([]dlog.Context, 0, len(run))
	for _, p := range run {
		row := p.own()
		for field, value := range p.shareable() {
			if _, once := shared[field]; !once {
				row[field] = value
			}
		}
		rows = append(rows, row)
	}
	return dlog.Merge(shared, dlog.Context{"rows": rows})
}

// own is what a placement states for its row alone.
func (p *placedRow) own() dlog.Context {
	fields := dlog.Context{"row": p.row, "key": p.key, "index": p.index, "seq": p.seq}
	if p.supersedes != "" {
		fields["supersedes"] = p.supersedes
	}
	if p.provesInterim != "" {
		fields["proves_interim"] = p.provesInterim
	}
	return fields
}

// shareable is what the rows of one run may have in common.
func (p *placedRow) shareable() dlog.Context {
	return dlog.Context{"feed": p.feed, "plane": p.plane, "how": p.how, "turn": p.turn, "quiet": p.quiet}
}
