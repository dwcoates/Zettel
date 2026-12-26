package workspace

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	conversationv1 "zettel/proto/conversation/v1"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/bounce"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/effortlevel"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/shimclient"
)

const (
	effortLow  = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_LOW
	effortHigh = conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_HIGH
)

// effortFailure is a shim refusal carrying CAUSE.
func effortFailure(failure *shimv1.SetSessionEffortFailure) *shimv1.SetSessionEffortResponse {
	return &shimv1.SetSessionEffortResponse{Result: &shimv1.SetSessionEffortResponse_Failure{Failure: failure}}
}

// recordsAt lists the fleet fixture's records under OPERATION at LEVEL.
func recordsAt(f *fakeSurfaces, operation, level string) []map[string]any {
	var out []map[string]any
	for _, record := range dlog.FilterRecords(f.logger.Records(), dlog.RecordQuery{Level: level, Operation: operation}) {
		out = append(out, record.Context)
	}
	return out
}

func TestSetEffortArmNamesEachShimRefusal(t *testing.T) {
	tests := []struct {
		name    string
		failure *shimv1.SetSessionEffortFailure
		want    string
	}{
		{"not_supported", &shimv1.SetSessionEffortFailure{Cause: &shimv1.SetSessionEffortFailure_NotSupported{NotSupported: &shimv1.SetSessionEffortNotSupported{}}}, ArmEffortNotSupported},
		{"no_session", &shimv1.SetSessionEffortFailure{Cause: &shimv1.SetSessionEffortFailure_NoSession{NoSession: &shimv1.SetSessionEffortNoSession{}}}, ArmShimNoSession},
		{"vendor_refused", &shimv1.SetSessionEffortFailure{Cause: &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}}}, "vendor_refused"},
		{"not_landed", &shimv1.SetSessionEffortFailure{Cause: &shimv1.SetSessionEffortFailure_NotLanded{NotLanded: &shimv1.SetSessionEffortNotLanded{}}}, ArmShimEffortNotLanded},
		{"unset", &shimv1.SetSessionEffortFailure{}, ArmShimUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the table. Act.
			got := setEffortArm(tt.failure)

			// Assert.
			if got != tt.want {
				t.Errorf("setEffortArm = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestApplyEffortAnswersTheLevelTheShimConfirmed(t *testing.T) {
	// Arrange.
	client := &fakeClient{}

	// Act.
	got, err := applyEffort(context.Background(), client, effortHigh)

	// Assert.
	if err != nil || got != effortHigh {
		t.Fatalf("applyEffort = (%v, %v), want (high, nil)", got, err)
	}
}

func TestApplyEffortCarriesTheShimsRefusalByArmAndDetail(t *testing.T) {
	// Arrange.
	client := &fakeClient{effortResponse: effortFailure(&shimv1.SetSessionEffortFailure{
		Detail: "the vendor said no",
		Cause:  &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}},
	})}

	// Act.
	_, err := applyEffort(context.Background(), client, effortHigh)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != "vendor_refused" || refusal.Detail != "the vendor said no" {
		t.Fatalf("err = %v, want the vendor_refused refusal with its detail", err)
	}
}

func TestApplyEffortAnswersARefusalFromAShimStandingDownAsStoodDown(t *testing.T) {
	tests := []struct {
		name          string
		standingDown  bool
		wantStoodDown bool
	}{
		{name: "a shim this daemon is standing down", standingDown: true, wantStoodDown: true},
		{name: "a shim left serving", standingDown: false, wantStoodDown: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the vendor's query closed under the switch.
			client := &fakeClient{stoodDown: tt.standingDown, effortResponse: effortFailure(&shimv1.SetSessionEffortFailure{
				Detail: "Query closed before response received",
				Cause:  &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}},
			})}

			// Act.
			_, err := applyEffort(context.Background(), client, effortLow)

			// Assert.
			var refusal *ShimRefusal
			if !errors.As(err, &refusal) || refusal.Arm != "vendor_refused" || refusal.Detail != "Query closed before response received" {
				t.Fatalf("err = %v, want the vendor_refused refusal kept in the chain", err)
			}
			if got := errors.Is(err, shimclient.ErrStandDownOrdered); got != tt.wantStoodDown {
				t.Fatalf("errors.Is(err, ErrStandDownOrdered) = %v, want %v (err %v)", got, tt.wantStoodDown, err)
			}
			if got := switchFoundNoShim(err); got != tt.wantStoodDown {
				t.Fatalf("switchFoundNoShim = %v, want %v", got, tt.wantStoodDown)
			}
		})
	}
}

func TestApplyEffortRefusesASuccessStatingNoLevel(t *testing.T) {
	// Arrange.
	client := &fakeClient{effortResponse: &shimv1.SetSessionEffortResponse{
		Result: &shimv1.SetSessionEffortResponse_Success{Success: &shimv1.SetSessionEffortSuccess{}},
	}}

	// Act.
	_, err := applyEffort(context.Background(), client, effortHigh)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "no level in effect") {
		t.Fatalf("err = %v, want the missing level named", err)
	}
}

