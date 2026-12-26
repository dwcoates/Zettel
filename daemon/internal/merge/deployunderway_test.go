package merge

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/deploystate"
)

// leftToDeploysEnd is the record of a pass that left a check to its deploy's end.
const leftToDeploysEnd = "the check's deploy is still under way; the pass its end runs takes the check"

func TestNoRoundStartsBeforeItsDeploysEndingIsRecorded(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		// began is how the deploy came to be under way here, and ended how
		// this daemon records its end.
		began func(t *testing.T, h *harness)
		ended func(h *harness) error
	}{
		{name: "a deploy that began here", began: func(t *testing.T, h *harness) {
			if err := h.o.OweDeployChecks(ctx, deployStarted); err != nil {
				t.Fatalf("OweDeployChecks: %v", err)
			}
		}, ended: func(h *harness) error { return h.o.NoteDeployEnding(ctx, deployStarted, deploystate.DeployFinished) }},
		{name: "a deploy taken over", began: func(t *testing.T, h *harness) {
			owe(t, h)
			h.o.DeployTakenOver()
		}, ended: func(h *harness) error { return h.o.NoteTakenOverDeployEnding(ctx, deploystate.DeployFinished) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			h := checked(t)
			tt.began(t, h)

			// Act: the pass an adoption runs, mid-deploy.
			h.o.Check(ctx)

			// Assert
			if m := owedCheck(t, h); m == nil || m.Prompted() {
				t.Fatalf("check %+v, want it owed and untold while its deploy is under way", m)
			}
			if _, ok := dlog.FindRecord(h.logs.Records(), dlog.RecordQuery{Level: "info", Operation: opDeployCheck, Message: leftToDeploysEnd}); !ok {
				t.Fatalf("records = %v, want the check passed over", h.logs.Records())
			}

			// Act: the deploy's end, then the pass that edge runs.
			if err := tt.ended(h); err != nil {
				t.Fatalf("record the ending: %v", err)
			}
			m, deploying, err := h.o.owedCheck(ctx, deployCheckKey(h))

			// Assert
			if err != nil || deploying || m == nil || m.DeployEnding != deploystate.DeployFinished {
				t.Fatalf("owedCheck = (%+v, %v, %v), want the check ready with its ending", m, deploying, err)
			}
		})
	}
}

func TestAnEndingThatCannotBeRecordedStillLetsTheRoundRun(t *testing.T) {
	// Arrange
	ctx := context.Background()
	h := checked(t)
	if err := h.o.OweDeployChecks(ctx, deployStarted); err != nil {
		t.Fatalf("OweDeployChecks: %v", err)
	}
	h.db.mu.Lock()
	h.db.endingErr = errors.New("database is locked")
	h.db.mu.Unlock()

	// Act
	noteErr := h.o.NoteDeployEnding(ctx, deployStarted, deploystate.DeployFinished)
	m, deploying, err := h.o.owedCheck(ctx, deployCheckKey(h))

	// Assert
	if noteErr == nil {
		t.Fatal("NoteDeployEnding = nil, want the failure answered")
	}
	if err != nil || deploying || m == nil {
		t.Fatalf("owedCheck = (%+v, %v, %v), want the check ready, told without its ending", m, deploying, err)
	}
}

func TestADeployUnderWayCoversOnlyItsOwnCheck(t *testing.T) {
	newer := deployStarted.Add(time.Minute)
	tests := []struct {
		name  string
		mark  func(d *deployUnderWay)
		check *deploystate.DeployCheck
		want  bool
	}{
		{name: "no check owed", mark: func(d *deployUnderWay) { d.takeOver() }},
		{name: "no deploy under way", mark: func(*deployUnderWay) {}, check: &deploystate.DeployCheck{OwedAt: deployStarted}},
		{name: "the check of the deploy that began here", mark: func(d *deployUnderWay) { d.begin(deployStarted) }, check: &deploystate.DeployCheck{OwedAt: deployStarted}, want: true},
		{name: "another deploy's check", mark: func(d *deployUnderWay) { d.begin(newer) }, check: &deploystate.DeployCheck{OwedAt: deployStarted}},
		{name: "an older deploy's end leaves the newer one under way", mark: func(d *deployUnderWay) { d.begin(newer); d.end(deployStarted) }, check: &deploystate.DeployCheck{OwedAt: newer}, want: true},
		{name: "a check with no ending, a deploy taken over", mark: func(d *deployUnderWay) { d.takeOver() }, check: &deploystate.DeployCheck{OwedAt: deployStarted}, want: true},
		{name: "a check whose ending is recorded, a deploy taken over", mark: func(d *deployUnderWay) { d.takeOver() }, check: &deploystate.DeployCheck{OwedAt: deployStarted, DeployEnding: deploystate.DeployFinished}},
		{name: "a taken-over deploy that ended", mark: func(d *deployUnderWay) { d.takeOver(); d.endTakenOver() }, check: &deploystate.DeployCheck{OwedAt: deployStarted}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := &deployUnderWay{}
			tt.mark(d)

			// Act / Assert
			if got := d.coversLocked(tt.check); got != tt.want {
				t.Fatalf("coversLocked = %v, want %v", got, tt.want)
			}
		})
	}
}
