package main

import (
	"context"
	"errors"
	"testing"

	"zettel/daemon/internal/deployapi"
	shimv1 "zettel/proto/shim/v1"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
)

func TestStandDownsFuncForwardsTheWorkspace(t *testing.T) {
	// Arrange
	var got ids.WorkspaceID
	var trigger deployapi.WithheldTrigger
	standDowns := standDownsFunc(func(ws ids.WorkspaceID, why deployapi.WithheldTrigger) { got, trigger = ws, why })

	// Act
	standDowns.StandDownWithheld("ws-1", deployapi.WithheldCacheLapse)

	// Assert
	if got != "ws-1" {
		t.Fatalf("stood down %q, want ws-1", got)
	}
	if trigger != deployapi.WithheldCacheLapse {
		t.Fatalf("trigger = %s, want cache_lapse", trigger)
	}
}

// fakeParked answers one parked keep-alive and records the workspace asked.
type fakeParked struct{ asked []ids.WorkspaceID }

func (f *fakeParked) ParkedKeepalive(_ context.Context, ws ids.WorkspaceID) (*shimv1.SendKeepaliveParked, error) {
	f.asked = append(f.asked, ws)
	return &shimv1.SendKeepaliveParked{}, nil
}

func TestLateParkedKeepaliveRefusesBeforeTheFleetIsBuilt(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	parked := lateParkedKeepalive(log, func() (parkedKeepaliver, bool) { return nil, false })

	// Act
	got, err := parked(context.Background(), "ws-1")

	// Assert
	if got != nil || !errors.Is(err, errFleetNotBuilt) {
		t.Fatalf("parked = %v, %v; want the not-built refusal", got, err)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Message: "a parked keep-alive was read before the session fleet was built"}); !ok {
		t.Fatalf("records = %+v, want the refusal at ERROR", log.Records())
	}
}

func TestLateParkedKeepaliveReachesTheFleetBuiltAfterIt(t *testing.T) {
	// Arrange: the adapter is made while the fleet is still nil, as the graph makes it.
	var fleet *fakeParked
	parked := lateParkedKeepalive(dlog.NewTestLogger(), func() (parkedKeepaliver, bool) { return fleet, fleet != nil })
	fleet = &fakeParked{}

	// Act
	got, err := parked(context.Background(), "ws-1")

	// Assert
	if err != nil || got == nil || len(fleet.asked) != 1 || fleet.asked[0] != "ws-1" {
		t.Fatalf("parked = %v, %v, asked %v; want the late-built fleet asked for ws-1", got, err, fleet.asked)
	}
}
