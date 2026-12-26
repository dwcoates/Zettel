package main

import (
	"context"
	"fmt"
	"os"
	"syscall"

	"zettel/daemon/internal/daemonaddr"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/earlystart"
	"zettel/daemon/internal/envc"
	"zettel/daemon/internal/scriptrunner"
	"zettel/daemon/internal/stateroot"
	"zettel/daemon/internal/userenv"
	"zettel/logging"
)

// startAsRecorded becomes the daemon Emacs last recorded for this state root,
// or answers nil having stood aside (earlystart.Start). A state root with no
// record is one no Emacs has linked in: nothing of it is made or logged here.
func startAsRecorded(ctx context.Context, opts options) error {
	contracts := envc.Load().WithStateDir(opts.stateDir)
	layout, err := stateroot.Root(opts.stateDir, contracts.StateDir())
	if err != nil {
		return fmt.Errorf("zettel: resolve the state root: %w", err)
	}
	record, found, readErr := earlystart.Read(layout.LaunchRecord())
	if readErr == nil && !found {
		return nil
	}
	surfaces, _, err := dlog.OpenSurfaces(layout.RunLog())
	if err != nil {
		return fmt.Errorf("zettel: open the run log: %w", err)
	}
	defer logging.CloseReporting(os.Stderr, "zettel", surfaces.Close)
	log := surfaces.Global()
	if readErr != nil {
		log.Error("daemon.cmd.early_start", "the launch record could not be read; Emacs starts the daemon instead", dlog.Context{
			"record": layout.LaunchRecord(), "error": readErr.Error()})
		return readErr
	}
	runner, err := scriptrunner.New(log)
	if err != nil {
		return fmt.Errorf("zettel: %w", err)
	}
	return earlystart.Start(ctx, record, earlystart.Deps{
		Program:    os.Executable,
		ProbeClaim: func() error { return daemonaddr.ProbeBootClaim(layout.DaemonAddr()) },
		EnvFile:    func() (string, error) { return userenv.Named(layout.EnvFileRecord()) },
		Environ:    os.Environ(),
		Check:      runner.RunLinesWith,
		Become:     syscall.Exec,
		Log:        log,
	})
}
