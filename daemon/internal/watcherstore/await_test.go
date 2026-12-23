package watcherstore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"zettel/daemon/internal/dlog"
)

const awaitingMessage = "no daemon has run in this state root yet; the Watcher starts once one does"

// awaitRig is a state root and the paths AwaitDaemonState reads in it.
type awaitRig struct{ own, daemon, addr string }

func newAwaitRig(t *testing.T) awaitRig {
	t.Helper()
	dir := t.TempDir()
	return awaitRig{own: filepath.Join(dir, "watcher.db"), daemon: filepath.Join(dir, "wsm.db"), addr: filepath.Join(dir, "daemon.addr")}
}

func write(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestAwaitDaemonStateReturnsAtOnce(t *testing.T) {
	cases := []struct {
		name  string
		stood func(awaitRig) []string
	}{
		{name: "once a daemon advertised its address", stood: func(r awaitRig) []string { return []string{r.daemon, r.addr} }},
		{name: "once the Watcher has its own file, whatever the daemon's", stood: func(r awaitRig) []string { return []string{r.own} }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			r, log := newAwaitRig(t), dlog.NewTestLogger()
			for _, p := range tc.stood(r) {
				write(t, p)
			}

			// Act
			err := AwaitDaemonState(context.Background(), r.own, r.daemon, r.addr, log)

			// Assert
			if err != nil || hasRecord(log, "info", "watcher.store.await", awaitingMessage) {
				t.Fatalf("AwaitDaemonState = %v, records %v; want no wait", err, log.Records())
			}
		})
	}
}

func TestAwaitDaemonStateWaitsForTheFirstDaemonsAddress(t *testing.T) {
	// Arrange: the daemon's state file is being made, and no address stands.
	r, log := newAwaitRig(t), dlog.NewTestLogger()
	write(t, r.daemon)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- AwaitDaemonState(ctx, r.own, r.daemon, r.addr, log) }()

	// Act
	write(t, r.addr)

	// Assert
	if err := <-done; err != nil {
		t.Fatalf("AwaitDaemonState = %v, want nil once the address stands", err)
	}
}

func TestAwaitDaemonStateEndsWithItsContext(t *testing.T) {
	// Arrange
	r, log := newAwaitRig(t), dlog.NewTestLogger()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	err := AwaitDaemonState(ctx, r.own, r.daemon, r.addr, log)

	// Assert
	if !errors.Is(err, context.Canceled) || !hasRecord(log, "info", "watcher.store.await", awaitingMessage) {
		t.Fatalf("AwaitDaemonState = %v, records %v; want the wait recorded and ended by its context", err, log.Records())
	}
}

func TestAwaitDaemonStateNamesADirectoryItCannotFollow(t *testing.T) {
	// Arrange
	gone := filepath.Join(t.TempDir(), "gone")
	log := dlog.NewTestLogger()

	// Act
	err := AwaitDaemonState(context.Background(), filepath.Join(gone, "watcher.db"), filepath.Join(gone, "wsm.db"), filepath.Join(gone, "daemon.addr"), log)

	// Assert
	if err == nil || !strings.Contains(err.Error(), "follow the daemon's state directory") {
		t.Fatalf("AwaitDaemonState = %v, want the unfollowable directory named", err)
	}
}
