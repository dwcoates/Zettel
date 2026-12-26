package main

import (
	"context"
	"fmt"
	"sync"

	"zettel/daemon/internal/inflight"
)

// noticeLifetime runs the notifiers' delivery loops (the merge queue's
// subscriptions, the derived-workspace notices, the workspace subscriptions,
// the self-closes) on a
// lifetime of its own, which the exit ends only AFTER the merge drain: a merge
// landing inside the drain reports its landing, and the loop, once ended,
// delivers every change still pending before it returns. A background loop
// ends with the serving context, BEFORE the drain, so a landing it reported
// would be left untold.
type noticeLifetime struct {
	run func(ctx context.Context)

	mu      sync.Mutex
	started bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// newNoticeLifetime builds the lifetime of RUN, which returns once its
// context ends and it has delivered what was pending.
func newNoticeLifetime(run func(ctx context.Context)) *noticeLifetime {
	return &noticeLifetime{run: run}
}

// Start runs the loop. A second Start is a no-op.
func (l *noticeLifetime) Start() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.started {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	l.started, l.cancel, l.done = true, cancel, make(chan struct{})
	inflight.Standing(func() {
		defer close(l.done)
		l.run(ctx)
	})
}

// Stop ends the loop and waits for it to deliver what was pending and
// return. A lifetime never started is started first, so changes reported
// before a failed boot reached serving are still delivered.
func (l *noticeLifetime) Stop() {
	l.Start()
	l.mu.Lock()
	cancel, done := l.cancel, l.done
	l.mu.Unlock()
	cancel()
	<-done
}

// notifierLoops are the loops of the notice lifetime, one named field each.
// Every one is required (newNotifierLifetime), so a notifier the program
// forgets to run refuses the boot instead of never delivering.
type notifierLoops struct {
	// QueueNotices tells the merge queue's subscribers its changes.
	QueueNotices func(ctx context.Context)
	// DerivedNotices tells a workspace what those derived from it do.
	DerivedNotices func(ctx context.Context)
	// ConfigMonitor tells a workspace of a feature nobody configured.
	ConfigMonitor func(ctx context.Context)
	// FollowNotices tells a subscriber what the workspaces it follows do.
	FollowNotices func(ctx context.Context)
	// Gathers delivers a gather's answers.
	Gathers func(ctx context.Context)
	// MainSync tells of the main branch's own moves.
	MainSync func(ctx context.Context)
	// IntakeRetirements retires intake workspaces at their turns' ends.
	IntakeRetirements func(ctx context.Context)
	// StandingFinishes carries out the standing finish requests.
	StandingFinishes func(ctx context.Context)
	// BypassTurnEnds lets the merge queue through after a bypass turn.
	BypassTurnEnds func(ctx context.Context)
}

// newNotifierLifetime builds the lifetime that runs LOOPS together. A loop
// left out is refused by name.
func newNotifierLifetime(loops notifierLoops) (*noticeLifetime, error) {
	named := []struct {
		name string
		run  func(ctx context.Context)
	}{
		{"merge queue notices", loops.QueueNotices},
		{"derived notices", loops.DerivedNotices},
		{"configuration monitor", loops.ConfigMonitor},
		{"follow notices", loops.FollowNotices},
		{"gathers", loops.Gathers},
		{"main sync", loops.MainSync},
		{"intake retirements", loops.IntakeRetirements},
		{"standing finishes", loops.StandingFinishes},
		{"bypass turn ends", loops.BypassTurnEnds},
	}
	runs := make([]func(ctx context.Context), 0, len(named))
	for _, loop := range named {
		if loop.run == nil {
			return nil, fmt.Errorf("no %s loop", loop.name)
		}
		runs = append(runs, loop.run)
	}
	return newNoticeLifetime(func(ctx context.Context) { runNotifiers(ctx, runs...) }), nil
}

// runNotifiers runs every notifier's loop on CTX, and returns once each has
// returned: each delivers what was pending before it does.
func runNotifiers(ctx context.Context, runs ...func(ctx context.Context)) {
	var wg sync.WaitGroup
	for _, run := range runs {
		wg.Add(1)
		// inflight: joined: the function that starts it waits for it.
		go func() {
			defer wg.Done()
			run(ctx)
		}()
	}
	wg.Wait()
}
