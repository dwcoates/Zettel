package main

import "context"

// primeSteps are what the daemon publishes after its push surface is bound and
// before anything is served (graph.Prime), in the order prime runs them.
type primeSteps struct {
	// Joining is a successor's boot.
	Joining bool
	// Version states the deployed version. It runs before the registry, so the
	// roster the registry publishes first already states it.
	Version func(ctx context.Context)
	// Registry publishes the workspaces.
	Registry func(ctx context.Context) error
	// QueuedCreates takes up the creates a previous daemon held for the
	// network, before anything is served, so an identical request joins them.
	// A JOINING DAEMON TAKES THEM UP AT ITS TAKEOVER instead: until the
	// outgoing daemon is gone, they are still its own.
	QueuedCreates func(ctx context.Context) error
	// StandingDrain announces a drain schedule that outlived a bounce: the
	// daemon topic replays only this process's own latest value, so the
	// process that inherited the schedule states it again.
	StandingDrain func(ctx context.Context) error
	// FeedTextScale and SidebarTextScale read the persisted text zooms, and the
	// Seed of each publishes it again, for the same reason a standing drain is:
	// their topics replay only this process's own latest value.
	FeedTextScale        func(ctx context.Context) (float64, error)
	SeedFeedTextScale    func(scale float64)
	SidebarTextScale     func(ctx context.Context) (float64, error)
	SeedSidebarTextScale func(scale float64)
	// PersistentWifi states the persistent-wifi standing as unreachable until
	// the service first answers, so no topbar chip or Emacs stream is drawn
	// from a standing nobody read. The boot never waits on the service: it
	// fails and recovers independently of this daemon.
	PersistentWifi func()
}

// prime runs every step in order. The first that fails ends it with that
// step's error, which is the boot's.
func prime(ctx context.Context, steps primeSteps) error {
	steps.Version(ctx)
	if err := steps.Registry(ctx); err != nil {
		return err
	}
	if !steps.Joining {
		if err := steps.QueuedCreates(ctx); err != nil {
			return err
		}
	}
	if err := steps.StandingDrain(ctx); err != nil {
		return err
	}
	feedScale, err := steps.FeedTextScale(ctx)
	if err != nil {
		return err
	}
	steps.SeedFeedTextScale(feedScale)
	sidebarScale, err := steps.SidebarTextScale(ctx)
	if err != nil {
		return err
	}
	steps.SeedSidebarTextScale(sidebarScale)
	steps.PersistentWifi()
	return nil
}
