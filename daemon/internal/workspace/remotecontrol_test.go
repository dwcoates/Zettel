package workspace

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/shimclient"
)

// remoteControlFailure is a shim refusal carrying CAUSE.
func remoteControlFailure(failure *shimv1.SetSessionRemoteControlFailure) *shimv1.SetSessionRemoteControlResponse {
	return &shimv1.SetSessionRemoteControlResponse{Result: &shimv1.SetSessionRemoteControlResponse_Failure{Failure: failure}}
}

// vendorRefusedRemoteControl is the vendor's refusal of the bridge.
func vendorRefusedRemoteControl() *shimv1.SetSessionRemoteControlResponse {
	return remoteControlFailure(&shimv1.SetSessionRemoteControlFailure{
		Cause:  &shimv1.SetSessionRemoteControlFailure_VendorRefused{VendorRefused: &shimv1.SetSessionRemoteControlVendorRefused{}},
		Detail: "remote control is disabled by policy",
	})
}

// startedFleet is the fleet fixture with workspace w1's session up.
func startedFleet(t *testing.T) (*fleetFixture, workspacestate.Workspace) {
	t.Helper()
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
		t.Fatalf("Start: %v", err)
	}
	return f, ws
}

func TestRemoteControlArmNamesEachShimRefusal(t *testing.T) {
	tests := []struct {
		name    string
		failure *shimv1.SetSessionRemoteControlFailure
		want    string
	}{
		{"no_session", &shimv1.SetSessionRemoteControlFailure{Cause: &shimv1.SetSessionRemoteControlFailure_NoSession{NoSession: &shimv1.SetSessionRemoteControlNoSession{}}}, ArmShimNoSession},
		{"vendor_refused", &shimv1.SetSessionRemoteControlFailure{Cause: &shimv1.SetSessionRemoteControlFailure_VendorRefused{VendorRefused: &shimv1.SetSessionRemoteControlVendorRefused{}}}, ArmShimVendorRefused},
		{"unset", &shimv1.SetSessionRemoteControlFailure{}, ArmShimUnspecified},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the table. Act.
			got := remoteControlArm(tt.failure)

			// Assert.
			if got != tt.want {
				t.Errorf("remoteControlArm = %q, want %q", got, tt.want)
			}
		})
	}
}

// ---- Fleet.SetRemoteControl: a change ----

func TestFleetSetRemoteControlRecordsTheModeWithNoShim(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")

	// Act.
	on, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	var refusal *ShimRefusal
	if !on || !errors.As(err, &refusal) || refusal.Arm != ArmShimNoSession {
		t.Fatalf("SetRemoteControl = (%v, %v), want on and the no_session refusal", on, err)
	}
	if got := f.db.remoteOf(ws.ID); !got.On || !got.Recorded {
		t.Fatalf("recorded = %+v, want on", got)
	}
}

func TestFleetSetRemoteControlStatesTheModeToTheTopbar(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")

	// Act.
	_, _ = f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlToggle)

	// Assert.
	if len(f.topbarRemote) != 1 || !f.topbarRemote[0] {
		t.Fatalf("topbar modes = %v, want the toggled on", f.topbarRemote)
	}
}

func TestFleetSetRemoteControlTurnsTheLiveShimsBridgeOn(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)

	// Act.
	on, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	if err != nil || !on {
		t.Fatalf("SetRemoteControl = (%v, %v), want on", on, err)
	}
	if n := len(f.client.remoteControls); n != 1 {
		t.Fatalf("SetSessionRemoteControl asks = %v, want one", f.client.remoteControls)
	}
	if req := f.client.remoteControls[0]; !req.GetEnabled() || req.GetName() != ws.Name || req.ReattachBridgeSessionId != nil {
		t.Fatalf("ask = %v, want on under the workspace's name, re-binding nothing", req)
	}
}

func TestFleetSetRemoteControlKeepsTheBridgeSession(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)

	// Act.
	_, _ = f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	if got := f.db.remoteOf(ws.ID).BridgeSessionID; got != "bridge-new" {
		t.Fatalf("kept bridge = %q, want the shim's bridge-new", got)
	}
}

