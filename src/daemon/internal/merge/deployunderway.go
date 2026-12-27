package merge

import (
	"context"
	"sync"
	"time"

	"zettel/daemon/internal/state/deploystate"
	"zettel/daemon/internal/state/mergestate"
)

// deployUnderWay is the deploy this daemon knows has not ended: the one that
// began here, or the one it took over from its predecessor.
//
// A CHECK'S ROUND NEVER STARTS BEFORE ITS DEPLOY'S ENDING IS RECORDED. The
// round writes the lead's brief from the check's row, so a round that read the
// row first told the lead the ending was not recorded, and read a window the
// rollout was still logging into (2026-12-26 13:45:29Z: the adoption of the
// lead ran the round 0.4s before the takeover recorded its deploy finished).
// The deploy is marked under way before its check is owed, and unmarked only
// after its ending is recorded, so owedCheck, which reads the mark and the row
// under one lock, never answers a row older than the mark it read. The edge
// that unmarks the deploy runs the pass after it
// (Check, from the daemon's deploy edges), so no passed-over round is lost.
type deployUnderWay struct {
	mu sync.RWMutex
	// began is the start of the deploy that began here, zero for none.
	began time.Time
	// takenOver is a deploy this daemon took over. Its start is not in
	// memory, so it stands for every check with no ending recorded.
	takenOver bool
}

// begin marks the deploy that began AT under way.
func (d *deployUnderWay) begin(at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.began = at
}

// end unmarks the deploy that began AT. A newer deploy's mark stands.
func (d *deployUnderWay) end(at time.Time) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.began.Equal(at) {
		d.began = time.Time{}
	}
}

// takeOver marks a deploy taken over from the predecessor under way.
func (d *deployUnderWay) takeOver() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.takenOver = true
}

// endTakenOver unmarks the deploy taken over.
func (d *deployUnderWay) endTakenOver() {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.takenOver = false
}

// coversLocked reports whether M is the check of a deploy still under way.
// Callers hold mu.
func (d *deployUnderWay) coversLocked(m *deploystate.DeployCheck) bool {
	if m == nil || m.DeployEnding != "" {
		return false
	}
	return d.takenOver || (!d.began.IsZero() && d.began.Equal(m.OwedAt))
}

// owedCheck reads the check REPO owes, nil for none, and whether its deploy is
// still under way here.
func (o *orchestrator) owedCheck(ctx context.Context, repo mergestate.RepoKey) (*deploystate.DeployCheck, bool, error) {
	o.underWay.mu.RLock()
	defer o.underWay.mu.RUnlock()
	m, err := o.deps.DB.DeployCheckOf(ctx, repo)
	if err != nil {
		return nil, false, err
	}
	return m, o.underWay.coversLocked(m), nil
}

// DeployTakenOver implements Orchestrator.
func (o *orchestrator) DeployTakenOver() { o.underWay.takeOver() }