func TestApplyEffortSurfacesATransportFailure(t *testing.T) {
	// Arrange.
	client := &fakeClient{effortErr: errors.New("socket closed")}

	// Act.
	_, err := applyEffort(context.Background(), client, effortHigh)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "socket closed") {
		t.Fatalf("err = %v, want the transport failure", err)
	}
}

func TestFleetSetEffortRefusesNoSessionWithNoLiveShim(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")

	// Act.
	err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortHigh)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != ArmShimNoSession {
		t.Fatalf("err = %v, want the no_session refusal", err)
	}
}

func TestFleetSetEffortOnAShimWithNoSessionIsTheNoSessionRefusalAtInfo(t *testing.T) {
	// Arrange: the shim is up and has no session yet.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	f.client.effortResponse = effortFailure(&shimv1.SetSessionEffortFailure{
		Cause:  &shimv1.SetSessionEffortFailure_NoSession{NoSession: &shimv1.SetSessionEffortNoSession{}},
		Detail: "no session has been started on this shim",
	})

	// Act.
	err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortHigh)

	// Assert.
	t.Run("the caller gets the no_session refusal", func(t *testing.T) {
		var refusal *ShimRefusal
		if !errors.As(err, &refusal) || refusal.Arm != ArmShimNoSession {
			t.Fatalf("err = %v, want the no_session refusal", err)
		}
	})
	t.Run("it is recorded at INFO, never ERROR", func(t *testing.T) {
		if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 0 {
			t.Fatalf("error records = %v, want none", records)
		}
		if records := recordsAt(f.log, opSetEffort, "info"); len(records) != 1 || records[0]["effort"] != effortHigh.String() {
			t.Fatalf("info records = %v, want one naming the level", records)
		}
	})
}

func TestFleetSetEffortLeavesANewerPickAlone(t *testing.T) {
	// Arrange: a newer pick is on record when this switch lands.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	f.picked = effortLow

	// Act.
	err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortHigh)

	// Assert.
	if err != nil || len(f.client.efforts) != 1 || f.picked != effortLow {
		t.Fatalf("SetEffort = %v, asks %v, picked %v; want one ask and the newer low kept", err, f.client.efforts, f.picked)
	}
}

func TestFleetSetEffortThatIsNoFailureIsRecordedAtInfo(t *testing.T) {
	tests := []struct {
		name    string
		failure *shimv1.SetSessionEffortFailure
		want    string
	}{
		{name: "it never landed", want: ArmShimEffortNotLanded,
			failure: &shimv1.SetSessionEffortFailure{Cause: &shimv1.SetSessionEffortFailure_NotLanded{NotLanded: &shimv1.SetSessionEffortNotLanded{}}}},
		{name: "the model takes no such level", want: ArmEffortNotSupported,
			failure: &shimv1.SetSessionEffortFailure{Cause: &shimv1.SetSessionEffortFailure_NotSupported{NotSupported: &shimv1.SetSessionEffortNotSupported{}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			f.client.effortResponse = effortFailure(tt.failure)

			// Act.
			err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortHigh)

			// Assert.
			if refusalArm(err) != tt.want || len(recordsAt(f.log, opSetEffort, "error")) != 0 {
				t.Fatalf("SetEffort = %v, error records %v; want %s and none", err, recordsAt(f.log, opSetEffort, "error"), tt.want)
			}
			if records := recordsAt(f.log, opSetEffort, "info"); len(records) != 1 || records[0]["effort"] != effortHigh.String() {
				t.Fatalf("info records = %v, want one naming the level", records)
			}
		})
	}
}

func TestAPickALaterOneReplacedIsKeptAndSucceeds(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)
	f.db.selections = map[ids.WorkspaceID]sessionstate.Selections{"w1": {Effort: effortLow}}
	f.fleet.effortErr = &ShimRefusal{Verb: "SetSessionEffort", Arm: ArmShimEffortNotLanded}

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	if err != nil || f.topbarPicked != effortHigh {
		t.Fatalf("SetEffort = %v, picked %v; want success and high kept", err, f.topbarPicked)
	}
}

func TestAPickTheStoreDidNotTakeFails(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)
	f.topbarPickErr = errFake

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	if !errors.Is(err, errFake) || len(f.fleet.efforts) != 0 || len(f.queue.settingsRevivals) != 0 {
		t.Fatalf("SetEffort = %v, asks %v, revivals %v; want the store's failure alone", err, f.fleet.efforts, f.queue.settingsRevivals)
	}
}

func TestFleetSetEffortLeavesThePickAloneAndLogsWhenTheShimRefuses(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	f.client.effortResponse = effortFailure(&shimv1.SetSessionEffortFailure{
		Cause: &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}},
	})

	// Act.
	err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortHigh)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != "vendor_refused" {
		t.Fatalf("err = %v, want the vendor_refused refusal", err)
	}
	if f.picked != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		t.Errorf("picked = %v, want no pick recorded for a refusal", f.picked)
	}
	if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 1 || records[0]["effort"] != effortHigh.String() {
		t.Errorf("error records = %v, want one naming the level", records)
	}
}

