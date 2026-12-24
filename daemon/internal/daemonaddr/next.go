package daemonaddr

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/kernelevent"
)

// standing is what daemon.addr held at one moment, comparable with what it
// holds later: its bytes and when they were written, in Unix nanoseconds. A daemon's own bytes
// name its pid, and every publish replaces the file, so two daemons never
// leave the same standing.
type standing struct {
	there   bool
	raw     string
	written int64
}

// readStanding reads what the file at ADDRPATH holds now. A missing file is a
// standing of its own: a daemon that shut down withdrew it.
func readStanding(addrPath string) (standing, error) {
	f, err := os.Open(addrPath)
	if errors.Is(err, os.ErrNotExist) {
		return standing{}, nil
	}
	if err != nil {
		return standing{}, fmt.Errorf("open the daemon advertisement %q: %w", addrPath, err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return standing{}, fmt.Errorf("stat the daemon advertisement %q: %w", addrPath, err)
	}
	raw := make([]byte, info.Size())
	if _, err := f.ReadAt(raw, 0); err != nil && info.Size() > 0 {
		return standing{}, fmt.Errorf("read the daemon advertisement %q: %w", addrPath, err)
	}
	return standing{there: true, raw: string(raw), written: info.ModTime().UnixNano()}, nil
}

// Mark notes what daemon.addr at ADDRPATH holds now, and answers the wait for
// it to hold something else: a client that then finds no daemon at the marked
// advertisement waits for the next one, which every daemon publishes as it
// starts serving.
//
// MARK BEFORE THE DIAL. The wait compares with the mark, so a daemon that
// published between the mark and the wait ends the wait at once, and none is
// missed.
//
// The wait ends with its context's error, or with the one that kept the file
// from being read or followed. A withdrawal ends it too: the caller dials
// again, finds no daemon, and marks the empty standing. A shortage of open
// files does not: it is recorded on LOG and the wait goes on.
func Mark(addrPath string, log dlog.Logger) (next func(ctx context.Context) error, err error) {
	marked, err := readStanding(addrPath)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context) error {
		err := kernelevent.Await(ctx, log, func() (bool, error) {
			now, err := readStanding(addrPath)
			return err == nil && now != marked, err
		}, filepath.Dir(addrPath), addrPath)
		if err != nil {
			return fmt.Errorf("wait for the next daemon advertisement at %q: %w", addrPath, err)
		}
		return nil
	}, nil
}
