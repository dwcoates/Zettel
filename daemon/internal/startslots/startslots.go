// Package startslots is the daemon-wide cap on vendor starts in flight, shared
// by the fleet's bring-ups and the bounce registry's shim restarts.
//
// A DAEMON-WIDE CAP ON VENDOR STARTS IN FLIGHT (2026-10-12). Every bring-up's
// start runs the vendor, the heaviest process a workspace spawns, and after a
// bounce every workspace starts at once: thirty Claude processes starting
// together on a loaded host each took longer than the shim's 3s liveness
// bound, so each was killed, retried every few seconds on the backoff and
// killed again, and the retries themselves kept the host saturated. With a few
// starts in flight at a time, each start gets the processor it needs to answer,
// and the rest wait their turn.
//
// A SHIM RESTART WAITS IN LINE TO RESTART, NOT TO START (owner ruling,
// 2026-10-17). The cap once covered only the resume's vendor start, which runs
// AFTER the old shim was stood down, so a deploy stood every workspace's shim
// down at once and left them all session-less while they queued for a start
// (22:19:51: thirty shims down in a second, 130 failed starts, two minutes of
// vendor faults). A restart now takes its slot BEFORE anything is stood down
// and keeps it for the whole replacement; the workspace keeps serving on its
// old shim while it waits. The slot is held BY WORKSPACE, so the restart's own
// resume, which asks again, is answered from the slot its restart holds.
//
// A START THAT ONLY WAITS ON THE NETWORK STEPS ASIDE (2026-12-24). A resume that
// compacts first has a model write the summary, 10 to 24 seconds in which its
// vendor process does nothing but wait for an answer; four such resumes at a
// boot held every slot and kept every other workspace waiting on them. The
// holder steps aside once its summarizer's process is up (StepAside) and takes
// its slot back before its next summary or its own session starts (StepBack). A
// conversation too long for one summarizer call is read in parts, and the
// processes of its later parts start outside the slot. Stepping
// aside moves the slot, never the ownership: whoever took it still releases it
// once, and a release while aside gives back nothing, so no order of failure,
// cancellation and release can leak a slot or free one twice.
//
// THE LINE IS FIRST COME, FIRST SERVED. A released slot is handed to the
// longest waiter, a blocked start or a restart's callback alike. The holders
// stepping back stand AHEAD of them, in the order they asked: they already
// waited their turn, and a restart's workspace has no session until it is done.
package startslots

import (
	"context"
	"runtime"
	"slices"
	"sync"

	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/inflight"
)

// DefaultSize is how many vendor starts run at once: a quarter of the
// processors, at least two.
func DefaultSize() int {
	if n := runtime.NumCPU() / 4; n > 2 {
		return n
	}
	return 2
}

// Release gives a slot back. Calling it more than once is a no-op.
type Release func()

// waiter is one place in line: a blocked Acquire (granted is closed when the
// slot is its), a Notify callback (handed the slot it now owns), or a holder
// stepping back (back is its hold, and granted is closed when the slot is its
// again or its owner released the hold meanwhile).
type waiter struct {
	ws      ids.WorkspaceID
	granted chan struct{}
	notify  func(Release)
	back    *hold
	// taken is the hold a blocked Acquire was granted, set before granted
	// closes.
	taken *hold
}

// hold is one taking of a slot, from its grant to its one release. ASIDE, it
// occupies no slot.
type hold struct {
	ws    ids.WorkspaceID
	aside bool
}

// Pool is the cap: a fixed number of slots, each held by one workspace.
type Pool struct {
	mu    sync.Mutex
	size  int
	holds map[ids.WorkspaceID][]*hold
	// held counts the slots occupied: every hold not aside.
	held int
	line []*waiter
	// lined, when set, is told each time a waiter joins the line: a suite's
	// synchronization point, never set in production.
	lined func()
}

// New answers a pool of size slots, at least one.
func New(size int) *Pool {
	if size < 1 {
		size = 1
	}
	return &Pool{size: size, holds: map[ids.WorkspaceID][]*hold{}}
}

// Size answers how many slots the pool has.
func (p *Pool) Size() int { return p.size }

