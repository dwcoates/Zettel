package standdown

import (
	"context"
	"errors"
	"net/http/httptest"
	"testing"

	"connectrpc.com/connect"

	watcherv1 "zettel/proto/watcher/v1"
	"zettel/proto/watcher/v1/watcherv1connect"
)

// standingDownHost answers every intake with a stand-down.
type standingDownHost struct {
	watcherv1connect.UnimplementedWatcherHostHandler
}

func (standingDownHost) CreateIntake(context.Context, *connect.Request[watcherv1.CreateIntakeRequest]) (*connect.Response[watcherv1.CreateIntakeResponse], error) {
	return nil, HostCall(errors.New("handing over"))
}

func TestAStandDownReadsBackAcrossTheWire(t *testing.T) {
	// Arrange
	_, handler := watcherv1connect.NewWatcherHostHandler(standingDownHost{})
	served := httptest.NewServer(handler)
	defer served.Close()
	host := watcherv1connect.NewWatcherHostClient(served.Client(), served.URL)

	// Act
	_, err := host.CreateIntake(context.Background(), connect.NewRequest(&watcherv1.CreateIntakeRequest{}))

	// Assert
	if !AnsweredHostCall(err) {
		t.Fatalf("CreateIntake = %v, want the daemon's own stand-down", err)
	}
}

func TestAnsweredHostCallRefusesEveryOtherAnswer(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "a busy daemon", err: connect.NewError(connect.CodeUnavailable, errors.New("busy"))},
		{name: "no error"},
		{name: "not a Connect error", err: errors.New("plain")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act and Assert
			if AnsweredHostCall(tt.err) {
				t.Fatalf("AnsweredHostCall(%v) = true, want false", tt.err)
			}
		})
	}
}
