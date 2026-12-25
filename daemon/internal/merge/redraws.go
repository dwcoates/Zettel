package merge

import (
	"context"
	"errors"
	"sync"

	"zettel/daemon/internal/dlog"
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
	// opened counts the redraws running or waiting, over every queue.
	opened int
	// stopped is set by the daemon's exit (stop): no redraw opens after it.
	stopped bool
	// idle closes when the last redraw opened before the stop ends.
	idle chan struct{}
}

// errRedrawsStopped is the answer to a redraw the daemon's exit stopped: one
// asked for after the stop, one waiting at it, and one it cut while it drew.
var errRedrawsStopped = errors.New("merge: the daemon is exiting; it redraws no queue")

// stop has no redraw open from here, for the daemon's exit, and answers the
// channel that closes once those opened before it have ended, nil for none. The
// drain waits on it before the state client closes, because a redraw reads the
// store and writes the feed's durable rows (2026-12-24: a redraw outlived the
// drain and read a closed database).
//
// IT CUTS THE REDRAW RUNNING AND DRAWS NONE THAT WAITS. A redraw's length grows
// with its queue, so no bound of the exit's could wait one out (2026-12-25: a
// redraw of some ninety merges outlived the drain's two seconds), and nothing
// is lost: the next daemon draws the whole queue from the same store.
func (s *sharedRedraws) stop() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	for _, q := range s.queues {
		if q.running != nil {
			q.running.end(errRedrawsStopped)
		}
	}
	if s.opened == 0 {
		return nil
	}
	if s.idle == nil {
		s.idle = make(chan struct{})
	}
	return s.idle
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
	// end ends the context the redraw draws under, set as it starts running.
	end context.CancelCauseFunc
}

// do answers once a redraw of REPO that started after the call has ended,
// with its error. The caller that opens the waiting redraw runs DRAW itself,
// under its own context; the callers after it, until DRAW starts, share it.
func (s *sharedRedraws) do(ctx context.Context, repo wsm.RepoKey, draw func(context.Context) error) error {
	shared, mine := s.join(repo)
	if shared == nil {
		return errRedrawsStopped
	}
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
// whether the caller opened it and so runs it. It answers nil once the daemon's
// exit stopped the redraws and none waits.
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
	if s.stopped {
		return nil, false
	}
	s.opened++
	q.waiting = &redraw{done: make(chan struct{})}
	return q.waiting, true
}

// run waits out REPO's running redraw, then runs MINE, its waiting one, unless
// the daemon's exit stopped the redraws first.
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
	drawing, end := context.WithCancelCause(ctx)
	mine.end = end
	stopped := s.stopped
	s.mu.Unlock()
	defer end(nil)
	defer func() {
		s.mu.Lock()
		q.running = nil
		s.opened--
		if s.opened == 0 && s.idle != nil {
			close(s.idle)
			s.idle = nil
		}
		s.mu.Unlock()
		close(mine.done)
	}()
	if stopped {
		mine.err = errRedrawsStopped
		return mine.err
	}
	mine.err = draw(drawing)
	// ONLY THE CUT ITSELF IS THE EXIT'S: a draw that failed on anything else
	// as it was cut answers its own failure.
	if cutUnder(drawing, mine.err) && errors.Is(context.Cause(drawing), errRedrawsStopped) {
		mine.err = errRedrawsStopped
		return mine.err
	}
	mine.cut = standdown.CutShort(ctx, mine.err)
	return mine.err
}

// republishQueue has REPO's queue redrawn (redrawQueue) from the store as it
// stands no earlier than this call, sharing one redraw with every other caller
// waiting for it. An exiting daemon draws nothing more: its successor draws the
// queue from the same store.
func (o *orchestrator) republishQueue(ctx context.Context, repo wsm.RepoKey) error {
	err := o.redraws.do(ctx, repo, func(ctx context.Context) error { return o.redrawQueue(ctx, repo) })
	if errors.Is(err, errRedrawsStopped) {
		o.deps.Log.Global().Info("daemon.merge.queue", "the daemon is exiting; the queue is not redrawn here, and the next daemon draws it", dlog.Context{"repo": string(repo)})
		return nil
	}
	return err
}
