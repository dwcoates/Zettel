package main

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/proto/zettel/v1/zettelv1connect"
)

func TestRedialAfterHandover(t *testing.T) {
	cancelled, noDaemon := context.Canceled, errors.New("no daemon is serving")
	cases := []struct {
		name              string
		pauseErr, addrErr error
		dialed            bool
		err               error
		waited            time.Duration
	}{
		{name: "waits and dials the advertised daemon", dialed: true, waited: movedAskPause},
		{name: "a cancelled wait dials nothing", pauseErr: cancelled, err: cancelled, waited: movedAskPause},
		{name: "no daemon to dial", addrErr: noDaemon, waited: movedAskPause},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			var waited time.Duration
			clients := 0
			c := &cliCall{ctx: context.Background(), errOut: io.Discard, deps: cliDeps{
				address: func(string) (string, error) { return "127.0.0.1:1", tc.addrErr },
				client: func(string, ...connect.ClientOption) zettelv1connect.ZettelClient {
					clients++
					return nil
				},
				pause: func(_ context.Context, d time.Duration) error {
					waited = d
					return tc.pauseErr
				},
			}}

			// Act
			dialed, err := c.redialAfterHandover("")

			// Assert
			if dialed != tc.dialed || !errors.Is(err, tc.err) || waited != tc.waited || (clients == 1) != tc.dialed {
				t.Fatalf("dialed %v (%v) after %v with %d clients; want %v (%v) after %v", dialed, err, waited, clients, tc.dialed, tc.err, tc.waited)
			}
		})
	}
}

// Every verb that sends a handed-back request again does it through
// redialAfterHandover, so none waits or dials a way of its own.
func TestOnlyRedialAfterHandoverWaitsOutAHandover(t *testing.T) {
	// Arrange
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}

	// Act
	var uses []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for range strings.Count(string(src), "pause(c.ctx, movedAskPause)") {
			uses = append(uses, file)
		}
	}

	// Assert
	if len(uses) != 1 || uses[0] != "agentcli.go" {
		t.Fatalf("the handover wait is written in %v, want only redialAfterHandover's", uses)
	}
}