// Holds reports whether ws holds a slot now; one stepped aside does not.
func (p *Pool) Holds(ws ids.WorkspaceID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.occupiesLocked(ws)
}

// TryAcquire takes a slot for ws when one is free and nobody waits ahead,
// without waiting. A workspace that already holds one is answered a no-op
// release: its slot covers this ask too. One that has only stepped aside takes
// a slot of the asker's own, so a restart that ends the start it finds waiting
// still holds a slot once that start has released its hold.
func (p *Pool) TryAcquire(ws ids.WorkspaceID) (Release, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.occupiesLocked(ws) {
		return func() {}, true
	}
	if p.held >= p.size || len(p.line) > 0 {
		return nil, false
	}
	return p.takeLocked(ws), true
}

// Acquire takes a slot for ws, waiting in line for one, and answers its
// release; it answers the context's cause when the context ends first. A
// workspace that already holds one is answered a no-op release, at once or,
// when it had stepped aside, as soon as it has stepped back.
func (p *Pool) Acquire(ctx context.Context, ws ids.WorkspaceID) (Release, error) {
	if err := p.StepBack(ctx, ws); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if p.occupiesLocked(ws) {
		p.mu.Unlock()
		return func() {}, nil
	}
	if p.held < p.size && len(p.line) == 0 {
		release := p.takeLocked(ws)
		p.mu.Unlock()
		return release, nil
	}
	w := &waiter{ws: ws, granted: make(chan struct{})}
	p.line = append(p.line, w)
	lined := p.lined
	p.mu.Unlock()
	if lined != nil {
		lined()
	}
	select {
	case <-w.granted:
		return p.releaser(w.taken), nil
	case <-ctx.Done():
		p.mu.Lock()
		if p.dropLocked(w) {
			p.mu.Unlock()
			return nil, context.Cause(ctx)
		}
		p.mu.Unlock()
		// THE SLOT WAS GRANTED AS THE CONTEXT ENDED: it is ours, so it is
		// handed on rather than leaked.
		p.releaser(w.taken)()
		return nil, context.Cause(ctx)
	}
}

// StepAside gives up the slot ws holds, without ending the hold: the holder is
// about to wait on something that needs no processor. It answers whether ws
// occupied a slot. The holder steps back before its next summary or its own
// session starts (StepBack, or its next Acquire).
func (p *Pool) StepAside(ws ids.WorkspaceID) bool {
	p.mu.Lock()
	stepped := 0
	for _, h := range p.holds[ws] {
		if !h.aside {
			h.aside = true
			stepped++
		}
	}
	p.mu.Unlock()
	for range stepped {
		p.vacate()
	}
	return stepped > 0
}

// StepBack takes back the slot ws stepped aside from, ahead of every start and
// restart in line, and answers nil once it occupies one; it answers the context's cause
// when the context ends first, which leaves ws aside. A workspace that is not
// aside is answered at once, as is one whose hold is released while it waits.
func (p *Pool) StepBack(ctx context.Context, ws ids.WorkspaceID) error {
	p.mu.Lock()
	h := p.asideLocked(ws)
	if h == nil || p.occupiesLocked(ws) {
		p.mu.Unlock()
		return nil
	}
	if p.held < p.size {
		h.aside = false
		p.held++
		p.mu.Unlock()
		return nil
	}
	w := &waiter{ws: ws, granted: make(chan struct{}), back: h}
	// BEHIND THE HOLDERS ALREADY STEPPING BACK, ahead of everybody else, so
	// they are served in the order they asked.
	at := slices.IndexFunc(p.line, func(in *waiter) bool { return in.back == nil })
	if at < 0 {
		at = len(p.line)
	}
	p.line = slices.Insert(p.line, at, w)
	lined := p.lined
	p.mu.Unlock()
	if lined != nil {
		lined()
	}
	select {
	case <-w.granted:
		return nil
	case <-ctx.Done():
		// A SLOT GRANTED AS THE CONTEXT ENDED stays with the hold, whose
		// owner releases it.
		p.mu.Lock()
		p.dropLocked(w)
		p.mu.Unlock()
		return context.Cause(ctx)
	}
}

