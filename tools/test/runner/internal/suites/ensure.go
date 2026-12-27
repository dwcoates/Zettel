package suites

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"zettel/testrun/internal/command"
)

// runEnsure runs a module script that makes something ready before units are
// planned or run (npm deps, the webapp dist), with the caller's environment,
// held to ensureLimit. A failure is WHAT failing, carrying the script's whole
// combined output.
func runEnsure(what, path string, args ...string) error {
	return runEnsureUntil(context.Background(), what, path, args...)
}

// runEnsureUntil is runEnsure for a caller that may be cut: once CTX is done the
// script is killed, with everything it started.
func runEnsureUntil(ctx context.Context, what, path string, args ...string) error {
	_, err := command.Combined(command.Call{What: what, Limit: ensureLimit, Ctx: ctx, Env: os.Environ(), Name: path, Args: args})
	if err != nil {
		return fmt.Errorf("suites: %w", err)
	}
	return nil
}

// npmDeps holds, by package directory, what ensuring its npm deps answered.
var npmDeps sync.Map

// ensureNpmDeps makes the npm deps of DIR, a package of MODULE, satisfy its
// lockfile through the one sanctioned path (tools/build/ensure-deps.sh).
//
// ONCE PER RUN: several suites share a package (the webapp has three, each with
// up to two configs), and asking costs 0.75 CPU-seconds even of a tree that
// needs nothing (2026-12-24).
func ensureNpmDeps(module, dir string) error {
	return ensureNpmDepsUntil(context.Background(), module, dir)
}

// ensureNpmDepsUntil is ensureNpmDeps for a caller that may be cut (CTX): the
// run's one install is killed with the caller that started it, whose whole run
// is ending.
func ensureNpmDepsUntil(ctx context.Context, module, dir string) error {
	once, _ := npmDeps.LoadOrStore(dir, sync.OnceValue(func() error {
		return runEnsureUntil(ctx, "ensure the npm deps of "+dir, filepath.Join(module, "tools", "build", "ensure-deps.sh"), dir)
	}))
	return once.(func() error)()
}

// ForgetNpmDeps makes the next ask for any package's npm deps ensure them
// again, for a run that plans anew once its checkout has changed. Nothing asks
// for any meanwhile.
func ForgetNpmDeps() { npmDeps.Clear() }
