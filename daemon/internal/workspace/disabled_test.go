package workspace

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/sessionapi"
	"zettel/daemon/internal/state/workspacestate"
	frontendv1 "zettel/proto/frontend/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

// disabledRecord is WS, disabled.
func disabledRecord(ws workspacestate.Workspace) workspacestate.Workspace {
	at := time.Unix(100, 0)
	ws.DisabledAt = &at
	return ws
}

func TestSetDisabledDisableEndsTheSessionAndDrawsTheRow(t *testing.T) {
	for name, live := range map[string]bool{"a live session is ended": true, "a workspace holding none is only marked": false} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.fleet.live["w1"] = live
			marked := false
			f.fleet.onFence = func() { marked = f.db.workspaces["w1"].DisabledAt != nil }

			// Act
			err := f.verbs.SetDisabled(context.Background(), "w1", true)

			// Assert
			if err != nil {
				t.Fatalf("SetDisabled: %v", err)
			}
			if !marked {
				t.Fatal("the starts were fenced before the mark was recorded, so a start could slip between")
			}
			if f.fleet.Held("w1") || (len(f.fleet.stopped) == 1) != live {
				t.Fatalf("held = %v, stops = %+v; want the session ended iff one ran", f.fleet.Held("w1"), f.fleet.stopped)
			}
			if len(f.feed.synthesized) == 0 || f.feed.synthesized[0].GetWorkspaceDisabled().GetNotice().GetText() != DisabledNotice {
				t.Fatalf("rows = %v, want the disabled notice", f.feed.synthesized)
			}
			if !slices.Equal(f.fleet.fences, []string{"fence w1", "release w1"}) {
				t.Fatalf("fences = %v, want the starts fenced for the stop and released, or an enabled workspace never starts again", f.fleet.fences)
			}
			if len(f.disabledEdges) != 1 {
				t.Fatalf("keeper edges = %v, want one", f.disabledEdges)
			}
			if told, ok := f.merge.disabled["w1"]; !ok || !told {
				t.Fatalf("the merge queue was told %v (told %v), want w1 disabled", told, ok)
			}
		})
	}
}

func TestSetDisabledEnableRetiresTheRowAndDrivesWhatWaits(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.db.with(disabledRecord(f.workspace("w1", t.TempDir())))

	// Act
	err := f.verbs.SetDisabled(context.Background(), "w1", false)

	// Assert
	if err != nil {
		t.Fatalf("SetDisabled: %v", err)
	}
	if f.db.workspaces["w1"].Disabled() || len(f.feed.retired) != 1 || len(f.queue.driven) != 1 {
		t.Fatalf("disabled = %v, retired = %v, driven = %v; want enabled, one row retired, one drive",
			f.db.workspaces["w1"].Disabled(), f.feed.retired, f.queue.driven)
	}
	if told, ok := f.merge.disabled["w1"]; !ok || told {
		t.Fatalf("the merge queue was told %v (told %v), want w1 enabled", told, ok)
	}
}

func TestSetDisabledRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange
	f := newFixture(t)

	// Act
	err := f.verbs.SetDisabled(context.Background(), "nope", true)

	// Assert
	asRefusal(t, err, ArmUnknownWorkspace)
}

func TestSetDisabledSurfacesEachFailedStep(t *testing.T) {
	broken := errors.New("disk I/O error")
	tests := []struct {
		name     string
		disabled bool
		arrange  func(f *fixture)
	}{
		{name: "the mark", disabled: true, arrange: func(f *fixture) { f.db.setDisabledErr = broken }},
		{name: "the fence", disabled: true, arrange: func(f *fixture) { f.fleet.fenceErr = broken }},
		{name: "the stop", disabled: true, arrange: func(f *fixture) { f.fleet.live["w1"] = true; f.fleet.stopErr = broken }},
		{name: "the drive", arrange: func(f *fixture) { f.queue.driveErr = broken }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			tt.arrange(f)

			// Act
			err := f.verbs.SetDisabled(context.Background(), "w1", tt.disabled)

			// Assert
			if !errors.Is(err, broken) {
				t.Fatalf("err = %v, want the failed step surfaced", err)
			}
		})
	}
}

