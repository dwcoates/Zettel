package feed

import (
	"context"
	"fmt"
	"sync"
	"time"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/state/promptstate"
)

// A WORKSPACE IS PRIMED BEFORE THE MUTEX IS TAKEN FOR IT (storework.go). The
// facts the feed loads once per workspace, and per process, are read here,
// off the resolver's mutex: its log sink (through the registry), its durable
// rows, its three answered turn sets, its open turns, and the pull requests
// its text named.
// Under the mutex they are only installed: logger, state and knownPulls take
// them from the primed entry, and a workspace first needed under the mutex
// without one is an invariant violation that panics, naming it.
//
// EVERY ENTRY POINT NAMING A WORKSPACE PRIMES IT FIRST (pinned by
// TestEveryEntryPointPrimesItsWorkspace), and one naming a second workspace
// it draws in primes that one too.

// primedWorkspace is one workspace's facts as prime read them.
type primedWorkspace struct {
	// once loads the facts read only once per process; a prime that finds
	// another goroutine reading them waits for it.
	once sync.Once
	// birth is what the workspace's feed state is born from, and pulls what
	// its known pull requests are. EACH IS READ ONCE AND TAKEN BY ITS ONE
	// READER (takeBirth, takePulls): kept, the durable rows' encoded bytes
	// stood beside the rows drawn from them for the life of the process, 40
	// of 347 MB measured in a serving daemon (2026-12-24). The once writes
	// them; r.mu guards every use after it.
	birth *primedBirth
	pulls *primedPulls

	// loads serializes the workspace's page loads across the read they make
	// off r.mu (book.go loadMu). It is the workspace's one: an entry goes only
	// with the workspace's release, after which no load is given one.
	loads sync.Mutex

	// mu guards the logger, which is resolved again by every prime until it
	// resolves for good (a cancelled registry read is retried).
	mu        sync.Mutex
	log       dlog.Logger
	logCached bool
}

// primedBirth is the facts a workspace's feed state is restored from as it is
// born (state).
type primedBirth struct {
	// THE DURABLE ROWS ARE DECODED HERE TOO, off the mutex (readBack): placing
	// them is all a birth does under it. durableRead and durableDecode are how
	// long each took.
	durable       []restoredRow
	durableErr    error
	durableRead   time.Duration
	durableDecode time.Duration
	turnSets      map[string]primedTurnSet
	// openTurns are the workspace's turns open when it was primed, as the
	// prompt queue recorded them; openTurnsErr is that read's failure.
	openTurns    []promptstate.Turn
	openTurnsErr error
}

// primedPulls is the pull requests the workspace's text named, as prime read
// them, and how long the read took.
type primedPulls struct {
	refs []pullrefs.Ref
	err  error
	read time.Duration
}

// takeBirth hands the facts WS's state is born from to that birth, and keeps
// none of them. A SECOND TAKER PANICS: an emptied entry would read as a
// workspace that has no durable rows, no answered turns and no open turns,
// and prime never reads them again. Called with r.mu held.
func (p *primedWorkspace) takeBirth(ws ids.WorkspaceID) *primedBirth {
	return takeOnce(&p.birth, ws, "the facts its feed state is born from")
}

// takePulls is takeBirth for the facts WS's known pull requests start from.
func (p *primedWorkspace) takePulls(ws ids.WorkspaceID) *primedPulls {
	return takeOnce(&p.pulls, ws, "the pull requests its text named")
}

// takeOnce empties FACTS, a field of WS's primed entry, and answers what it
// held. Taken already, it panics naming WHAT.
func takeOnce[T any](facts **T, ws ids.WorkspaceID, what string) *T {
	taken := *facts
	if taken == nil {
		panic(fmt.Sprintf("feed: workspace %s was asked again for %s; prime reads them once and their one reader took them (prime.go)", ws, what))
	}
	*facts = nil
	return taken
}

// primedTurnSet is one answered turn set as prime read it.
type primedTurnSet struct {
	turns []ids.TurnID
	err   error
}

