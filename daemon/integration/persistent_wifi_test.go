//go:build integration

package integration

import (
	"testing"

	"connectrpc.com/connect"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
)

// awaitPowerSource waits for d to have heard its power source as source
// ("ac" or "battery"), so a lid or mode change after it is decided on it.
func awaitPowerSource(d *harness.Daemon, source string) {
	d.AwaitLogRecord(d.WifiRunLogPath(), "the power source heard as "+source, func(r harness.LogRecord) bool {
		return r.Operation == "daemon.persistentwifi.power_source" && r.Message == "the power source changed" &&
			r.Context["power_source"] == source
	})
}

// ==========================================================================
// Persistent wifi mode. The daemon reads the machine's standing before it
// serves, pushes it on every Emacs WatchDaemon stream, and changes it through
// UpdatePersistentWifiMode — all against the harness's fake host tools.
// ==========================================================================

// TestAnEmacsStreamIsToldTheStandingAndAToggleTurnsItOver also closes the lid
// on the mode it turned on: the quiet state is the service's, and the stream
// and the daemon's held-page count both hear it over the service's socket.
//
// The machine is the daemon's one, so the case takes groupHostState and puts
// the machine back as it booted: lid open, mode off, on AC power.
func TestAnEmacsStreamIsToldTheStandingAndAToggleTurnsItOver(t *testing.T) {
	t.Parallel()
	// Arrange.
	d := viewInGroup(t, groupHostState)
	stream := d.WatchEmacsDaemonStream(harness.UnfocusedEditor())
	t.Cleanup(func() { restoreMachine(t, d, stream) })
	// EACH WAIT TAKES ITS OWN BOUND (harness.Daemon.WaitCtx): the toggle
	// spent whatever the boot standing's wait had left, and under a
	// concurrent suite run its host tools outran the remainder (2026-10-20).
	// The harness's host draws AC power, which holds the mode on over the
	// stored choice of off the host booted with, so the machine moves onto
	// its battery first: there the stored choice alone decides.
	awaitPowerSource(d, "ac")
	d.PowerSource.Unplug()
	awaitPowerSource(d, "battery")
	bootCtx, cancelBoot := d.WaitCtx()
	defer cancelBoot()
	first := harness.AwaitView(t, bootCtx, stream, "the standing off on battery, joined, with the lid heard", func(r *zettelv1.WatchDaemonResponse) bool {
		s := r.GetPersistentWifi()
		return s.GetOff() != nil && s.GetLidOpen() != nil && s.GetAcHold() == nil
	}).GetPersistentWifi()
	if first.GetJoined().GetNetworkName() != harness.FakeHostNetwork {
		t.Fatalf("battery standing = %v, want off and joined to %q", first, harness.FakeHostNetwork)
	}

	// Act.
	ctx, cancel := d.WaitCtx()
	defer cancel()
	resp, err := d.Client().UpdatePersistentWifiMode(ctx, connect.NewRequest(&zettelv1.UpdatePersistentWifiModeRequest{
		Action: &zettelv1.UpdatePersistentWifiModeRequest_Toggle{Toggle: &zettelv1.UpdatePersistentWifiModeToggle{}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("UpdatePersistentWifiMode() error = %v", err)
	}
	success := resp.Msg.GetSuccess()
	if success.GetState().GetOn() == nil || success.GetState().GetJoined().GetNetworkName() != harness.FakeHostNetwork ||
		success.GetEnergyMode().GetUnchanged() == nil || success.GetDisplay().GetUnchanged() == nil {
		t.Fatalf("response = %v, want on, still on the host's own network, and the energy mode and the display left alone with the lid open", resp.Msg)
	}
	if got := harness.FakeEnergyModeIn(t, d.HostToolsDir); got != harness.FakeEnergyMode {
		t.Fatalf("energy mode = %s, want the user's own %s with the lid open", got, harness.FakeEnergyMode)
	}
	if got := harness.FakeBrightnessLevel(t, d.HostToolsDir); got != harness.FakeBrightness {
		t.Fatalf("brightness = %s, want the user's own %s with the lid open", got, harness.FakeBrightness)
	}
	toggledCtx, cancelToggled := d.WaitCtx()
	defer cancelToggled()
	harness.AwaitView(t, toggledCtx, stream, "the toggled standing", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetPersistentWifi().GetOn() != nil
	})

	// Act: the lid closes on the mode that stands.
	d.Lid.Close()

	// Assert: the service's quiet state reaches the stream and the daemon's own
	// held-page count.
	closedCtx, cancelClosed := d.WaitCtx()
	defer cancelClosed()
	harness.AwaitView(t, closedCtx, stream, "the closed lid quieted the machine", func(r *zettelv1.WatchDaemonResponse) bool {
		s := r.GetPersistentWifi()
		return s.GetLidClosed() != nil && s.GetQuiet().GetDisplayAsleep() != nil
	})
	d.AwaitUnscopedRunLogRecord("the held-page table heard the quiet state", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.pageheld.views" &&
			r.Message == "the lid-closed quiet state began; the count follows Emacs's report and nothing is compared"
	})
}

// restoreMachine puts the shared daemon's machine back as it booted, and
// returns once STREAM has said so, so the group's next case finds the lid
// open, no quiet state, and the stored mode off under AC power.
func restoreMachine(t *testing.T, d *harness.Daemon, stream *harness.Stream[*zettelv1.WatchDaemonResponse]) {
	t.Helper()
	d.Lid.Open()
	opened, cancelOpened := d.WaitCtx()
	defer cancelOpened()
	standing := harness.AwaitView(t, opened, stream, "the opened lid ended the quiet state", func(r *zettelv1.WatchDaemonResponse) bool {
		s := r.GetPersistentWifi()
		return s.GetLidOpen() != nil && s.GetQuiet() == nil
	}).GetPersistentWifi()
	if standing.GetOn() != nil {
		off, cancelOff := d.WaitCtx()
		defer cancelOff()
		resp, err := d.Client().UpdatePersistentWifiMode(off, connect.NewRequest(&zettelv1.UpdatePersistentWifiModeRequest{
			Action: &zettelv1.UpdatePersistentWifiModeRequest_Toggle{Toggle: &zettelv1.UpdatePersistentWifiModeToggle{}},
		}))
		if err != nil || resp.Msg.GetSuccess().GetState().GetOff() == nil {
			t.Fatalf("turning the mode back off = (%v, %v), want off", resp, err)
		}
	}
	d.PowerSource.PlugIn()
	plugged, cancelPlugged := d.WaitCtx()
	defer cancelPlugged()
	harness.AwaitView(t, plugged, stream, "the machine back on AC power over a stored off", func(r *zettelv1.WatchDaemonResponse) bool {
		hold := r.GetPersistentWifi().GetAcHold()
		return hold != nil && !hold.GetStoredOn()
	})
}