func TestStandDownDisabledEndsOnlyTheDisabledHeldSessions(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.db.with(disabledRecord(f.workspace("w2", t.TempDir())))
	f.db.with(disabledRecord(f.workspace("w3", t.TempDir())))
	f.fleet.live["w1"], f.fleet.live["w2"], f.fleet.live["w3"] = true, true, false

	// Act
	err := f.verbs.StandDownDisabled(context.Background())

	// Assert
	if err != nil || len(f.fleet.stopped) != 1 || f.fleet.stopped[0].WS != "w2" {
		t.Fatalf("StandDownDisabled = %v, stops = %+v; want w2's session alone ended", err, f.fleet.stopped)
	}
}

func TestStandDownDisabledRecordsAFailureByWhatEndedIt(t *testing.T) {
	broken := errors.New("disk I/O error")
	list := func(f *fixture, err error) { f.db.listWorkspacesErr = err }
	fence := func(f *fixture, err error) { f.fleet.fenceErr = err }
	tests := []struct {
		name   string
		fail   func(f *fixture, err error)
		err    error
		exited bool
		want   string
	}{
		{name: "the list failed", fail: list, err: broken, want: dlog.LevelError},
		{name: "the list ran out of its own time", fail: list, err: context.DeadlineExceeded, want: dlog.LevelError},
		{name: "the list was cut by the exit", fail: list, err: context.Canceled, exited: true, want: dlog.LevelInfo},
		{name: "the list failed as the daemon exited", fail: list, err: broken, exited: true, want: dlog.LevelError},
		{name: "the fence failed", fail: fence, err: broken, want: dlog.LevelError},
		{name: "the fence was cut by the exit", fail: fence, err: context.Canceled, exited: true, want: dlog.LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the exit, where there is one, comes with the failure.
			f := newFixture(t)
			record := disabledRecord(f.workspace("w1", t.TempDir()))
			f.db.with(record)
			f.fleet.live["w1"] = true
			tt.fail(f, tt.err)
			ctx, exit := context.WithCancel(context.Background())
			defer exit()
			if tt.exited {
				exit()
			}

			// Act
			var err error
			if f.db.listWorkspacesErr != nil {
				err = f.verbs.StandDownDisabled(ctx)
			} else {
				err = f.verbs.(*verbs).standDownDisabled(ctx, f.log.logger, "w1")
			}

			// Assert
			if !errors.Is(err, tt.err) || len(f.fleet.stopped) != 0 {
				t.Fatalf("err = %v, stops = %+v; want %v surfaced and nothing ended", err, f.fleet.stopped, tt.err)
			}
			if !hasRecord(f, tt.want, opSetDisabled) || hasRecord(f, dlog.LevelError, opSetDisabled) != (tt.want == dlog.LevelError) {
				t.Fatalf("records = %+v, want the failure at %s alone", f.log.logger.Records(), tt.want)
			}
		})
	}
}

func TestStandDownDisabledBeginsNoWorkspaceAfterTheExit(t *testing.T) {
	// Arrange: the exit comes while the first of two is stood down.
	f := newFixture(t)
	f.db.with(disabledRecord(f.workspace("w1", t.TempDir())))
	f.db.with(disabledRecord(f.workspace("w2", t.TempDir())))
	f.fleet.live["w1"], f.fleet.live["w2"] = true, true
	ctx, exit := context.WithCancel(context.Background())
	defer exit()
	f.fleet.onFence = exit

	// Act
	err := f.verbs.StandDownDisabled(ctx)

	// Assert
	if !errors.Is(err, context.Canceled) || len(f.fleet.stopped) != 1 {
		t.Fatalf("StandDownDisabled = %v, stops = %+v; want the exit surfaced and one session ended", err, f.fleet.stopped)
	}
	if hasRecord(f, dlog.LevelError, opSetDisabled) || hasRecord(f, dlog.LevelError, opKill) {
		t.Fatalf("records = %+v, want no error for a pass the exit cut", f.log.logger.Records())
	}
}

