package merge

import (
	"context"
	"sync"
)

// coalescer runs one kind of background work per key: ONE RUN AT A TIME, and
// every request that arrives while one runs is folded into ONE more run that
// starts after it. A run reads what it works on when it starts, so the run a
// request folds into always works on what stood when the request was made, or
// later. The zero value is ready.
type coalescer[K comparable] struct {
	mu sync.Mutex
	// refusing is set by refuse: no request is taken after it.
	refusing bool
	workers  map[K]*coalescedWorker
}

// coalescedWorker is the goroutine working one key off, for as long as runs
// are owed.
type coalescedWorker struct {
	// owed is the run that has not started, closed when it ends; nil when
	// none is owed.
	owed chan struct{}
	// carried are the ended runs that asked for another: closed with the next
	// run that asks for none, so no request is answered while its work is
	// still owed.
	carried []chan struct{}
	// idle is closed when the worker ends.
	idle chan struct{}
	ctx  context.Context
	cut  context.CancelFunc
}

// request asks for a run of KEY and answers a channel closed when a run that
// STARTED AFTER this call has ended (or was dropped by cut), and any further
// run it asked for with it, or false when requests are refused. RUN answers
// whether it must run once more. SPAWN
// starts a worker on a goroutine of its caller's own accounting.
func (c *coalescer[K]) request(key K, spawn func(work func()), run func(context.Context) (again bool)) (<-chan struct{}, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.refusing {
		return nil, false
	}
	if w, working := c.workers[key]; working {
		if w.owed == nil {
			w.owed = make(chan struct{})
		}
		return w.owed, true
	}
	w := &coalescedWorker{owed: make(chan struct{}), idle: make(chan struct{})}
	w.ctx, w.cut = context.WithCancel(context.Background())
	if c.workers == nil {
		c.workers = map[K]*coalescedWorker{}
	}
	c.workers[key] = w
	owed := w.owed
	spawn(func() { c.work(key, w, run) })
	return owed, true
}

// work runs KEY's owed runs until none is owed. The worker is forgotten in the
// same critical section that finds nothing owed, so no request is left behind.
func (c *coalescer[K]) work(key K, w *coalescedWorker, run func(context.Context) bool) {
	defer w.cut()
	for {
		c.mu.Lock()
		ran := w.owed
		w.owed = nil
		if ran == nil {
			delete(c.workers, key)
			close(w.idle)
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		again := run(w.ctx)
		c.mu.Lock()
		var ended []chan struct{}
		switch {
		case !again || w.ctx.Err() != nil:
			ended, w.carried = append(w.carried, ran), nil
		case w.owed == nil:
			w.owed = ran
		default:
			w.carried = append(w.carried, ran)
		}
		c.mu.Unlock()
		for _, done := range ended {
			close(done)
		}
	}
}

// refuse takes no request from here on and answers, for each key being worked
// on, the channel closed when its worker ends. The runs already asked for
// still run.
func (c *coalescer[K]) refuse() []<-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refusing = true
	idle := make([]<-chan struct{}, 0, len(c.workers))
	for _, w := range c.workers {
		idle = append(idle, w.idle)
	}
	return idle
}

// cut ends the context of every run under way and drops the runs that have
// not started.
func (c *coalescer[K]) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, w := range c.workers {
		w.cut()
		if w.owed != nil {
			close(w.owed)
			w.owed = nil
		}
		for _, done := range w.carried {
			close(done)
		}
		w.carried = nil
	}
}
