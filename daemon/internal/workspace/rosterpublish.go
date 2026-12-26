package workspace

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/standdown"
)

// rosterPublishes runs the whole-registry publishes ONE AT A TIME, and serves
// every publish that waits its turn with ONE read, begun after all of them
// asked.
//
// A PUBLISH IS A STATEMENT THAT SOMETHING CHANGED, and any read begun after it
// carries that change, so publishes that wait together need one read between
// them. Each used to read the registry for itself (15-230ms with 86 tabs, on
// the state database's one connection), so workspaces created together queued
// behind each other's reads.
//
// ONE AT A TIME IS ALSO WHAT ORDERS THEM: a read is installed before the next
// one begins, so an older registry can never replace a newer one on the
// roster.
type rosterPublishes struct {
	// turn holds one token while a publish reads and installs. It is a channel
	// so that waiting for it ends with the waiter's context.
	turn chan struct{}
	// mu guards waiting, the publish whose read has not begun, which every
	// publish asked meanwhile joins; nil when none waits.
	mu      sync.Mutex
	waiting *rosterPublish
}

func newRosterPublishes() *rosterPublishes {
	return &rosterPublishes{turn: make(chan struct{}, 1)}
}

// errPublishWaitEnded is a publish whose caller's context ended before a read
// for it began, or before the read it waited beside ended.
var errPublishWaitEnded = errors.New("the caller went away while it waited for the roster's publish")

// rosterPublish is one read of the registry, and what became of it. Its fields
// are written before done is closed and only read after.
type rosterPublish struct {
	done chan struct{}
	reg  sidebarapi.Registry
	err  error
	// abandoned says the caller that was to read went away, so the ones that
	// joined it were served nothing and ask again.
	abandoned bool
	// panicked is what the install panicked with (a roster invariant), which
	// every publish it was to serve panics with too, as each did when it
	// installed for itself.
	panicked any
}

// publish answers the registry RUN read and installed, in a run begun after
// publish was called: this caller's own, or the one of a publish it waited
// beside, which SHARED says. A run's failure is every caller's it served; CTX
// ending ends only this caller's wait.
func (p *rosterPublishes) publish(ctx context.Context, run func() (sidebarapi.Registry, error)) (reg sidebarapi.Registry, shared bool, err error) {
	for {
		publish, leads := p.join()
		if leads {
			reg, err := p.lead(ctx, publish, run)
			return reg, false, err
		}
		select {
		case <-publish.done:
		case <-ctx.Done():
			return sidebarapi.Registry{}, true, fmt.Errorf("%w: %w", errPublishWaitEnded, ctx.Err())
		}
		if publish.panicked != nil {
			panic(publish.panicked)
		}
		if !publish.abandoned {
			return publish.reg, true, publish.err
		}
	}
}

// join answers the publish that waits its turn, and whether the caller is the
// one to run it: the first to ask since the last read began.
func (p *rosterPublishes) join() (publish *rosterPublish, leads bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waiting == nil {
		p.waiting = &rosterPublish{done: make(chan struct{})}
		return p.waiting, true
	}
	return p.waiting, false
}

// begin closes the waiting publish to joiners: its read begins now, or its
// caller went away.
func (p *rosterPublishes) begin() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waiting = nil
}

// lead waits for PUBLISH's turn and runs it, for every caller that joined it.
func (p *rosterPublishes) lead(ctx context.Context, publish *rosterPublish, run func() (sidebarapi.Registry, error)) (sidebarapi.Registry, error) {
	defer close(publish.done)
	select {
	case p.turn <- struct{}{}:
	case <-ctx.Done():
		p.begin()
		publish.abandoned = true
		return sidebarapi.Registry{}, fmt.Errorf("%w: %w", errPublishWaitEnded, ctx.Err())
	}
	defer func() { <-p.turn }()
	p.begin()
	defer func() {
		if r := recover(); r != nil {
			publish.panicked = r
			panic(r)
		}
	}()
	publish.reg, publish.err = run()
	publish.abandoned = standdown.CutShort(ctx, publish.err)
	return publish.reg, publish.err
}

// republishRegistry re-renders the roster from WSM. Every verb that changes a
// durable registry fact calls it, which is what keeps the roster from needing
// its own copy of the registry. A read that fails was recorded by
// readRegistry and installs nothing.
func (v *verbs) republishRegistry(ctx context.Context, log dlog.Logger, operation string) {
	_ = v.publishRoster(ctx, log, operation)
}

// RepublishRoster implements Verbs: republishRegistry, answering the read's
// failure, which readRegistry recorded.
func (v *verbs) RepublishRoster(ctx context.Context, cause string) error {
	return v.publishRoster(ctx, v.deps.Log.Global().With(dlog.Context{"changed": cause}), opRepublishRoster)
}

// opRepublishRoster is RepublishRoster's operation.
const opRepublishRoster = "daemon.workspace.republish_roster"

// publishRoster installs the registry (installRegistry), in a run shared with
// every publish that waits with it (rosterPublishes), and records that it
// did, with how long the caller waited and whether another's read served it.
func (v *verbs) publishRoster(ctx context.Context, log dlog.Logger, operation string) error {
	from := v.now()
	reg, shared, err := v.publishes.publish(ctx, func() (sidebarapi.Registry, error) {
		return v.installRegistry(ctx, log, operation, v.deps.Sidebar.SetRegistry)
	})
	if errors.Is(err, errPublishWaitEnded) {
		log.Info(operation, "the roster was not republished for this caller: its context ended while it waited its turn", dlog.Context{"cause": err.Error()})
	}
	if err != nil {
		return err
	}
	logRepublished(log.With(dlog.Context{"took_ms": v.now().Sub(from).Milliseconds(), "shared": shared}), operation, reg)
	return nil
}

// logRepublished records a registry republish.
//
// THE ROSTER REPUBLISH STANDS AT INFO. Every verb that reaches here has just
// changed the roster clients read — a select above all, whose switch otherwise
// left no trace in an info-level log. It is one concise line per discrete
// roster mutation, never a per-frame push, so it informs without spamming.
func logRepublished(log dlog.Logger, operation string, reg sidebarapi.Registry) {
	log.Info(operation, "republished the roster registry", dlog.Context{
		"workspaces": len(reg.Workspaces), "repositories": len(reg.Repositories), "subsections": len(reg.Subsections),
		"tasks": len(reg.Tasks), "sessions": len(reg.Sessions),
	})
}