// The answered turn sets' names in primedBirth.turnSets.
const (
	turnSetRolledBack  = "rolled_back"
	turnSetSignedIn    = "signed_in"
	turnSetReconnected = "reconnected"
)

// prime reads every one of WORKSPACES' once-per-process facts not read yet,
// off the resolver's mutex. It is called with the mutex NOT held (the feed
// test harness's store guard fails a prime made under it). A RELEASED
// WORKSPACE IS NOT PRIMED: nothing is read for it (release.go).
func (r *resolver) prime(workspaces ...ids.WorkspaceID) {
	for _, ws := range workspaces {
		if ws == "" {
			continue
		}
		entry, ok := r.primedEntry(ws)
		if !ok {
			continue
		}
		entry.once.Do(func() { r.readPrimed(ws, entry) })
		r.primeLogger(ws, entry)
		// ITS OWN NAME, which a row in another workspace draws (names.go),
		// read until a read answers it.
		r.ensureName(ws)
	}
}

// primedEntry answers WS's primed entry, creating it empty, and false for a
// released workspace, which has none.
//
// NO ENTRY OUTLIVES A RELEASE, whichever way the two run: the release marks
// the workspace and then deletes its entry, and this stores an entry and then
// reads the mark. An entry stored before the delete is deleted by it; one
// stored after the delete was stored after the mark, so it is taken back here.
func (r *resolver) primedEntry(ws ids.WorkspaceID) (*primedWorkspace, bool) {
	entry, _ := r.primes.LoadOrStore(ws, &primedWorkspace{})
	if r.isReleased(ws) {
		r.primes.CompareAndDelete(ws, entry)
		return nil, false
	}
	return entry.(*primedWorkspace), true
}

// primedFor answers WS's primed entry for a use under the mutex. A workspace
// needed unprimed panics: its facts would otherwise be read from the state
// database under the mutex every workspace's feed shares.
func (r *resolver) primedFor(ws ids.WorkspaceID) *primedWorkspace {
	if loaded, ok := r.primes.Load(ws); ok {
		entry := loaded.(*primedWorkspace)
		entry.mu.Lock()
		resolved := entry.log != nil
		entry.mu.Unlock()
		if resolved {
			return entry
		}
	}
	panic(fmt.Sprintf("feed: workspace %s was needed by the resolver without being primed; every entry point naming a workspace primes it first (prime.go)", ws))
}

// readPrimed reads WS's once-per-process facts into ENTRY.
func (r *resolver) readPrimed(ws ids.WorkspaceID, entry *primedWorkspace) {
	ctx := context.Background()
	birth := &primedBirth{turnSets: map[string]primedTurnSet{}}
	entry.birth, entry.pulls = birth, r.readPulls(ctx, ws)
	if r.deps.DurableRows != nil {
		asked := r.deps.Now()
		stored, err := r.deps.DurableRows.DurableFeedRows(ctx, ws)
		read := r.deps.Now()
		birth.durable, birth.durableErr = r.readBack(stored), err
		birth.durableRead, birth.durableDecode = read.Sub(asked), r.deps.Now().Sub(read)
	}
	for name, store := range map[string]func(context.Context, ids.WorkspaceID) ([]ids.TurnID, error){
		turnSetRolledBack:  r.turnSetLoad(turnSetRolledBack),
		turnSetSignedIn:    r.turnSetLoad(turnSetSignedIn),
		turnSetReconnected: r.turnSetLoad(turnSetReconnected),
	} {
		if store == nil {
			continue
		}
		turns, err := store(ctx, ws)
		birth.turnSets[name] = primedTurnSet{turns: turns, err: err}
	}
	if r.deps.OpenTurns != nil {
		birth.openTurns, birth.openTurnsErr = r.deps.OpenTurns(ctx, ws)
		// THE SENDERS THE OPEN TURNS RECORDED ARE NAMED NOW, off the mutex
		// (names.go), since their prompts may be drawn under it.
		for _, t := range birth.openTurns {
			if t.SentBy != nil {
				r.readNames(*t.SentBy)
			}
		}
	}
}

