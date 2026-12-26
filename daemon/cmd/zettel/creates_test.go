package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"zettel/daemon/internal/creategate"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/rollout"
	"zettel/logging/clock/clocktest"
)

func TestTheExitClosesTheCreateGateNamingNoSuccessor(t *testing.T) {
	// Arrange.
	gate := creategate.New()
	log := dlog.NewTestLogger()

	// Act.
	awaitCreatesAtExit(gate, clocktest.NewFake(t, time.Unix(0, 0)), log)()

	// Assert.
	_, _, err := gate.Admit(context.Background())
	var closed *creategate.ClosedError
	if !errors.As(err, &closed) || closed.Successor != "" {
		t.Fatalf("Admit after the exit's wait = %v, want refused naming no successor", err)
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Message: "closed the create gate with no create in flight"}); !ok {
		t.Fatalf("records = %+v, want the close recorded", log.Records())
	}
}

func TestTheExitWaitsForTheCreatesInFlight(t *testing.T) {
	// Arrange: one create in flight.
	gate := creategate.New()
	_, release, _ := gate.Admit(context.Background())
	clk := clocktest.NewFake(t, time.Unix(0, 0))
	log := dlog.NewTestLogger()
	done := make(chan struct{})
	go func() {
		awaitCreatesAtExit(gate, clk, log)()
		close(done)
	}()
	first := clk.NextAsked()

	// Act: the cadence fires once, then the create finishes.
	clk.Advance(first)
	second := clk.NextAsked()
	release()
	<-done

	// Assert.
	if want := rollout.DefaultHoldoutWarnEvery; first != want || second != want {
		t.Fatalf("the wait asked for ticks after %v and %v, want every %v", first, second, want)
	}
	records := log.Records()
	if _, ok := dlog.FindRecord(records, dlog.RecordQuery{Level: "warn", Message: "the exit is still waiting for creates in flight to finish"}); !ok {
		t.Fatalf("records = %+v, want the holdout named on the cadence", records)
	}
	if _, ok := dlog.FindRecord(records, dlog.RecordQuery{Level: "info", Message: "every create in flight finished; the exit proceeds"}); !ok {
		t.Fatalf("records = %+v, want the wait's end recorded", records)
	}
}