// EVERY WAY A SESSION STARTS states the recorded pick in the start itself, and
// asks the new shim nothing after it: a second call was what a handover cut.
func TestEveryStartStatesTheRecordedEffort(t *testing.T) {
	begin := func(f *fleetFixture, ws ids.WorkspaceID) error { return f.fleet.Start(context.Background(), ws) }
	resumed := func(t *testing.T, f *fleetFixture, ws workspacestate.Workspace) {
		f.db.sessions[ws.ID] = sessionstate.Session{Workspace: ws.ID, VendorSessionID: "vendor-1"}
	}
	paths := []struct {
		name    string
		arrange func(t *testing.T, f *fleetFixture, ws workspacestate.Workspace)
		act     func(f *fleetFixture, ws ids.WorkspaceID) error
	}{
		{name: "a fresh start", act: begin},
		{name: "a cold bring-up", arrange: resumed, act: begin},
		{name: "a relaunch", arrange: resumed, act: func(f *fleetFixture, ws ids.WorkspaceID) error {
			_, err := f.fleet.Resume(context.Background(), ws, f.client)
			return err
		}},
		{name: "a cold gate's answer", arrange: func(t *testing.T, f *fleetFixture, ws workspacestate.Workspace) { parkedGate(t, f, ws) },
			act: func(f *fleetFixture, ws ids.WorkspaceID) error {
				return f.fleet.ResumeCold(context.Background(), ws, ColdResume{VendorSessionID: "vendor-1", Remediation: payRemediation()})
			}},
	}
	picks := []struct {
		name string
		pick conversationv1.AgentEffortLevel
		want *conversationv1.AgentEffortLevel
	}{
		{name: "picked", pick: effortHigh, want: effortHigh.Enum()},
		{name: "never picked"},
	}
	for _, path := range paths {
		for _, pick := range picks {
			t.Run(path.name+", "+pick.name, func(t *testing.T) {
				// Arrange.
				f := newFleetFixture(t)
				ws := f.workspace("w1")
				f.db.selections = map[ids.WorkspaceID]sessionstate.Selections{ws.ID: {Effort: pick.pick}}
				if path.arrange != nil {
					path.arrange(t, f, ws)
				}
				before := len(f.client.requests)

				// Act.
				if err := path.act(f, ws.ID); err != nil {
					t.Fatalf("%s: %v", path.name, err)
				}

				// Assert.
				if len(f.client.requests) != before+1 {
					t.Fatalf("StartSession requests = %v, want one more than %d", f.client.requests, before)
				}
				if got := f.client.requests[before].Effort; !reflect.DeepEqual(got, pick.want) {
					t.Errorf("stated effort = %v, want %v", got, pick.want)
				}
				if len(f.client.efforts) != 0 {
					t.Errorf("SetSessionEffort asks = %v, want none", f.client.efforts)
				}
			})
		}
	}
}

// THE DEFECT OF 2026-12-24 03:47:27Z (perf-switching): the daemon handed the
// workspace over while its StartSession was open, so nothing it meant to do
// after the start ever ran. The start had already stated the pick.
func TestAStartItsHandoverCutHasAlreadyStatedTheEffort(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.selections = map[ids.WorkspaceID]sessionstate.Selections{ws.ID: {Effort: effortHigh}}
	f.client.startErr = fmt.Errorf("%w: unavailable: unexpected EOF", shimclient.ErrDetached)

	// Act.
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert.
	if !errors.Is(err, shimclient.ErrDetached) {
		t.Fatalf("Start = %v, want the handover's cut", err)
	}
	if len(f.client.requests) != 1 || f.client.requests[0].GetEffort() != effortHigh {
		t.Fatalf("StartSession requests = %v, want one stating high", f.client.requests)
	}
}

func TestAStartWhosePickCannotBeReadIsRefusedAtError(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.selectionsErr = errFake

	// Act.
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert.
	if !errors.Is(err, errFake) || len(f.client.requests) != 0 {
		t.Fatalf("Start = %v, requests %v; want the store's failure and nothing started", err, f.client.requests)
	}
	if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 1 || records[0]["cause"] != errFake.Error() {
		t.Errorf("error records = %v, want one carrying the cause", records)
	}
}

func TestSetEffortRefusesWhenTheModelTakesNoLevel(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting()

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	asRefusal(t, err, ArmEffortNotSupported)
	if len(f.fleet.efforts) != 0 {
		t.Errorf("fleet asks = %v, want none", f.fleet.efforts)
	}
}

func TestSetEffortRefusesALevelTheSelectorNeverOffered(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortLow)

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	asRefusal(t, err, ArmEffortNotSupported)
	if len(f.fleet.efforts) != 0 {
		t.Errorf("fleet asks = %v, want none", f.fleet.efforts)
	}
}

func TestSetEffortAsksTheFleetForAServedLevel(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortLow, effortHigh)

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	if err != nil || len(f.fleet.efforts) != 1 || f.fleet.efforts[0].Level != effortHigh {
		t.Fatalf("SetEffort = %v, fleet asks = %v; want one ask for high", err, f.fleet.efforts)
	}
}

func TestSetEffortNeverQueuesAnAct(t *testing.T) {
	// Arrange: an effort change never puts a row in front of the reader.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)

	// Act.
	if err := f.verbs.SetEffort(context.Background(), "w1", effortHigh); err != nil {
		t.Fatalf("SetEffort: %v", err)
	}

	// Assert.
	if acts := f.queue.acts["w1"]; len(acts) != 0 {
		t.Fatalf("session acts = %+v, want none", acts)
	}
}

