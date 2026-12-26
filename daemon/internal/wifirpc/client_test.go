package wifirpc

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	persistentwifiv1 "zettel/proto/persistentwifi/v1"
	"zettel/proto/persistentwifi/v1/persistentwifiv1connect"

	"zettel/logging/clock/clocktest"
	"zettel/services/wifi/wififixture"
	"zettel/services/wifi/wififixture/wififake"
	"zettel/shared/dlog"
	"zettel/shared/h2cclient/h2cclienttest"
	"zettel/shared/heldlistenertest"
	"zettel/shared/hostshortage"
	"zettel/shared/servicewatch"
	"zettel/shared/tempdirs/tempdirstest"
)

// shortDir is a directory whose path fits a unix socket's length limit.
func shortDir(t *testing.T) string { return tempdirstest.ShortDir(t, "wr") }

// served starts the service's own server over controller on a held unix socket
// and answers the socket's path, the held listener and the server.
func served(t *testing.T, controller wififixture.Controller, log dlog.Logger) (string, *heldlistenertest.Listener, *wififixture.Server) {
	t.Helper()
	held := heldlistenertest.Listen(t, filepath.Join(shortDir(t), "w.sock"))
	srv := wififixture.NewServer(controller, log, wififixture.NewPeers())
	held.Serve(srv.Serve)
	t.Cleanup(func() { _ = srv.Shutdown(context.Background()) })
	return held.Addr().String(), held, srv
}

// newClient builds a Client over the socket, collecting every standing its
// receiver is handed on heard.
func newClient(t *testing.T, socket string, log dlog.Logger, heard chan<- *persistentwifiv1.PersistentWifiState) *Client {
	t.Helper()
	return newClientWith(t, socket, log, heard, clocktest.NewFake(t, time.Unix(0, 0)))
}

// newClientWith is newClient on the given fake clock, which times the
// first-standing bound.
func newClientWith(t *testing.T, socket string, log dlog.Logger, heard chan<- *persistentwifiv1.PersistentWifiState, clk *clocktest.Fake) *Client {
	t.Helper()
	rpc, closeIdle := Dial(socket)
	c, err := New(Deps{RPC: rpc, CloseIdle: closeIdle, Log: log, Clock: clk, OnStanding: func(s *persistentwifiv1.PersistentWifiState) { heard <- s }})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return c
}

func TestNewRefusesIncompleteDeps(t *testing.T) {
	full := func() Deps {
		return Deps{RPC: persistentwifiv1connect.NewPersistentWifiClient(http.DefaultClient, "http://x"), CloseIdle: func() {}, Log: dlog.NewTestLogger(), Clock: clocktest.NewFake(t, time.Unix(0, 0)), OnStanding: func(*persistentwifiv1.PersistentWifiState) {}}
	}
	tests := []struct {
		name   string
		break_ func(*Deps)
	}{
		{"no service client", func(d *Deps) { d.RPC = nil }},
		{"no way to close idle connections", func(d *Deps) { d.CloseIdle = nil }},
		{"no logger", func(d *Deps) { d.Log = nil }},
		{"no receiver", func(d *Deps) { d.OnStanding = nil }},
		{"no clock", func(d *Deps) { d.Clock = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			d := full()
			tt.break_(&d)

			// Act
			_, err := New(d)

			// Assert
			if err == nil {
				t.Fatal("New() accepted incomplete deps")
			}
		})
	}
}

func TestClientUpdatePassesThroughAndAnswersTheServicesResponse(t *testing.T) {
	// Arrange
	controller := &wififake.Controller{Response: &persistentwifiv1.UpdatePersistentWifiModeResponse{Result: &persistentwifiv1.UpdatePersistentWifiModeResponse_Success{
		Success: &persistentwifiv1.UpdatePersistentWifiModeSuccess{State: wififake.Standing(true)}}}}
	socket, _, _ := served(t, controller, dlog.NewTestLogger())
	c := newClient(t, socket, dlog.NewTestLogger(), make(chan *persistentwifiv1.PersistentWifiState, 8))

	// Act
	resp, err := c.Update(context.Background(), wififake.TurnOn())

	// Assert
	if err != nil || resp.GetSuccess().GetState().GetOn() == nil {
		t.Fatalf("Update() = %v, %v; want the service's success", resp, err)
	}
}