func TestFleetSetRemoteControlReBindsTheKeptBridgeSession(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.setRemote(ws.ID, sessionstate.RemoteControl{BridgeSessionID: "bridge-kept"})

	// Act.
	_, _ = f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	if got := f.client.remoteControls[0].GetReattachBridgeSessionId(); got != "bridge-kept" {
		t.Fatalf("re-bind = %q, want the kept bridge", got)
	}
}

func TestFleetSetRemoteControlTurnsTheLiveShimsBridgeOff(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.setRemote(ws.ID, sessionstate.RemoteControl{BridgeSessionID: "bridge-kept"})

	// Act.
	on, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOff)

	// Assert.
	if err != nil || on {
		t.Fatalf("SetRemoteControl = (%v, %v), want off", on, err)
	}
	if req := f.client.remoteControls[0]; req.GetEnabled() || req.GetName() != "" || req.ReattachBridgeSessionId != nil {
		t.Fatalf("ask = %v, want a bare off", req)
	}
	if got := f.db.remoteOf(ws.ID).BridgeSessionID; got != "bridge-kept" {
		t.Fatalf("kept bridge = %q, want it kept for a later on", got)
	}
}

func TestFleetSetRemoteControlCarriesTheVendorsRefusal(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.client.remoteControlResponse = vendorRefusedRemoteControl()

	// Act.
	on, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	var refusal *ShimRefusal
	if !on || !errors.As(err, &refusal) || refusal.Arm != ArmShimVendorRefused || refusal.Detail != "remote control is disabled by policy" {
		t.Fatalf("SetRemoteControl = (%v, %v), want on and the vendor's refusal with its detail", on, err)
	}
}

func TestFleetSetRemoteControlKeepsTheModeTheVendorRefused(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.client.remoteControlResponse = vendorRefusedRemoteControl()

	// Act.
	_, _ = f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	if got := f.db.remoteOf(ws.ID); !got.On || !got.Recorded {
		t.Fatalf("recorded = %+v, want on recorded as asked", got)
	}
}

func TestFleetSetRemoteControlStatesTheVendorsRefusalLoudly(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.client.remoteControlResponse = vendorRefusedRemoteControl()

	// Act.
	_, _ = f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	if records := recordsAt(f.log, opRemoteControl, "error"); len(records) != 1 {
		t.Errorf("error records = %v, want one", records)
	}
}

func TestFleetSetRemoteControlLeavesAShimWithNoSessionToItsStart(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.client.remoteControlResponse = remoteControlFailure(&shimv1.SetSessionRemoteControlFailure{
		Cause: &shimv1.SetSessionRemoteControlFailure_NoSession{NoSession: &shimv1.SetSessionRemoteControlNoSession{}},
	})

	// Act.
	_, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != ArmShimNoSession {
		t.Fatalf("SetRemoteControl = %v; want no_session", err)
	}
}

func TestFleetSetRemoteControlSendsNothingWhenTheModeCannotBeRecorded(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.remoteSetErr = errors.New("disk full")

	// Act.
	_, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	if err == nil || len(f.client.remoteControls) != 0 || len(f.topbarRemote) != 0 {
		t.Fatalf("SetRemoteControl = %v, asks %v, topbar %v; want the failure and nothing sent or drawn", err, f.client.remoteControls, f.topbarRemote)
	}
}

// ---- applyRemoteControl: the shim's answer ----

func TestApplyRemoteControlRefusesABrokenSuccess(t *testing.T) {
	tests := []struct {
		name     string
		response *shimv1.SetSessionRemoteControlResponse
		want     string
	}{
		{"neither arm", &shimv1.SetSessionRemoteControlResponse{}, "neither a success nor a failure"},
		{"the bridge left off", &shimv1.SetSessionRemoteControlResponse{Result: &shimv1.SetSessionRemoteControlResponse_Success{
			Success: &shimv1.SetSessionRemoteControlSuccess{Enabled: false},
		}}, "asked on"},
		{"no bridge session", &shimv1.SetSessionRemoteControlResponse{Result: &shimv1.SetSessionRemoteControlResponse_Success{
			Success: &shimv1.SetSessionRemoteControlSuccess{Enabled: true},
		}}, "no bridge session"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f, ws := startedFleet(t)
			f.client.remoteControlResponse = tt.response

			// Act.
			err := f.fleet.applyRemoteControl(context.Background(), f.log.logger, ws.ID, f.client, true)

			// Assert.
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q named", err, tt.want)
			}
		})
	}
}