// readPulls reads the pull requests WS's text named, off the resolver's mutex.
func (r *resolver) readPulls(ctx context.Context, ws ids.WorkspaceID) *primedPulls {
	pulls := &primedPulls{}
	if r.deps.PullReferences != nil {
		asked := r.deps.Now()
		pulls.refs, pulls.err = r.deps.PullReferences.PullReferences(ctx, ws)
		pulls.read = r.deps.Now().Sub(asked)
	}
	return pulls
}

// turnSetLoad answers the load of the turn set NAME, nil when its store is
// not wired.
func (r *resolver) turnSetLoad(name string) func(context.Context, ids.WorkspaceID) ([]ids.TurnID, error) {
	switch name {
	case turnSetRolledBack:
		if r.deps.RolledBack != nil {
			return r.deps.RolledBack.RolledBackTurns
		}
	case turnSetSignedIn:
		if r.deps.SignedIn != nil {
			return r.deps.SignedIn.SignedInTurns
		}
	case turnSetReconnected:
		if r.deps.Reconnected != nil {
			return r.deps.Reconnected.ReconnectedTurns
		}
	}
	return nil
}

// primeLogger resolves WS's durable logger into ENTRY unless it resolved for
// good already. Failing to resolve the workspace is an INVARIANT VIOLATION,
// recorded once at ERROR against the global surface — the record is about
// the resolution failing, not about the workspace, which is why it is the one
// thing that may be global.
func (r *resolver) primeLogger(ws ids.WorkspaceID, entry *primedWorkspace) {
	entry.mu.Lock()
	cached := entry.logCached
	entry.mu.Unlock()
	if cached {
		return
	}
	log, keep := r.resolveLogger(ws)
	entry.mu.Lock()
	defer entry.mu.Unlock()
	if entry.logCached {
		return
	}
	entry.log, entry.logCached = log, keep
}

// resolveLogger reads WS's log sink through the registry and opens it,
// answering whether the answer is kept for the process's life.
func (r *resolver) resolveLogger(ws ids.WorkspaceID) (dlog.Logger, bool) {
	global := r.deps.Log.Global()
	dir, err := r.deps.WorkspaceDir(ws)
	if err != nil {
		if ctxend.Is(err) {
			// THE DAEMON IS GOING AWAY, and the workspace lookup runs under
			// the daemon's own context. A cancelled read is that shutdown, not
			// an unresolvable workspace: it is recorded at INFO, and the global
			// fallback is NOT kept, so a resolver that outlives the
			// cancellation still routes the workspace's records to its own
			// sink, resolved again by the next prime, rather than to the
			// global one forever.
			global.Info("daemon.feed.workspace_lookup_cancelled",
				"a workspace's log sink was not resolved; the daemon's context was cancelled",
				dlog.Context{dlog.KeyWorkspaceID: string(ws), "cause": err.Error()})
			return global, false
		}
		global.Error("daemon.feed.workspace_unresolved",
			"the feed resolver could not resolve a workspace's log sink; its records are unroutable",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "cause": err.Error()})
		return global, true
	}
	// A WORKSPACE WHOSE DIRECTORY IS GONE IS ORDINARY, not a broken sink: its
	// feed is still rendered (2026-11-18: a closed workspace's boot restore
	// recorded an ERROR that the footer then teed onto a strip it never
	// bound), and its records go to the central sink (dlog.WorkspaceUnlessGone).
	l, _, err := dlog.WorkspaceUnlessGone(r.deps.Log, dir)
	if err != nil {
		global.Error("daemon.feed.workspace_sink_unavailable",
			"the feed resolver could not open a workspace's log sink; its records are unroutable",
			dlog.Context{dlog.KeyWorkspaceID: string(ws), "dir": dir, "cause": err.Error()})
		return global, true
	}
	return l.With(dlog.Context{dlog.KeyWorkspaceID: string(ws)}), true
}
