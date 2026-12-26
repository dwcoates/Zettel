package main

import (
	"context"
	"testing"

	"connectrpc.com/connect"
)

func TestAHeldTurnStartsOnceReleasedOrEndsWithItsCaller(t *testing.T) {
	tests := []struct {
		name     string
		end      func(srv *server, cancel context.CancelFunc)
		wantCode connect.Code
	}{
		{name: "released", end: func(srv *server, _ context.CancelFunc) { srv.releaseTurns() }},
		{name: "its caller gone", end: func(_ *server, cancel context.CancelFunc) { cancel() }, wantCode: connect.CodeDeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			rec := NewRecorder()
			srv := newServer(rec, Profile{}, nil)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			srv.holdTurns()
			answered := make(chan error, 1)
			go func() {
				_, err := srv.StartTurn(ctx, connect.NewRequest(turnRequest("t1")))
				answered <- err
			}()
			if _, err := rec.AwaitCount(ctx, RPCStartTurn, 1); err != nil {
				t.Fatalf("the turn's start never arrived: %v", err)
			}

			// Act
			tt.end(srv, cancel)
			err := <-answered

			// Assert
			if (err != nil) != (tt.wantCode != 0) || (err != nil && connect.CodeOf(err) != tt.wantCode) {
				t.Fatalf("StartTurn = %v, want code %v", err, tt.wantCode)
			}
		})
	}
}