func TestApplyRemoteControlSurfacesATransportFailure(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.client.remoteControlErr = errors.New("socket closed")

	// Act.
	err := f.fleet.applyRemoteControl(context.Background(), f.log.logger, ws.ID, f.client, true)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "socket closed") {
		t.Fatalf("err = %v, want the transport failure", err)
	}
}

func TestApplyRemoteControlOutlivesItsCallersCancel(t *testing.T) {
	// Arrange: a bring-up under an rpc whose context already ended.
	f, ws := startedFleet(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var seen error
	f.client.remoteControlErr = nil
	probe := &cancelProbe{fakeClient: f.client, seen: &seen}

	// Act.
	err := f.fleet.applyRemoteControl(ctx, f.log.logger, ws.ID, probe, true)

	// Assert.
	if err != nil || seen != nil {
		t.Fatalf("applyRemoteControl = %v, the shim call saw %v; want it bounded but not cut by the caller", err, seen)
	}
}

// cancelProbe records the context error SetSessionRemoteControl was called
// under.
type cancelProbe struct {
	*fakeClient
	seen *error
}

func (p *cancelProbe) SetSessionRemoteControl(ctx context.Context, req *shimv1.SetSessionRemoteControlRequest) (*shimv1.SetSessionRemoteControlResponse, error) {
	*p.seen = ctx.Err()
	return p.fakeClient.SetSessionRemoteControl(ctx, req)
}

func TestABridgeSessionThatCannotBeKeptIsNoFailedBridge(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.bridgeErr = errors.New("disk full")

	// Act.
	err := f.fleet.applyRemoteControl(context.Background(), f.log.logger, ws.ID, f.client, true)

	// Assert.
	if err != nil {
		t.Fatalf("err = %v, want the bridge on whatever the record did", err)
	}
	if records := recordsAt(f.log, opRemoteControl, "error"); len(records) != 1 || records[0]["cause"] != "disk full" {
		t.Errorf("error records = %v, want one carrying the cause", records)
	}
}

// ---- startingRemoteControl: every start states the mode ----

// lastStartedRemote answers the remote control the last StartSession stated.
func lastStartedRemote(t *testing.T, f *fleetFixture) *shimv1.StartSessionRemoteControl {
	t.Helper()
	if len(f.client.requests) == 0 {
		t.Fatal("no StartSession was asked")
	}
	return f.client.requests[len(f.client.requests)-1].GetRemoteControl()
}

func TestAStartStatesRemoteControlAsTheModeStands(t *testing.T) {
	tests := []struct {
		name         string
		mode         sessionstate.RemoteControl
		want         bool
		wantReattach string
	}{
		{"off states nothing", sessionstate.RemoteControl{}, false, ""},
		{"off with a kept bridge states nothing", sessionstate.RemoteControl{BridgeSessionID: "bridge-kept", Recorded: true}, false, ""},
		{"on with no bridge yet", sessionstate.RemoteControl{On: true}, true, ""},
		{"on re-binds the kept bridge", sessionstate.RemoteControl{On: true, BridgeSessionID: "bridge-kept"}, true, "bridge-kept"},
		{"a lifted queue bypass holder", lifted, true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			f.db.setRemote(ws.ID, tt.mode)

			// Act.
			if err := f.fleet.Start(context.Background(), ws.ID); err != nil {
				t.Fatalf("Start: %v", err)
			}

			// Assert: the start carries it, and nothing is owed after.
			stated := lastStartedRemote(t, f)
			if read := f.client.requests[len(f.client.requests)-1].GetRemoteControlReadAtMs(); read != f.clock.Now().UnixMilli() {
				t.Errorf("remote_control_read_at_ms = %d, want the fleet's clock %d", read, f.clock.Now().UnixMilli())
			}
			if (stated != nil) != tt.want || stated.GetReattachBridgeSessionId() != tt.wantReattach {
				t.Fatalf("StartSession.remote_control = %v, want set %v re-binding %q", stated, tt.want, tt.wantReattach)
			}
			if len(f.client.remoteControls) != 0 {
				t.Fatalf("SetSessionRemoteControl asks = %v, want none after the start", f.client.remoteControls)
			}
		})
	}
}