func TestClientUpdateAnswersUnavailableAndRecordsWhenTheServiceCannotBeReached(t *testing.T) {
	// Arrange: a socket nothing listens on.
	log := dlog.NewTestLogger()
	c := newClient(t, filepath.Join(shortDir(t), "absent.sock"), log, make(chan *persistentwifiv1.PersistentWifiState, 8))

	// Act
	resp, err := c.Update(context.Background(), wififake.TurnOn())

	// Assert
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Code() != connect.CodeUnavailable || !errors.Is(err, ErrUnavailable) || resp != nil {
		t.Fatalf("Update() = %v, %v; want an Unavailable error wrapping ErrUnavailable", resp, err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientUpdate}); len(got) != 1 {
		t.Fatalf("ERROR records = %+v, want the one failed call", got)
	}
}

func TestClientStartPublishesTheUnreachableStandingWithoutWaitingOnTheService(t *testing.T) {
	// Arrange: a socket nothing listens on, so any wait on the service would fail.
	heard := make(chan *persistentwifiv1.PersistentWifiState, 8)
	c := newClient(t, filepath.Join(shortDir(t), "absent.sock"), dlog.NewTestLogger(), heard)

	// Act
	c.Start()

	// Assert
	got := <-heard
	if got.GetServiceUnreachable() == nil || got.GetQuiet() != nil || got.GetOn() != nil {
		t.Fatalf("standing = %v, want only the service-unreachable arm", got)
	}
	if latest, ok := c.Topic().Latest(); !ok || latest.GetServiceUnreachable() == nil {
		t.Fatalf("topic holds %v (%v), want the unreachable standing", latest, ok)
	}
}

func TestClientRunFollowsEveryStandingAndReopensAfterTheServiceRestarts(t *testing.T) {
	// Arrange: the first server serves the off standing.
	first := &wififake.Controller{}
	first.Topic().Publish(wififake.Standing(false))
	socket, held, firstSrv := served(t, first, dlog.NewTestLogger())
	heard := make(chan *persistentwifiv1.PersistentWifiState, 8)
	log := dlog.NewTestLogger()
	c := newClient(t, socket, log, heard)
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run(ctx) }()

	// Act and assert: the current standing, then a change, are heard.
	if got := <-heard; got.GetOff() == nil {
		t.Fatalf("first standing = %v, want off", got)
	}
	first.Topic().Publish(wififake.Standing(true))
	if got := <-heard; got.GetOn() == nil {
		t.Fatalf("second standing = %v, want on", got)
	}

	// Act: the service restarts, a second one taking the held socket.
	if err := firstSrv.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	// Assert: the moment the watch ended the standing became unreachable, with
	// no quiet state, before the watch was reopened.
	if got := <-heard; got.GetServiceUnreachable() == nil || got.GetQuiet() != nil {
		t.Fatalf("standing after the watch ended = %v, want the unreachable standing", got)
	}
	second := &wififake.Controller{}
	second.Topic().Publish(wififake.Standing(false))
	secondSrv := wififixture.NewServer(second, dlog.NewTestLogger(), wififixture.NewPeers())
	held.Serve(secondSrv.Serve)
	t.Cleanup(func() { _ = secondSrv.Shutdown(context.Background()) })

	// Assert: the watch reopened and was told the new service's standing.
	if got := <-heard; got.GetOff() == nil {
		t.Fatalf("standing after the restart = %v, want the new service's off", got)
	}
	cancel()
	if err := <-runErr; err != nil {
		t.Fatalf("Run() error = %v, want nil once its context ends", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: opClientWatch}); len(got) != 1 {
		t.Fatalf("INFO records = %+v, want the one reopened watch", got)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelWarn}); len(got) != 0 {
		t.Fatalf("WARN records = %+v, want none: a served watch reopening after a restart is no fault", got)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError}); len(got) != 0 {
		t.Fatalf("ERROR records = %+v, want none", got)
	}
}

