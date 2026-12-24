package main

import (
	"context"
	"fmt"

	"zettel/testrun/internal/cli"
	"zettel/testrun/internal/reuse"
	"zettel/testrun/internal/run"
	"zettel/testrun/internal/suites"
	"zettel/testrun/internal/treestate"
	"zettel/testrun/roster"
)

// readyPhases readies the checkout for a run of ARGS's two phases, takes its
// state, and answers what of cli.Phases tells whether it changed since. It is
// called before anything of the planning reads the checkout. Once CTX is done it
// stops, and answers what cut it.
func readyPhases(ctx context.Context, args cli.Args, log *run.Log) (*cli.Phases, error) {
	var selected []roster.Suite
	for _, s := range roster.Suites {
		if args.Selects(s.Name) {
			selected = append(selected, s)
		}
	}
	if err := suites.Ready(ctx, args.Module, selected); err != nil && ctx.Err() == nil {
		log.Infof("the checkout could not be made ready for planning beside running units; planning meets the cause again, where it fails its own suite: %v", err)
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("the run was cut while it made the checkout ready: %w", context.Cause(ctx))
	}
	if err := suites.MakeCaches(args.Module, selected); err != nil {
		return nil, fmt.Errorf("make the checkout ready for two phases: %w", err)
	}
	now := func() (treestate.State, error) {
		files, err := reuse.ExecRepoFiles(args.Module)
		if err != nil {
			return treestate.State{}, err
		}
		return treestate.Take(args.Module, files)
	}
	before, err := now()
	if err != nil {
		return nil, fmt.Errorf("read the checkout's state before planning: %w", err)
	}
	return &cli.Phases{Before: before, Now: now}, nil
}