// A START CUT BY A HANDOVER (2026-12-24 03:47:27Z, perf-switching) gets no
// answer, and the daemon that adopts the shim sends it nothing.
func TestAStartCutByAHandoverStillTellsTheShimRemoteControl(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.setRemote(ws.ID, sessionstate.RemoteControl{On: true})
	f.client.startErr = fmt.Errorf("%w: unavailable: unexpected EOF", shimclient.ErrDetached)

	// Act.
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert.
	if !errors.Is(err, shimclient.ErrDetached) {
		t.Fatalf("Start = %v, want the handover's cut", err)
	}
	if lastStartedRemote(t, f) == nil {
		t.Fatal("the shim was never told the workspace is in remote control")
	}
}

func TestARelaunchStatesRemoteControlInItsStart(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.sessions[ws.ID] = sessionstate.Session{Workspace: ws.ID, VendorSessionID: "vendor-1"}
	f.db.setRemote(ws.ID, sessionstate.RemoteControl{On: true, BridgeSessionID: "bridge-kept"})

	// Act.
	if _, err := f.fleet.Resume(context.Background(), ws.ID, f.client); err != nil {
		t.Fatalf("Resume: %v", err)
	}

	// Assert.
	if got := lastStartedRemote(t, f).GetReattachBridgeSessionId(); got != "bridge-kept" {
		t.Fatalf("relaunch StartSession re-binds %q, want bridge-kept", got)
	}
}

func TestAColdGatesAnswerStatesRemoteControlInItsStart(t *testing.T) {
	// Arrange: the mode turned on while the workspace stood at its gate.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	parkedGate(t, f, ws)
	f.db.setRemote(ws.ID, sessionstate.RemoteControl{On: true})

	// Act.
	if err := f.fleet.ResumeCold(context.Background(), ws.ID,
		ColdResume{VendorSessionID: "vendor-1", Remediation: payRemediation()}); err != nil {
		t.Fatalf("ResumeCold: %v", err)
	}

	// Assert.
	if lastStartedRemote(t, f) == nil {
		t.Fatal("the gate answer's StartSession states no remote control")
	}
}

func TestAnUnreadableModeAtAStartIsLoudAndStatesNoBridge(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.remoteErr = errors.New("database is locked")

	// Act.
	stated, readAt := f.fleet.startingRemoteControl(context.Background(), f.log.logger, ws.ID)

	// Assert: no read time either, so an ask the shim holds stands.
	if stated != nil || readAt != 0 {
		t.Fatalf("remote control = %v read at %d, want none and unread", stated, readAt)
	}
	if records := recordsAt(f.log, opRemoteControl, "error"); len(records) != 1 || records[0]["cause"] != "database is locked" {
		t.Errorf("error records = %v, want one carrying the cause", records)
	}
}

// ---- BridgeKeeper: the bridge a shim announces ----

func TestBridgeKeeperKeepsTheAnnouncedBridge(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")

	// Act.
	BridgeKeeper{DB: f.db, Log: f.log}.OnRemoteControlBridged(ws.ID, "bridge-announced")

	// Assert.
	standing, err := f.db.RemoteControl(context.Background(), ws.ID)
	if err != nil || standing.BridgeSessionID != "bridge-announced" {
		t.Fatalf("standing = (%+v, %v), want the announced bridge kept", standing, err)
	}
}

func TestBridgeKeeperLogsABridgeItCannotKeep(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.bridgeErr = errors.New("disk full")

	// Act.
	BridgeKeeper{DB: f.db, Log: f.log}.OnRemoteControlBridged(ws.ID, "bridge-announced")

	// Assert.
	if records := recordsAt(f.log, opRemoteControl, "error"); len(records) != 1 || records[0]["cause"] != "disk full" {
		t.Errorf("error records = %v, want one carrying the cause", records)
	}
}