func TestSetEffortSurfacesTheFleetsFailure(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)
	f.fleet.effortErr = &ShimRefusal{Verb: "SetSessionEffort", Arm: "vendor_refused", Detail: "no"}

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != "vendor_refused" {
		t.Fatalf("err = %v, want the fleet's refusal", err)
	}
}

func TestAPickIsRecordedBeforeTheShimAnswers(t *testing.T) {
	// Arrange: the fleet notes what stood picked when it was asked.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)
	var standing conversationv1.AgentEffortLevel
	f.fleet.onSetEffort = func() { standing = f.topbarPicked }

	// Act.
	if err := f.verbs.SetEffort(context.Background(), "w1", effortHigh); err != nil {
		t.Fatalf("SetEffort: %v", err)
	}

	// Assert.
	if standing != effortHigh {
		t.Fatalf("picked when the shim was asked = %v, want high already recorded", standing)
	}
}

func TestAFailedSwitchKeepsThePickUnlessTheSessionRefusedIt(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want conversationv1.AgentEffortLevel
		// kept is a switch that found no session: the pick stands for the next
		// start, which is a success.
		kept bool
	}{
		{name: "the session refused the level", err: &ShimRefusal{Verb: "SetSessionEffort", Arm: "vendor_refused"}, want: effortLow},
		{name: "the handover cut the call", err: fmt.Errorf("%w: unavailable: unexpected EOF", shimclient.ErrDetached), want: effortHigh},
		{name: "the caller left", err: context.Canceled, want: effortHigh},
		{name: "the shim was being stood down", err: fmt.Errorf("%w: %w", shimclient.ErrStandDownOrdered, &ShimRefusal{Arm: "vendor_refused"}), want: effortHigh, kept: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.cards.effort = effortlevel.Accepting(effortHigh)
			f.db.selections = map[ids.WorkspaceID]sessionstate.Selections{"w1": {Effort: effortLow}}
			f.fleet.effortErr = tt.err

			// Act.
			err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

			// Assert.
			if (tt.kept && err != nil) || (!tt.kept && !errors.Is(err, tt.err)) || f.topbarPicked != tt.want {
				t.Fatalf("SetEffort = %v, picked %v; want success %v, else its failure, and %v", err, f.topbarPicked, tt.kept, tt.want)
			}
		})
	}
}

func TestSetEffortAsksNothingWhenThePickBeforeCannotBeRead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)
	f.db.selectionsErr = errFake

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	if !errors.Is(err, errFake) || len(f.fleet.efforts) != 0 || f.topbarPicked != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
		t.Fatalf("SetEffort = %v, asks %v, picked %v; want the store's failure alone", err, f.fleet.efforts, f.topbarPicked)
	}
	if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 1 || records[0]["cause"] != errFake.Error() {
		t.Errorf("error records = %v, want one carrying the cause", records)
	}
}

