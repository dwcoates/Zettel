package watcherstore

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/pathfollow"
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
// THE STATE FILE ITSELF IS THE PROOF: the daemon makes it whole
// (wsm.Open), so none it makes ever stands without its tables. The daemon's
// address at ADDRPATH says only that a daemon has started here: a daemon advertises it
// before it opens its state.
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
	waited := false
	ready := func() (bool, error) {
		there, err := stands()
		switch {
		case err != nil:
			return false, err
		case there && waited:
			log.Info("watcher.store.await", "the daemon's state stands; the Watcher starts", dlog.Context{"daemon_path": daemonPath})
		case !there && !waited:
			waited = true
			log.Info("watcher.store.await", "no daemon has run in this state root yet; the Watcher starts once one does", dlog.Context{"daemon_path": daemonPath, "addr_path": addrPath})
		}
		return there, nil
	}
	err := pathfollow.Await(ctx, log, ready, filepath.Dir(daemonPath), filepath.Dir(addrPath))
	if errors.Is(err, pathfollow.ErrFollowFailed) {
		return fmt.Errorf("watcherstore: follow the daemon's state directory: %w", err)
	}
	return err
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