func TestAChangeWhoseShimDiedUnderItIsLeftToTheNextBringUp(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.client.remoteControlErr = fmt.Errorf("%w: unavailable", shimclient.ErrShimDied)

	// Act.
	_, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != ArmShimNoSession {
		t.Fatalf("SetRemoteControl = %v; want no_session", err)
	}
}

func TestAnUnreadableModeAtABringUpRefusesTheStart(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.remoteErr = errors.New("database is locked")

	// Act.
	err := f.fleet.Start(context.Background(), ws.ID)

	// Assert: the lifecycle the start runs under is undecided, so nothing
	// starts (the registry records the failure at ERROR as its owner).
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("Start = %v, want the unreadable mode refused with its cause", err)
	}
	if len(f.client.requests) != 0 {
		t.Fatalf("starts = %d, want none while the lifecycle is undecided", len(f.client.requests))
	}
}

// ---- verbs.UpdateRemoteControlMode ----

func TestUpdateRemoteControlModeAsksTheFleetForTheChange(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.fleet.remoteOn = true

	// Act.
	on, err := f.verbs.UpdateRemoteControlMode(context.Background(), "w1", sessionstate.RemoteControlToggle)

	// Assert.
	if err != nil || !on || len(f.fleet.remoteChanges) != 1 || f.fleet.remoteChanges[0] != sessionstate.RemoteControlToggle {
		t.Fatalf("UpdateRemoteControlMode = (%v, %v), fleet asks %v; want on from one toggle", on, err, f.fleet.remoteChanges)
	}
}

func TestUpdateRemoteControlModeTellsTheCacheKeeper(t *testing.T) {
	tests := []struct {
		name      string
		remoteErr error
	}{
		{name: "a mode the live shim took"},
		{name: "a mode recorded with no shim", remoteErr: &ShimRefusal{Verb: "SetSessionRemoteControl", Arm: ArmShimNoSession}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", t.TempDir())
			f.fleet.remoteErr = tt.remoteErr

			// Act.
			_, err := f.verbs.UpdateRemoteControlMode(context.Background(), "w1", sessionstate.RemoteControlOff)

			// Assert.
			if err != nil || len(f.remoteEdges) != 1 || f.remoteEdges[0] != "w1" {
				t.Fatalf("err %v, remote-control edges %v; want one for w1", err, f.remoteEdges)
			}
		})
	}
}

func TestUpdateRemoteControlModeStartsAShimForAnOnWithNone(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.fleet.remoteOn = true
	f.fleet.remoteErr = &ShimRefusal{Verb: "SetSessionRemoteControl", Arm: ArmShimNoSession}

	// Act.
	on, err := f.verbs.UpdateRemoteControlMode(context.Background(), "w1", sessionstate.RemoteControlOn)

	// Assert.
	if err != nil || !on || len(f.queue.settingsRevivals) != 1 {
		t.Fatalf("UpdateRemoteControlMode = (%v, %v), revivals %v; want on and one shim started", on, err, f.queue.settingsRevivals)
	}
}

func TestUpdateRemoteControlModeRecordsAnOffWithNoShimAlone(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.fleet.remoteErr = &ShimRefusal{Verb: "SetSessionRemoteControl", Arm: ArmShimNoSession}

	// Act.
	on, err := f.verbs.UpdateRemoteControlMode(context.Background(), "w1", sessionstate.RemoteControlOff)

	// Assert.
	if err != nil || on || len(f.queue.settingsRevivals) != 0 {
		t.Fatalf("UpdateRemoteControlMode = (%v, %v), revivals %v; want off and no shim started", on, err, f.queue.settingsRevivals)
	}
}

func TestUpdateRemoteControlModeSurfacesAFailedStart(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.fleet.remoteOn = true
	f.fleet.remoteErr = &ShimRefusal{Verb: "SetSessionRemoteControl", Arm: ArmShimNoSession}
	f.queue.reviveErr = errors.New("no revival wired")

	// Act.
	_, err := f.verbs.UpdateRemoteControlMode(context.Background(), "w1", sessionstate.RemoteControlOn)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "no revival wired") {
		t.Fatalf("err = %v, want the failed start", err)
	}
}

