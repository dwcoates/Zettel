package watcherstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/kernelevent"
)

// AwaitDaemonState returns once the daemon's state file at DAEMONPATH is
// whole, so Open can build the Watcher's own file at PATH from it. It ends
// with CTX's error when CTX ends first, and is bounded by nothing else: an
// install starts this service, and the daemon first runs whenever the user
// first opens Zettel.
//
// ONLY A WATCHER THAT HAS NO FILE YET WAITS. Its own file proves the daemon's
// was whole once, so a daemon's file missing after that is a fault Open names.
//
// THE DAEMON'S ADDRESS AT ADDRPATH IS THE PROOF, never the state file itself:
// SQLite makes that file before it holds a table, while a daemon advertises
// its address only once its state is open.
func AwaitDaemonState(ctx context.Context, path, daemonPath, addrPath string, log dlog.Logger) error {
	stands := func() (bool, error) {
		if built, err := exists(path); built || err != nil {
			return built, err
		}
		for _, p := range []string{addrPath, daemonPath} {
			if there, err := exists(p); !there || err != nil {
				return false, err
			}
		}
		return true, nil
	}
	changes, stop := kernelevent.Follow(ctx, log, filepath.Dir(daemonPath), filepath.Dir(addrPath))
	defer stop()
	for waited := false; ; waited = true {
		ready, err := stands()
		if err != nil {
			return err
		}
		if ready {
			if waited {
				log.Info("watcher.store.await", "the daemon's state stands; the Watcher starts", dlog.Context{"daemon_path": daemonPath})
			}
			return nil
		}
		if !waited {
			log.Info("watcher.store.await", "no daemon has run in this state root yet; the Watcher starts once one does", dlog.Context{"daemon_path": daemonPath, "addr_path": addrPath})
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-changes:
			if err != nil {
				return fmt.Errorf("watcherstore: follow the daemon's state directory: %w", err)
			}
		}
	}
}

// exists reports whether PATH names a file.
func exists(path string) (bool, error) {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return false, nil
	} else if err != nil {
		return false, fmt.Errorf("watcherstore: stat %s: %w", path, err)
	}
	return true, nil
}