func TestRegistrationReadsTheConfigRootsEffortSettings(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.account.configDir = "/config"
	f.effortSettings = claudesettings.Effort{Path: "/config/settings.json", Default: effortHigh}

	// Act.
	if _, err := f.verbs.Register(context.Background(), f.git.mainWorktree, workspacestate.RegisterFacts{}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Assert.
	if len(f.effortReads) != 1 || f.effortReads[0] != "/config" {
		t.Fatalf("effort reads = %v, want the session's root", f.effortReads)
	}
	if got := f.topbarEffortSettings; len(got) != 1 || got[0].Default != effortHigh {
		t.Fatalf("topbar effort settings = %+v, want the read installed", got)
	}
}

func TestAnUnreadableSettingsFileIsStatedAndTheRootNamesNoLevel(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.account.configDir = "/config"
	f.effortSettings = claudesettings.Effort{Path: "/config/settings.json", Default: effortHigh}
	f.effortErr = errors.New("unexpected end of JSON input")

	// Act.
	if _, err := f.verbs.Register(context.Background(), f.git.mainWorktree, workspacestate.RegisterFacts{}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Assert.
	got := f.topbarEffortSettings
	if len(got) != 1 || got[0].Default != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED || got[0].Path != "/config/settings.json" {
		t.Fatalf("topbar effort settings = %+v, want the path with no level", got)
	}
	if records := recordsAt(f.log, opEffortSettings, "error"); len(records) != 1 || records[0]["cause"] != "unexpected end of JSON input" {
		t.Errorf("error records = %v, want one carrying the cause", records)
	}
}

func TestSelectAccountRereadsTheEffortSettingsOfTheChosenRoot(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	twoRoots(f)
	f.db.sessions["w1"] = sessionstate.Session{Workspace: "w1", HostSessionID: "host-1", ConfigDir: "/config"}

	// Act.
	if _, err := f.verbs.SelectAccount(context.Background(), "w1", "/config-work"); err != nil {
		t.Fatalf("SelectAccount: %v", err)
	}

	// Assert.
	if n := len(f.effortReads); n == 0 || f.effortReads[n-1] != "/config-work" {
		t.Fatalf("effort reads = %v, want the chosen root read last", f.effortReads)
	}
}

func TestAnEffortPickWithNoShimKeepsThePickAndStartsTheShim(t *testing.T) {
	tests := []struct {
		name  string
		found error
	}{
		{name: "a shim with no session", found: &ShimRefusal{Verb: "SetSessionEffort", Arm: ArmShimNoSession}},
		{name: "a shim stood down", found: fmt.Errorf("%w: %w", shimclient.ErrStandDownOrdered, goneShimCause)},
		{name: "a shim that could not be dialed", found: fmt.Errorf("%w: %w", shimclient.ErrShimUnreachable, goneShimCause)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.cards.effort = effortlevel.Accepting(effortHigh)
			f.fleet.effortErr = tt.found

			// Act
			err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

			// Assert
			if err != nil || !slices.Equal(f.topbarStaged, []conversationv1.AgentEffortLevel{effortHigh}) || !slices.Equal(f.queue.settingsRevivals, []ids.WorkspaceID{"w1"}) {
				t.Fatalf("err %v, staged %v, revivals %v: want the pick kept and one settings start", err, f.topbarStaged, f.queue.settingsRevivals)
			}
		})
	}
}

func TestAnEffortPickThatCannotStartTheShimFails(t *testing.T) {
	// Arrange
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.effort = effortlevel.Accepting(effortHigh)
	f.fleet.effortErr = &ShimRefusal{Verb: "SetSessionEffort", Arm: ArmShimNoSession}
	f.queue.reviveErr = errors.New("no revival wired")

	// Act
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert
	if err == nil {
		t.Fatal("SetEffort answered success though the shim could not be started")
	}
}

// goneShimCause is the transport failure a call to a shim that is no more
// carries.
var goneShimCause = errors.New("unavailable: dial unix /sock/9e9ccb0bae024ebd.n21.sock: connect: no such file or directory")

func TestFleetSetEffortOnAShimGoneOrUnreachableIsNoSessionAtInfo(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "a shim this daemon stood down", err: fmt.Errorf("%w: %w", shimclient.ErrStandDownOrdered, goneShimCause)},
		{name: "a shim that died", err: fmt.Errorf("%w: %w", shimclient.ErrShimDied, goneShimCause)},
		{name: "a shim whose socket could not be dialed", err: fmt.Errorf("%w: %w", shimclient.ErrShimUnreachable, goneShimCause)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			f.client.effortErr = tt.err

			// Act.
			err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortLow)

			// Assert.
			if !switchFoundNoSession(err) || !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want the switch read as finding no session, the cause kept", err)
			}
			if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 0 {
				t.Fatalf("error records = %v, want none", records)
			}
			if records := recordsAt(f.log, opSetEffort, "info"); len(records) != 1 || records[0]["cause"] != tt.err.Error() {
				t.Fatalf("info records = %v, want one carrying the cause", records)
			}
		})
	}
}

func TestFleetSetEffortAbandonedByItsCallerIsRecordedAtInfo(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f.client.effortErr = context.Canceled

	// Act.
	err := f.fleet.SetEffort(ctx, f.log.logger, ws.ID, effortLow)

	// Assert.
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the cancellation answered", err)
	}
	if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 0 {
		t.Fatalf("error records = %v, want none for a switch its caller abandoned", records)
	}
}

// awaitSwitch waits for the effort switch's outcome record MESSAGE at LEVEL,
// then joins the fleet's detached work, so every effect of the switch is in.
func awaitSwitch(t *testing.T, f *fleetFixture, level, message string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := f.log.logger.Await(ctx, dlog.RecordQuery{Level: level, Operation: opSetEffort, Message: message}); err != nil {
		t.Fatalf("records = %+v, want %q at %s: %v", f.log.logger.Records(), message, level, err)
	}
	if !f.fleet.DrainStarts(time.Minute) {
		t.Fatal("the effort switch did not leave")
	}
}

func TestSwitchEffortSettlesEachOutcomeOffTheCallersGoroutine(t *testing.T) {
	tests := []struct {
		name       string
		arrange    func(f *fleetFixture)
		level      string
		message    string
		wantErrors int
	}{
		{name: "a switch the shim confirmed states the level", level: "info", message: "the effort switch landed"},
		{name: "a shim the rollout stood down leaves the pick standing", level: "info",
			message: "the effort switch found no session to take it; the pick stands for the session's next start",
			arrange: func(f *fleetFixture) {
				f.client.effortErr = fmt.Errorf("%w: %w", shimclient.ErrStandDownOrdered, goneShimCause)
			}},
		{name: "a switch the handover cut is no failure", level: "info",
			message: "the workspace moved to another daemon with the effort switch still waiting in its shim; the pick is kept",
			arrange: func(f *fleetFixture) {
				f.client.effortErr = fmt.Errorf("%w: %w", shimclient.ErrDetached, goneShimCause)
			}},
		{name: "a refusal from a shim a bounce is standing down leaves the pick standing", level: "info",
			message: "the effort switch found no session to take it; the pick stands for the session's next start",
			arrange: func(f *fleetFixture) {
				f.client.stoodDown = true
				f.client.effortResponse = effortFailure(&shimv1.SetSessionEffortFailure{
					Detail: "Query closed before response received",
					Cause:  &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}},
				})
			}},
		{name: "a level the vendor refused is an error", level: "error", message: "the shim did not switch the effort",
			wantErrors: 1,
			arrange: func(f *fleetFixture) {
				f.client.effortResponse = effortFailure(&shimv1.SetSessionEffortFailure{
					Detail: "the vendor said no",
					Cause:  &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}},
				})
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			if tt.arrange != nil {
				tt.arrange(f)
			}

			// Act.
			f.fleet.SwitchEffort(f.log.logger, ws.ID, effortLow)
			awaitSwitch(t, f, tt.level, tt.message)

			// Assert.
			if records := recordsAt(f.log, opSetEffort, "error"); len(records) != tt.wantErrors {
				t.Errorf("error records = %v, want %d", records, tt.wantErrors)
			}
		})
	}
}