func TestUpdateRemoteControlModeSurfacesTheVendorsRefusal(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", t.TempDir())
	f.fleet.remoteOn = true
	f.fleet.remoteErr = &ShimRefusal{Verb: "SetSessionRemoteControl", Arm: ArmShimVendorRefused, Detail: "no"}

	// Act.
	on, err := f.verbs.UpdateRemoteControlMode(context.Background(), "w1", sessionstate.RemoteControlOn)

	// Assert.
	var refusal *ShimRefusal
	if !on || !errors.As(err, &refusal) || refusal.Arm != ArmShimVendorRefused || len(f.queue.settingsRevivals) != 0 {
		t.Fatalf("UpdateRemoteControlMode = (%v, %v), revivals %v; want the vendor's refusal and no shim started", on, err, f.queue.settingsRevivals)
	}
}

func TestUpdateRemoteControlModeRefusesAnUnknownWorkspace(t *testing.T) {
	// Arrange.
	f := newFixture(t)

	// Act.
	_, err := f.verbs.UpdateRemoteControlMode(context.Background(), "nope", sessionstate.RemoteControlOn)

	// Assert.
	asRefusal(t, err, ArmUnknownWorkspace)
	if len(f.fleet.remoteChanges) != 0 {
		t.Fatalf("fleet asks = %v, want none", f.fleet.remoteChanges)
	}
}

// ---- registration ----

func TestRegistrationStatesTheRemoteControlModeOnTheNaming(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.db.remoteUnscripted = sessionstate.RemoteControl{On: true}

	// Act.
	if _, err := f.verbs.Register(context.Background(), f.git.mainWorktree, workspacestate.RegisterFacts{}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Assert.
	if n := len(f.topbarNamings); n == 0 || !f.topbarNamings[n-1].RemoteControl {
		t.Fatalf("namings = %+v, want the last carrying remote control on", f.topbarNamings)
	}
}

func TestRegistrationFailsOnAnUnreadableRemoteControlMode(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.db.remoteErr = errors.New("database is locked")

	// Act.
	_, err := f.verbs.Register(context.Background(), f.git.mainWorktree, workspacestate.RegisterFacts{})

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("Register = %v, want the read's failure", err)
	}
}

// ---- remoteControlRequest: the one builder of a bridge request ----

func TestRemoteControlRequest(t *testing.T) {
	kept := "bridge-kept"
	tests := []struct {
		name     string
		standing sessionstate.RemoteControl
		on       bool
		want     *shimv1.SetSessionRemoteControlRequest
	}{
		{"an on names the workspace and re-binds the kept bridge", sessionstate.RemoteControl{On: true, BridgeSessionID: kept}, true,
			&shimv1.SetSessionRemoteControlRequest{Enabled: true, Name: "name-w1", ReattachBridgeSessionId: &kept}},
		{"an on with no kept bridge re-binds none", sessionstate.RemoteControl{On: true}, true,
			&shimv1.SetSessionRemoteControlRequest{Enabled: true, Name: "name-w1"}},
		{"an off names nothing", sessionstate.RemoteControl{BridgeSessionID: kept}, false,
			&shimv1.SetSessionRemoteControlRequest{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f := newFleetFixture(t)
			ws := f.workspace("w1")
			f.db.setRemote(ws.ID, tt.standing)

			// Act.
			got, err := f.fleet.remoteControlRequest(context.Background(), ws.ID, tt.on)

			// Assert.
			if err != nil || !proto.Equal(got, tt.want) {
				t.Fatalf("remoteControlRequest = %v, %v; want %v", got, err, tt.want)
			}
		})
	}
}

func TestRemoteControlRequestRefusesAnUnreadableStanding(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.remoteErr = errFake

	// Act.
	_, err := f.fleet.remoteControlRequest(context.Background(), ws.ID, true)

	// Assert.
	if !errors.Is(err, errFake) {
		t.Fatalf("err = %v, want the store's failure", err)
	}
}

