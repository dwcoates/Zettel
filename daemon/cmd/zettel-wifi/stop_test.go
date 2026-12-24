package main

import (
	"context"
	"net"
	"net/http"
	"os"
	"syscall"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/servicemain"
)

// stoppingServer serves nothing until it is shut down.
type stoppingServer struct{ down chan struct{} }

func (s stoppingServer) Serve(net.Listener) error {
	<-s.down
	return http.ErrServerClosed
}

func (s stoppingServer) Shutdown(context.Context) error {
	close(s.down)
	return nil
}

func TestAStopWithAToolInFlightEndsCleanly(t *testing.T) {
	// Arrange: a loop running a tool, through the real runner, that blocks
	// until it is killed, and a stop asked for once the tool is running.
	log := dlog.NewTestLogger()
	runner, err := scriptrunner.New(log)
	if err != nil {
		t.Fatalf("scriptrunner.New: %v", err)
	}
	signals := make(chan os.Signal, 1)
	probe := func(ctx context.Context) error {
		_, _, err := runner.RunLines(ctx, "/", []string{"/bin/sh", "-c", "echo started; exec sleep 600"}, func(string) {
			signals <- syscall.SIGTERM
		})
		return err
	}

	// Act.
	err = service.Serve(servicemain.Run{
		Server: stoppingServer{down: make(chan struct{})}, Signals: signals,
		Loops:         []servicemain.Loop{{Name: "probe", Run: probe}},
		ShutdownGrace: servicemain.ShutdownGrace, LoopsGrace: servicemain.ChildStopGrace,
	}, log)

	// Assert.
	if err != nil {
		t.Fatalf("Serve = %v, want a clean stop", err)
	}
	if got := records(log, dlog.LevelError, service.Op); len(got) != 0 {
		t.Fatalf("error records = %+v, want none", got)
	}
	if got := records(log, dlog.LevelInfo, "daemon.scriptrunner.run"); len(got) != 1 {
		t.Fatalf("cancelled-tool records = %+v, want the one tool ended before the service did", got)
	}
}