func TestSwitchEffortNeverWaitsOnTheRunningTurn(t *testing.T) {
	// Arrange: the shim holds the switch until the running turn ends.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	turnEnds := make(chan struct{})
	f.client.effortHold = turnEnds

	// Act: SwitchEffort answers with the shim still holding the switch.
	f.fleet.SwitchEffort(f.log.logger, ws.ID, effortLow)

	// Assert: nothing has landed while the turn runs, and the switch lands
	// once it ends.
	if _, landed := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Operation: opSetEffort, Message: "the effort switch landed"}); landed {
		t.Fatal("the switch landed while the shim still held it")
	}
	close(turnEnds)
	awaitSwitch(t, f, "info", "the effort switch landed")
	if len(f.client.efforts) != 1 || f.client.efforts[0].GetEffort() != effortLow {
		t.Fatalf("asks = %v, want one for low", f.client.efforts)
	}
}

func TestFleetSetEffortCutByAHandoverKeepsThePickAndAnswersTheMove(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	f.picked = effortLow
	f.client.effortErr = fmt.Errorf("%w: %w", shimclient.ErrDetached, goneShimCause)

	// Act.
	err := f.fleet.SetEffort(context.Background(), f.log.logger, ws.ID, effortLow)

	// Assert.
	if !errors.Is(err, bounce.ErrMovedAway) || !errors.Is(err, shimclient.ErrDetached) {
		t.Fatalf("err = %v, want the move answered with its cause kept", err)
	}
	if f.picked != effortLow {
		t.Errorf("picked = %v, want the pick kept", f.picked)
	}
	if records := recordsAt(f.log, opSetEffort, "error"); len(records) != 0 {
		t.Errorf("error records = %v, want none", records)
	}
	if records := recordsAt(f.log, opSetEffort, "info"); len(records) != 1 || records[0]["cause"] != f.client.effortErr.Error() {
		t.Errorf("info records = %v, want one carrying the cause", records)
	}
}

// vendorRefusedEffort is the shim's refusal of a switch, with DETAIL.
func vendorRefusedEffort(detail string) *shimv1.SetSessionEffortResponse {
	return effortFailure(&shimv1.SetSessionEffortFailure{
		Detail: detail,
		Cause:  &shimv1.SetSessionEffortFailure_VendorRefused{VendorRefused: &shimv1.SetSessionEffortVendorRefused{}},
	})
}

func TestPickEffortWithNoTurnRunningAnswersTheShimsOutcome(t *testing.T) {
	tests := []struct {
		name       string
		response   *shimv1.SetSessionEffortResponse
		wantLanded bool
		wantArm    string
		wantTaken  int
	}{
		{name: "a level the shim confirmed", wantLanded: true},
		{name: "a switch that did not land", response: effortFailure(&shimv1.SetSessionEffortFailure{
			Cause: &shimv1.SetSessionEffortFailure_NotLanded{NotLanded: &shimv1.SetSessionEffortNotLanded{}},
		}), wantArm: ArmShimEffortNotLanded},
		{name: "a level the vendor refused", response: vendorRefusedEffort("the vendor said no"), wantArm: "vendor_refused", wantTaken: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			f.client.effortResponse = tt.response
			taken := 0

			// Act.
			landed, err := f.fleet.PickEffort(context.Background(), f.log.logger, ws.ID, effortHigh, func() error { taken++; return nil })

			// Assert.
			arm := ""
			var refusal *ShimRefusal
			if errors.As(err, &refusal) {
				arm = refusal.Arm
			}
			if landed != tt.wantLanded || arm != tt.wantArm || (err != nil) != (tt.wantArm != "") {
				t.Fatalf("PickEffort = (%v, %v), want landed %v and the refusal %q", landed, err, tt.wantLanded, tt.wantArm)
			}
			if taken != tt.wantTaken {
				t.Errorf("the pick was taken back %d times, want %d", taken, tt.wantTaken)
			}
		})
	}
}

