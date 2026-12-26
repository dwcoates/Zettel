package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"zettel/daemon/internal/daemonaddr"
	"zettel/logging/zettelhome"
)

// processEnv is what a boot reads and changes of the process it runs in, so a
// test boots without moving or renaming its own.
type processEnv struct {
	Getenv func(string) string
	Setenv func(key, value string) error
	Getwd  func() (string, error)
	Chdir  func(string) error
	Home   func() (zettelhome.Home, error)
}

// productionProcessEnv is this process's own.
func productionProcessEnv() processEnv {
	return processEnv{Getenv: os.Getenv, Setenv: os.Setenv, Getwd: os.Getwd, Chdir: os.Chdir, Home: zettelhome.Resolve}
}

// runDaemon boots the daemon, serves until ctx ends or the daemon leaves on
// its own, and answers the process's exit status: exitSuccess for an orderly
// exit, exitClaimLost for a daemon that lost the boot claim, exitFailure for
// every other refusal. A refusal's reason is written to stderr.
func runDaemon(ctx context.Context, opts options, h hooks, env processEnv, stderr io.Writer) int {
	if err := accountRoots(opts, env.Getenv).Validate(); err != nil {
		// A DAEMON WITHOUT ITS ACCOUNT ROOTS NEVER REACHES THE BOOT CLAIM.
		// Refused only at the graph, a misconfigured launch waited out the
		// serving daemon's claim and took it the moment a deploy's handover
		// freed it, then exited (2026-11-15 20:07, a stray `zettel queue
		// -h` booted as a daemon at 19:57).
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
	startedIn, err := enterStableDir(opts, env.Getwd, env.Chdir)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
	opts.startedIn = startedIn
	if err := exportHome(env.Home, env.Setenv); err != nil {
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
	switch err := run(ctx, opts, h); {
	case err == nil:
		return exitSuccess
	case errors.Is(err, daemonaddr.ErrClaimed):
		fmt.Fprintln(stderr, err)
		return exitClaimLost
	default:
		fmt.Fprintln(stderr, err)
		return exitFailure
	}
}