func TestAnswerColdGateOfADisabledWorkspaceSpendsNothing(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.db.with(disabledRecord(f.workspace("w1", t.TempDir())))
	served, _ := coldCompactMenu()
	f.cards.coldGate = &ServedColdGate{VendorSessionID: "vendor-1", Compact: served}

	// Act
	err := f.verbs.PassColdGate(context.Background(), "w1")

	// Assert
	asRefusal(t, err, ArmWorkspaceDisabled)
	if f.cards.coldGatesCleared != 0 || len(f.fleet.resumes) != 0 {
		t.Fatalf("gates spent = %d, re-opens = %d; want the gate left standing", f.cards.coldGatesCleared, len(f.fleet.resumes))
	}
}

func TestADisabledWorkspaceIsNeverStarted(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	f.db.with(disabledRecord(f.workspace("w1")))

	// Act
	err := f.fleet.Start(context.Background(), "w1")

	// Assert
	if !errors.Is(err, sessionapi.ErrWorkspaceDisabled) || !sessionapi.IsStandDown(err) {
		t.Fatalf("Start = %v, want ErrWorkspaceDisabled, a stand-down", err)
	}
	if f.supervisor.spawnAttempts != 0 {
		t.Fatalf("spawn attempts = %d, want none", f.supervisor.spawnAttempts)
	}
}

func TestADisabledWorkspacesColdGateIsNeverReopened(t *testing.T) {
	// Arrange
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	parkedGate(t, f, ws)
	f.db.with(disabledRecord(f.db.workspaces["w1"]))
	spawned := f.supervisor.spawnAttempts

	// Act
	err := f.fleet.ResumeCold(context.Background(), ws.ID, ColdResume{VendorSessionID: "vendor-1", Remediation: payRemediation()})

	// Assert
	if !errors.Is(err, sessionapi.ErrWorkspaceDisabled) || f.supervisor.spawnAttempts != spawned {
		t.Fatalf("ResumeCold = %v, spawns %d; want ErrWorkspaceDisabled and none", err, f.supervisor.spawnAttempts-spawned)
	}
}

func TestADisabledWorkspacesResponseLinksAreNotTitled(t *testing.T) {
	// Arrange
	f := newFixture(t)
	record := disabledRecord(f.workspace("w1", t.TempDir()))

	// Act
	adds, retitles, err := f.verbs.(*verbs).titleLinks(context.Background(), dlog.NewTestLogger(), record, "see it", nil, []string{"https://example.com"})

	// Assert
	if err != nil || adds != nil || retitles != nil {
		t.Fatalf("titleLinks = %v, %v, %v; want nothing asked", adds, retitles, err)
	}
}

func TestStatusSaysTheWorkspaceIsDisabled(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.db.with(disabledRecord(f.workspace("w1", t.TempDir())))
	f.footer.statuses = map[ids.WorkspaceID]*frontendv1.FooterStatus{"w1": footerIdle()}

	// Act
	status, err := f.verbs.Status(context.Background(), "w1")

	// Assert
	if err != nil || !status.GetDisabled() {
		t.Fatalf("Status = %v, %v; want disabled", status, err)
	}
}

func TestSetDisabledStatesTheMarkToTheTopbar(t *testing.T) {
	for name, disabled := range map[string]bool{"a disable": true, "an enable": false} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.workspace("w1", t.TempDir())

			// Act
			err := f.verbs.SetDisabled(context.Background(), "w1", disabled)

			// Assert
			if err != nil {
				t.Fatalf("SetDisabled: %v", err)
			}
			if !slices.Equal(f.topbarDisabledMarks, []bool{disabled}) {
				t.Fatalf("the topbar was told %v, want %v once", f.topbarDisabledMarks, disabled)
			}
		})
	}
}