func TestPickEffortNeverWaitsOutATurn(t *testing.T) {
	tests := []struct {
		name string
		// opensLate opens the turn only once the shim holds the switch.
		opensLate bool
		response  *shimv1.SetSessionEffortResponse
		level     string
		message   string
		wantTaken bool
	}{
		{name: "a turn already running", level: "info", message: "the shim put the level in effect"},
		{name: "a turn that opens while the shim is asked", opensLate: true, level: "info", message: "the shim put the level in effect"},
		{name: "a refusal at the turn's end is an error", response: vendorRefusedEffort("the vendor said no"),
			level: "error", message: "the shim did not switch the effort", wantTaken: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the shim holds the switch until the turn ends.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}
			turnEnds := make(chan struct{})
			f.client.effortHold, f.client.effortAsked = turnEnds, make(chan struct{}, 1)
			f.client.effortResponse = tt.response
			taken := make(chan struct{}, 1)
			f.watcher.turnOpened = make(chan struct{})
			if tt.opensLate {
				go func() {
					<-f.client.effortAsked
					close(f.watcher.turnOpened)
				}()
			} else {
				close(f.watcher.turnOpened)
			}

			// Act: answered with the shim still holding the switch.
			landed, err := f.fleet.PickEffort(context.Background(), f.log.logger, ws.ID, effortHigh, func() error { taken <- struct{}{}; return nil })

			// Assert.
			if landed || err != nil {
				t.Fatalf("PickEffort = (%v, %v), want it answered as not landed yet", landed, err)
			}
			if len(taken) != 0 {
				t.Error("the pick was taken back while the turn runs")
			}
			close(turnEnds)
			awaitSwitch(t, f, tt.level, tt.message)
			if tt.wantTaken {
				<-taken
			}
		})
	}
}

func TestPickEffortItsCallerLeftGoesOnToLand(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	answers := make(chan struct{})
	f.client.effortHold = answers
	ctx, leave := context.WithCancel(context.Background())
	leave()

	// Act.
	landed, err := f.fleet.PickEffort(ctx, f.log.logger, ws.ID, effortHigh, func() error { return nil })

	// Assert.
	if landed || !errors.Is(err, context.Canceled) {
		t.Fatalf("PickEffort = (%v, %v), want the caller's cancellation", landed, err)
	}
	close(answers)
	awaitSwitch(t, f, "info", "the shim put the level in effect")
}

func TestSetEffortRecordsALandingOnlyOnceTheSwitchLanded(t *testing.T) {
	tests := []struct {
		name     string
		deferred bool
		want     int
	}{
		{name: "a switch that landed", want: 1},
		{name: "a switch a running turn defers", deferred: true, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.cards.effort = effortlevel.Accepting(effortHigh)
			f.fleet.effortDeferred = tt.deferred

			// Act.
			err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

			// Assert.
			if err != nil {
				t.Fatalf("SetEffort: %v", err)
			}
			if got := len(recordsAt(f.log, opSetEffort, "info")); got != tt.want {
				t.Fatalf("landed records = %d, want %d", got, tt.want)
			}
		})
	}
}

func TestARefusedPickThatCannotBeTakenBackAnswersBothFailures(t *testing.T) {
	// Arrange.
	refusal := &ShimRefusal{Verb: "SetSessionEffort", Arm: "vendor_refused"}
	storeDown := errors.New("the store is down")

	// Act.
	err := takeBackRefused(refusal, func() error { return storeDown })

	// Assert.
	if !errors.Is(err, refusal) || !errors.Is(err, storeDown) {
		t.Fatalf("err = %v, want the refusal and the store's failure", err)
	}
}

// effortCatalogOf is a recorded catalog whose one model NAME accepts LEVELS.
func effortCatalogOf(name string, levels ...conversationv1.AgentEffortLevel) *conversationv1.ModelCatalog {
	catalog := catalogOf(name)
	catalog.Options[0].Capabilities = &conversationv1.ModelCapabilities{
		EffortSupport: &conversationv1.ModelCapabilities_EffortSupported{EffortSupported: &conversationv1.ModelEffortSupported{Levels: levels}},
	}
	return catalog
}