// TestALiveBridgeIsAskedTheBuiltRequest asserts a live session's bridge is
// asked exactly the builder's request.
func TestALiveBridgeIsAskedTheBuiltRequest(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.setRemote(ws.ID, sessionstate.RemoteControl{On: true, BridgeSessionID: "bridge-kept"})
	want, err := f.fleet.remoteControlRequest(context.Background(), ws.ID, true)
	if err != nil {
		t.Fatalf("remoteControlRequest: %v", err)
	}

	// Act.
	if _, err := f.fleet.SetRemoteControl(context.Background(), f.log.logger, ws.ID, sessionstate.RemoteControlOn); err != nil {
		t.Fatalf("SetRemoteControl: %v", err)
	}

	// Assert.
	if n := len(f.client.remoteControls); n == 0 || !proto.Equal(f.client.remoteControls[n-1], want) {
		t.Fatalf("SetSessionRemoteControl asks = %v, want the last to be %v", f.client.remoteControls, want)
	}
}

// ---- Fleet.RestateRemoteControl: a queue bypass transition ----

// lifted is the standing the store reads for a holder whose take lifted
// remote control.
var lifted = sessionstate.RemoteControl{On: true, LiftedByQueueBypass: true}

func TestFleetRestateRemoteControlPutsEachTransitionsModeInForce(t *testing.T) {
	tests := []struct {
		name       string
		transition string
		standing   sessionstate.RemoteControl
		wantOn     bool
	}{
		{name: "entering with remote control off turns the bridge on", transition: queueBypassEntered, standing: lifted, wantOn: true},
		{name: "entering with remote control already on keeps the bridge on", transition: queueBypassEntered, standing: sessionstate.RemoteControl{On: true, Recorded: true}, wantOn: true},
		{name: "leaving a lift turns the bridge off", transition: queueBypassLeft, standing: sessionstate.RemoteControl{}},
		{name: "leaving with remote control on before keeps the bridge on", transition: queueBypassLeft, standing: sessionstate.RemoteControl{On: true, Recorded: true}, wantOn: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			f, ws := startedFleet(t)
			f.db.setRemote(ws.ID, tt.standing)

			// Act.
			err := f.fleet.RestateRemoteControl(context.Background(), f.log.logger, ws.ID, tt.transition)

			// Assert.
			if err != nil {
				t.Fatalf("RestateRemoteControl: %v", err)
			}
			if len(f.client.remoteControls) != 1 || f.client.remoteControls[0].GetEnabled() != tt.wantOn {
				t.Fatalf("SetSessionRemoteControl asks = %v, want one %s", f.client.remoteControls, onOff(tt.wantOn))
			}
			if len(f.topbarRemote) != 1 || f.topbarRemote[0] != tt.wantOn {
				t.Fatalf("topbar modes = %v, want %s", f.topbarRemote, onOff(tt.wantOn))
			}
		})
	}
}

func TestFleetRestateRemoteControlWithNoShimStatesTheModeAlone(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	f.db.setRemote(ws.ID, lifted)

	// Act.
	err := f.fleet.RestateRemoteControl(context.Background(), f.log.logger, ws.ID, queueBypassEntered)

	// Assert.
	if err != nil || len(f.topbarRemote) != 1 || !f.topbarRemote[0] {
		t.Fatalf("RestateRemoteControl = %v, topbar %v; want on stated", err, f.topbarRemote)
	}
}

func TestFleetRestateRemoteControlSurfacesAnUnreadableMode(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.remoteErr = errors.New("database is locked")

	// Act.
	err := f.fleet.RestateRemoteControl(context.Background(), f.log.logger, ws.ID, queueBypassEntered)

	// Assert.
	if err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("RestateRemoteControl = %v, want the read's failure", err)
	}
	if len(f.client.remoteControls) != 0 || len(f.topbarRemote) != 0 {
		t.Fatalf("asks %v, topbar %v; want nothing sent or drawn", f.client.remoteControls, f.topbarRemote)
	}
	requireTransitionRecord(t, f, "could not read the remote-control mode a queue bypass transition left", queueBypassEntered, "database is locked")
}