// Notify puts ws in line and calls fn, off the pool's lock and on its own
// goroutine, with the slot it now holds once its turn comes. fn owns that
// slot and must release it, even when it no longer wants it. A workspace
// already in line by Notify is not put in line twice; Notify answers whether
// it was put in line now.
func (p *Pool) Notify(ws ids.WorkspaceID, fn func(Release)) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range p.line {
		if w.ws == ws && w.notify != nil {
			return false
		}
	}
	// A SLOT FREE WITH NOBODY AHEAD is this caller's turn already: it is
	// handed over exactly as a released one would be, so no ask is ever left
	// waiting on a release that is not coming.
	if p.held < p.size && len(p.line) == 0 {
		release := p.takeLocked(ws)
		inflight.Go(func() { fn(release) })
		return true
	}
	p.line = append(p.line, &waiter{ws: ws, notify: fn})
	return true
}

// Withdraw takes ws's Notify place out of the line, if it has one, and
// answers whether it did.
func (p *Pool) Withdraw(ws ids.WorkspaceID) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, w := range p.line {
		if w.ws == ws && w.notify != nil {
			return p.dropLocked(w)
		}
	}
	return false
}

// Waiting answers how many are in line.
func (p *Pool) Waiting() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.line)
}

// occupiesLocked reports whether a hold of ws occupies a slot.
func (p *Pool) occupiesLocked(ws ids.WorkspaceID) bool {
	return slices.ContainsFunc(p.holds[ws], func(h *hold) bool { return !h.aside })
}

// asideLocked answers a hold of ws that stepped aside, nil when none did.
func (p *Pool) asideLocked(ws ids.WorkspaceID) *hold {
	for _, h := range p.holds[ws] {
		if h.aside {
			return h
		}
	}
	return nil
}

func (p *Pool) takeLocked(ws ids.WorkspaceID) Release {
	p.held++
	return p.releaser(p.holdLocked(ws))
}

// holdLocked records a new hold of ws on a slot already counted.
func (p *Pool) holdLocked(ws ids.WorkspaceID) *hold {
	h := &hold{ws: ws}
	p.holds[ws] = append(p.holds[ws], h)
	return h
}

// releaser answers the one release of h.
func (p *Pool) releaser(h *hold) Release {
	var once sync.Once
	return func() { once.Do(func() { p.release(h) }) }
}

// release ends h, and gives its slot back unless it had stepped aside. A
// StepBack still waiting for h is answered: there is nothing left to take back.
func (p *Pool) release(h *hold) {
	p.mu.Lock()
	kept := slices.DeleteFunc(p.holds[h.ws], func(in *hold) bool { return in == h })
	if len(kept) == 0 {
		delete(p.holds, h.ws)
	} else {
		p.holds[h.ws] = kept
	}
	if h.aside {
		p.answerBackLocked(h)
		p.mu.Unlock()
		return
	}
	p.mu.Unlock()
	p.vacate()
}

// answerBackLocked answers every StepBack still in line for h, which needs no
// slot of its own any more.
func (p *Pool) answerBackLocked(h *hold) {
	for _, w := range slices.Clone(p.line) {
		if w.back == h {
			p.dropLocked(w)
			close(w.granted)
		}
	}
}

// vacate frees one occupied slot and hands it to the front of the line.
func (p *Pool) vacate() {
	p.mu.Lock()
	p.held--
	if len(p.line) == 0 {
		p.mu.Unlock()
		return
	}
	next := p.line[0]
	p.line = p.line[1:]
	p.held++
	if next.back != nil {
		next.back.aside = false
		close(next.granted)
		// ONE HOLD OCCUPIES ONE SLOT, however many asks wait to bring it back:
		// each is answered by this one, or a later grant would count it twice.
		p.answerBackLocked(next.back)
		p.mu.Unlock()
		return
	}
	taken := p.holdLocked(next.ws)
	next.taken = taken
	p.mu.Unlock()
	if next.notify != nil {
		release := p.releaser(taken)
		inflight.Go(func() { next.notify(release) })
		return
	}
	close(next.granted)
}

// dropLocked removes w from the line, answering whether it was still in it.
func (p *Pool) dropLocked(w *waiter) bool {
	for i, in := range p.line {
		if in == w {
			p.line = append(p.line[:i], p.line[i+1:]...)
			return true
		}
	}
	return false
}