func TestClientRunEndsWithAnErrorWhenAConnectionServesNothing(t *testing.T) {
	// Arrange: nothing listens, so the connection never serves a standing.
	log := dlog.NewTestLogger()
	c := newClient(t, filepath.Join(shortDir(t), "absent.sock"), log, make(chan *persistentwifiv1.PersistentWifiState, 8))

	// Act
	err := c.Run(context.Background())

	// Assert
	if !errors.Is(err, ErrUnavailable) {
		t.Fatalf("Run() error = %v, want ErrUnavailable", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientWatch}); len(got) != 1 {
		t.Fatalf("ERROR records = %+v, want the one ended follow", got)
	}
}

func TestClientRecordsAConnectionThatServesNothingWithinTheBoundAndKeepsWaiting(t *testing.T) {
	// Arrange: a service that accepts but serves no standing (its topic is empty).
	socket, _, _ := served(t, &wififake.Controller{}, dlog.NewTestLogger())
	log := dlog.NewTestLogger()
	clk := clocktest.NewFake(t, time.Unix(0, 0))
	heard := make(chan *persistentwifiv1.PersistentWifiState, 8)
	c := newClientWith(t, socket, log, heard, clk)
	ctx, cancel := context.WithCancel(context.Background())
	runErr := make(chan error, 1)
	go func() { runErr <- c.Run(ctx) }()

	// Act: the bound passes with no standing served, then the daemon stands down.
	if got := clk.NextAsked(); got != servicewatch.FirstBound {
		t.Fatalf("the first-standing bound asked for %v, want %v", got, servicewatch.FirstBound)
	}
	clk.Advance(servicewatch.FirstBound)
	if _, err := log.Await(ctx, dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientWatch}); err != nil {
		t.Fatalf("the bound was never recorded: %v", err)
	}
	cancel()
	err := <-runErr

	// Assert: recorded once at ERROR, and the follow kept waiting rather than failing or reopening.
	if err != nil {
		t.Fatalf("Run() error = %v, want nil: the connection was kept, not failed", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientWatch}); len(got) != 1 {
		t.Fatalf("ERROR records = %+v, want the one bound record", got)
	}
	if len(heard) != 0 {
		t.Fatalf("the receiver heard %d standings from a service that served none", len(heard))
	}
}

func TestClientRunOutlivesAShortageAtItsDial(t *testing.T) {
	// Arrange: the host has no descriptor for the first dial.
	controller := &wififake.Controller{}
	controller.Topic().Publish(wififake.Standing(true))
	socket, _, _ := served(t, controller, dlog.NewTestLogger())
	httpClient, closeIdle := h2cclienttest.RefusedDials(socket, 1, syscall.ENFILE)
	clk, log := clocktest.NewFake(t, time.Unix(0, 0)), dlog.NewTestLogger()
	heard := make(chan *persistentwifiv1.PersistentWifiState, 8)
	c, err := New(Deps{
		RPC: persistentwifiv1connect.NewPersistentWifiClient(httpClient, "http://persistent-wifi.uds"), CloseIdle: closeIdle,
		Log: log, Clock: clk, OnStanding: func(s *persistentwifiv1.PersistentWifiState) { heard <- s },
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- c.Run(ctx) }()

	// Act: the first-standing bound may be asked for before the shortage's wait.
	clk.AwaitAsked(hostshortage.Backoff(1))
	clk.Advance(hostshortage.Backoff(1))
	got := <-heard
	cancel()

	// Assert
	if got.GetOn() == nil {
		t.Fatalf("standing = %v, want the service's", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("Run() = %v, want it to outlive the shortage", err)
	}
	if got := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opClientWatch}); len(got) != 1 {
		t.Fatalf("ERROR records = %+v, want the one refusal", got)
	}
}