func TestFleetRestateRemoteControlSurfacesTheVendorsRefusal(t *testing.T) {
	// Arrange.
	f, ws := startedFleet(t)
	f.db.setRemote(ws.ID, lifted)
	f.client.remoteControlResponse = vendorRefusedRemoteControl()

	// Act.
	err := f.fleet.RestateRemoteControl(context.Background(), f.log.logger, ws.ID, queueBypassEntered)

	// Assert.
	var refusal *ShimRefusal
	if !errors.As(err, &refusal) || refusal.Arm != ArmShimVendorRefused {
		t.Fatalf("RestateRemoteControl = %v, want the vendor's refusal", err)
	}
	requireTransitionRecord(t, f, "the shim did not put the remote-control mode in force", queueBypassEntered, "disabled by policy")
}

// requireTransitionRecord fails unless one ERROR record under opRemoteControl
// carries MESSAGE, the TRANSITION and a cause containing CAUSE.
func requireTransitionRecord(t *testing.T, f *fleetFixture, message, transition, cause string) {
	t.Helper()
	records := dlog.FilterRecords(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opRemoteControl})
	if len(records) != 1 || records[0].Message != message {
		t.Fatalf("error records = %+v, want one: %q", records, message)
	}
	if got := records[0].Context["transition"]; got != transition {
		t.Errorf("transition = %v, want %q", got, transition)
	}
	assertCarries(t, "cause", fmt.Sprint(records[0].Context["cause"]), cause)
}

// TestEveryModeChangeSharesTheInForceTail pins the extraction: an explicit
// change and a queue bypass transition to the same mode ask the shim and the
// topbar exactly the same.
func TestEveryModeChangeSharesTheInForceTail(t *testing.T) {
	// Arrange.
	explicit, ws := startedFleet(t)
	transition, other := startedFleet(t)
	transition.db.setRemote(other.ID, lifted)

	// Act.
	_, errExplicit := explicit.fleet.SetRemoteControl(context.Background(), explicit.log.logger, ws.ID, sessionstate.RemoteControlOn)
	errTransition := transition.fleet.RestateRemoteControl(context.Background(), transition.log.logger, other.ID, queueBypassEntered)

	// Assert.
	if errExplicit != nil || errTransition != nil {
		t.Fatalf("errors = %v, %v; want none", errExplicit, errTransition)
	}
	if len(explicit.client.remoteControls) != 1 || len(transition.client.remoteControls) != 1 ||
		!proto.Equal(explicit.client.remoteControls[0], transition.client.remoteControls[0]) {
		t.Fatalf("asks = %v and %v, want the same one ask", explicit.client.remoteControls, transition.client.remoteControls)
	}
	if fmt.Sprint(explicit.topbarRemote) != fmt.Sprint(transition.topbarRemote) {
		t.Fatalf("topbar = %v and %v, want the same", explicit.topbarRemote, transition.topbarRemote)
	}
}

func TestARegisteredHolderStatesItsLiftOnTheNaming(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.db.remoteUnscripted = lifted

	// Act.
	if _, err := f.verbs.Register(context.Background(), f.git.mainWorktree, workspacestate.RegisterFacts{}); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// Assert.
	if n := len(f.topbarNamings); n == 0 || !f.topbarNamings[n-1].RemoteControl {
		t.Fatalf("namings = %+v, want the last carrying the lifted remote control on", f.topbarNamings)
	}
}

// A STAND-DOWN HOLDS THE GATE EVERY CHANGE OF THE MODE TAKES
// (drain.Deps.HoldRemoteControl), so the mode a stand-down read is the one in
// force until its act is done.
func TestHoldRemoteControlHoldsTheGateEveryChangeTakes(t *testing.T) {
	// Arrange.
	f := newFleetFixture(t)
	ws := f.workspace("w1")
	gate := f.fleet.remoteControlGate(ws.ID)

	// Act.
	release := f.fleet.HoldRemoteControl(ws.ID)
	heldFree := gate.TryLock()
	release()
	releasedFree := gate.TryLock()

	// Assert.
	if heldFree {
		t.Fatal("the gate was free while a stand-down held it")
	}
	if !releasedFree {
		t.Fatal("the gate stayed held once the stand-down released it")
	}
	gate.Unlock()
}