func TestSetEffortWithNoSessionIsCheckedAgainstTheLoginsCatalog(t *testing.T) {
	tests := []struct {
		name    string
		session sessionstate.Session
		// loginDefault is the login's chosen default model.
		loginDefault string
		catalog      *conversationv1.ModelCatalog
		wantArm      string
		// wantModel is the model a capabilities_unknown refusal names.
		wantModel any
	}{
		{name: "the recorded model accepts it", session: sessionstate.Session{Model: "opus"}, catalog: effortCatalogOf("opus", effortLow, effortHigh)},
		{name: "the login's default accepts it", loginDefault: "opus", catalog: effortCatalogOf("opus", effortHigh)},
		{name: "the recorded model does not accept it", session: sessionstate.Session{Model: "opus"}, catalog: effortCatalogOf("opus", effortLow), wantArm: ArmEffortNotSupported},
		{name: "the recorded model takes no level", session: sessionstate.Session{Model: "opus"}, catalog: effortCatalogOf("opus"), wantArm: ArmEffortNotSupported},
		{name: "the login served no catalog", session: sessionstate.Session{Model: "opus"}, wantArm: ArmEffortCapabilitiesUnknown, wantModel: "opus"},
		{name: "the catalog states nothing of the model's effort", session: sessionstate.Session{Model: "opus"}, catalog: catalogOf("opus"), wantArm: ArmEffortCapabilitiesUnknown, wantModel: "opus"},
		{name: "a session that recorded no model is not read as the login's default", session: sessionstate.Session{VendorSessionID: "vendor-1"},
			loginDefault: "opus", catalog: effortCatalogOf("opus", effortHigh), wantArm: ArmEffortCapabilitiesUnknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the topbar knows nothing of the model, and no shim runs.
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.fleet.effortErr = &ShimRefusal{Verb: "SetSessionEffort", Arm: ArmShimNoSession}
			tt.session.Workspace, tt.session.ConfigDir = "w1", "/config"
			f.db.sessions["w1"] = tt.session
			if tt.loginDefault != "" {
				f.db.defaultModels = map[string]string{"/config": tt.loginDefault}
			}
			if tt.catalog != nil {
				f.db.modelCatalogs = map[string]*conversationv1.ModelCatalog{"/config": tt.catalog}
			}

			// Act.
			err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

			// Assert.
			if tt.wantArm == "" {
				if err != nil || f.topbarPicked != effortHigh || len(f.queue.settingsRevivals) != 1 {
					t.Fatalf("err %v, picked %v, revivals %v: want the level staged and one start", err, f.topbarPicked, f.queue.settingsRevivals)
				}
				return
			}
			refusal := asRefusal(t, err, tt.wantArm)
			if refusal.Fields["model"] != tt.wantModel {
				t.Errorf("refused model = %v, want %v", refusal.Fields["model"], tt.wantModel)
			}
			if len(f.fleet.efforts) != 0 || len(f.queue.settingsRevivals) != 0 || f.topbarPicked != conversationv1.AgentEffortLevel_AGENT_EFFORT_LEVEL_UNSPECIFIED {
				t.Errorf("fleet asks %v, revivals %v, picked %v: want a refusal to change nothing", f.fleet.efforts, f.queue.settingsRevivals, f.topbarPicked)
			}
			if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Message: refusal.Error()}); !ok {
				t.Errorf("records = %+v, want the refusal at INFO", f.log.logger.Records())
			}
		})
	}
}

func TestSetEffortRefusesAtAStandingColdGate(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.cards.coldGate = &ServedColdGate{VendorSessionID: "vendor-1"}

	// Act.
	err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

	// Assert.
	asRefusal(t, err, ArmEffortColdGate)
	if len(f.fleet.efforts) != 0 || len(f.queue.settingsRevivals) != 0 {
		t.Errorf("fleet asks %v, revivals %v; want none", f.fleet.efforts, f.queue.settingsRevivals)
	}
}

func TestSetEffortSurfacesAFailedReadOfWhatTheModelAccepts(t *testing.T) {
	tests := []struct {
		name    string
		arrange func(f *fixture)
		message string
	}{
		{name: "the session record", arrange: func(f *fixture) { f.db.sessionErr = errors.New("db gone") },
			message: "the workspace's model could not be read to check the effort"},
		{name: "the login's default model", arrange: func(f *fixture) { f.db.defaultModelErr = errors.New("db gone") },
			message: "the workspace's model could not be read to check the effort"},
		{name: "the pending fork", arrange: func(f *fixture) { f.db.pendingForkErr = errors.New("db gone") },
			message: "the workspace's model could not be read to check the effort"},
		{name: "the login's catalog", arrange: func(f *fixture) { f.db.modelCatalogErr = errors.New("db gone") },
			message: "the login's model catalog could not be read to check the effort"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			tt.arrange(f)

			// Act.
			err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

			// Assert.
			if _, refused := AsRefusal(err); err == nil || refused {
				t.Fatalf("SetEffort = %v, want a hard failure", err)
			}
			record, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opSetEffort, Message: tt.message})
			if !ok || record.Context["effort"] != effortHigh.String() {
				t.Errorf("record = %+v, want %q naming the level", record, tt.message)
			}
			if len(f.fleet.efforts) != 0 || len(f.queue.settingsRevivals) != 0 {
				t.Errorf("fleet asks %v, revivals %v; want none", f.fleet.efforts, f.queue.settingsRevivals)
			}
		})
	}
}

func TestAPickIsStagedUnlessALiveSessionHoldsItsShim(t *testing.T) {
	tests := []struct {
		name       string
		live, held bool
		wantStaged bool
	}{
		{name: "a live session keeps its own level until the switch lands", live: true, held: true},
		{name: "a session whose shim is gone", live: true, wantStaged: true},
		{name: "a shim with no session", held: true, wantStaged: true},
		{name: "no shim", wantStaged: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.cards.effort = effortlevel.Accepting(effortHigh)
			f.fleet.live, f.fleet.gone = map[ids.WorkspaceID]bool{"w1": tt.live}, map[ids.WorkspaceID]bool{"w1": !tt.held}
			f.fleet.held = map[ids.WorkspaceID]bool{"w1": tt.held}

			// Act.
			err := f.verbs.SetEffort(context.Background(), "w1", effortHigh)

			// Assert.
			if err != nil || f.topbarPicked != effortHigh || (len(f.topbarStaged) == 1) != tt.wantStaged {
				t.Fatalf("SetEffort = %v, picked %v, staged %v; want high picked, staged %v", err, f.topbarPicked, f.topbarStaged, tt.wantStaged)
			}
		})
	}
}
