package merge

import (
	"context"
	"sync"

	"zettel/daemon/internal/standdown"
	"zettel/daemon/internal/wsm"
)

// This file shares the redraws of one queue among the callers asking for them.
//
// A REDRAW IS WHOLE AND READS THE STORE, so one that starts after a caller
// asked draws everything that caller wrote, and callers waiting together need
// one between them. A takeover adopts every queued workspace at once and each
// adoption asks for a redraw of the whole line: on 2026-12-24 some hundred
// redraws of a hundred merges ran side by side for minutes, and a deploy
// check's decision waited behind them.

// sharedRedraws runs at most one redraw of each queue at a time, and holds at
// most one more waiting. Its zero value is ready.
type sharedRedraws struct {
	mu     sync.Mutex
	queues map[wsm.RepoKey]*queueRedraws
}

// queueRedraws is one queue's redraw running and the one waiting for it to
// end, each nil for none.
type queueRedraws struct {
	running, waiting *redraw
}

// redraw is one redraw callers share. done closes once err and cut are set.
type redraw struct {
	done chan struct{}
	err  error
	// cut is a redraw that failed as the context of the caller running it
	// ended, which says nothing of the callers sharing it.
	cut bool
}

// do answers once a redraw of REPO that started after the call has ended,
// with its error. The caller that opens the waiting redraw runs DRAW itself,
// under its own context; the callers after it, until DRAW starts, share it.
func (s *sharedRedraws) do(ctx context.Context, repo wsm.RepoKey, draw func(context.Context) error) error {
	shared, mine := s.join(repo)
	if mine {
		return s.run(ctx, repo, shared, draw)
	}
	return s.await(ctx, repo, shared, draw)
}

// await answers SHARED's end to a caller sharing it. A redraw cut by its own
// caller's ended context drew nothing for this one, which asks again.
func (s *sharedRedraws) await(ctx context.Context, repo wsm.RepoKey, shared *redraw, draw func(context.Context) error) error {
	<-shared.done
	if !shared.cut {
		return shared.err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.do(ctx, repo, draw)
}

// join answers REPO's waiting redraw, opening it when there is none, and
// whether the caller opened it and so runs it.
func (s *sharedRedraws) join(repo wsm.RepoKey) (*redraw, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queues == nil {
		s.queues = map[wsm.RepoKey]*queueRedraws{}
	}
	q := s.queues[repo]
	if q == nil {
		q = &queueRedraws{}
		s.queues[repo] = q
	}
	if q.waiting != nil {
		return q.waiting, false
	}
	q.waiting = &redraw{done: make(chan struct{})}
	return q.waiting, true
}

// run waits out REPO's running redraw, then runs MINE, its waiting one.
func (s *sharedRedraws) run(ctx context.Context, repo wsm.RepoKey, mine *redraw, draw func(context.Context) error) error {
	s.mu.Lock()
	q := s.queues[repo]
	for q.running != nil {
		before := q.running
		s.mu.Unlock()
		<-before.done
		s.mu.Lock()
	}
	// FROM HERE A NEW CALLER OPENS THE NEXT REDRAW: this one may read the
	// store before that caller's write.
	q.running, q.waiting = mine, nil
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		q.running = nil
		s.mu.Unlock()
		close(mine.done)
	}()
	mine.err = draw(ctx)
	mine.cut = standdown.CutShort(ctx, mine.err)
	return mine.err
}

// republishQueue has REPO's queue redrawn (redrawQueue) from the store as it
// stands no earlier than this call, sharing one redraw with every other caller
// waiting for it.
func (o *orchestrator) republishQueue(ctx context.Context, repo wsm.RepoKey) error {
	return o.redraws.do(ctx, repo, func(ctx context.Context) error { return o.redrawQueue(ctx, repo) })
}
