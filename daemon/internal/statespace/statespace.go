// Package statespace keeps the state database's file small. It decides WHEN the
// store compacts the file, gives free pages back and empties an overgrown log;
// what each does to the file is wsm's (wsm/compaction.go).
//
// THE COMPACTION HOLDS EVERY WRITE OF THE DAEMON FOR SECONDS, so it runs once,
// when nobody would notice, and waits for as long as that takes: it is never
// forced. Every condition below stands alone against it.
//
//   - THE FILE NEEDS IT: it does not vacuum incrementally. The compaction turns
//     that on and the file remembers it, so this is once per file and never once
//     per boot. A file that has it gives any free space back in short steps.
//   - THIS DAEMON IS ALONE ON THE FILE (wsm.DB.Alone): an older one waits 5 s for
//     a locked file and then fails.
//   - THE STORED ROWS HAVE BEEN MOVED (wsm.DB.StoredRowMoves): until then most of
//     the live data is about to go. A row the move had to refuse stays as it is,
//     and is waited for no longer.
//   - THERE IS ROOM: SQLite writes the new contents twice, to a temporary file and
//     to the log.
//   - THE MOMENT IS QUIET: no prompt is being sent, no session starts, no
//     merge is landing. A merge at any other step is no reason to wait: a queue
//     is nearly always at one, and what the step writes waits and is not lost.
//   - NO ROLLOUT IS IN FLIGHT, no workspace of one is still being adopted, and
//     it holds the one rollout slot while it runs
//     (rollout.Controller.HoldRollouts), so no joining daemon meets the locked
//     file. It takes the slot only at a moment it can use at once, so a deploy
//     asked for while it waits never waits for it.
//
// A FAILURE IS NOT REPEATED. What failed is not tried again in this daemon's
// life; the next daemon tries once more.
package statespace

import (
	"context"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ratewindow"
	"zettel/daemon/internal/state/filestate"
	"zettel/logging/clock"
)

// The operations this package records under.
const (
	opCompaction = "daemon.statespace.compaction"
	opKeep       = "daemon.statespace.keep"
)

// The schedule of the looks at the file. It is a schedule, not a bound on any
// operation.
const (
	// startDelay waits out the boot's own traffic.
	startDelay = time.Minute
	// lookEvery is the pace of the looks.
	lookEvery = time.Minute
	// retryEvery is the pace while a compaction waits only for a quiet moment,
	// which can pass within seconds.
	retryEvery = 5 * time.Second
	// waitSaidEvery is how often a wait that goes on is said again.
	waitSaidEvery = 10 * time.Minute
)

// roomFactor is how many times the live data must be free on each volume the
// compaction writes to: it writes it once to a temporary file and once to the
// log, and a third of the room is left over.
const roomFactor = 3

// Store is the slice of the state client this package needs.
type Store interface {
	// Promoted is closed once the handle writes.
	Promoted() <-chan struct{}
	// Alone is closed once this daemon has stated that it is alone on the file.
	Alone() <-chan struct{}
	// StoredRowMoves answers how far this daemon's move of the stored rows has
	// come.
	StoredRowMoves() filestate.StoredRowMoves
	// FileSpace answers what the file is made of.
	FileSpace(ctx context.Context) (filestate.FileSpace, error)
	// Compact rebuilds the file.
	Compact(ctx context.Context) (before, after filestate.FileSpace, err error)
	// ReturnFreePages gives free pages back in short steps.
	ReturnFreePages(ctx context.Context) (int64, error)
	// ResetLog empties an overgrown log.
	ResetLog(ctx context.Context) (bool, error)
}

// Deps is what a Keeper is built over. Every field is required.
type Deps struct {
	DB Store
	// HoldRollouts takes the one rollout slot
	// (rollout.Controller.HoldRollouts).
	HoldRollouts func() (release func(), held bool)
	// Working names what is at work now that a wait of seconds would be noticed
	// by, "" when the moment is quiet.
	Working func() string
	// Volumes are the directories the compaction writes under: the database's
	// own, and the one SQLite keeps its temporary files in.
	Volumes []string
	// Free answers the bytes free on the volume a directory lies on.
	Free  func(dir string) (uint64, error)
	Clock clock.Clock
	Log   dlog.Logger
}

// Keeper keeps one state database small.
type Keeper struct {
	deps Deps
	// waiting admits one record of a compaction's wait per waitSaidEvery, and
	// since is when that wait began, zero while there is none.
	waiting ratewindow.Window
	since   time.Time
	// logTried is when the log was last asked to be emptied.
	logTried time.Time
	// gaveUp holds each kind of work that failed in this daemon's life.
	gaveUp map[work]bool
}

// work is one thing the keeper has the store do.
type work string

const (
	looking        work = "look at the state database's file"
	compacting     work = "compact the state database"
	returningPages work = "give its free pages back"
	resettingLog   work = "empty its write-ahead log"
)

// New builds a keeper over DEPS.
func New(deps Deps) *Keeper {
	return &Keeper{deps: deps, waiting: ratewindow.Window{Every: waitSaidEvery}, gaveUp: map[work]bool{}}
}

// Run looks at the file on its schedule until ctx ends, and answers ctx.Err().
// Only a writing daemon keeps the file, so it begins at the promotion latch.
func (k *Keeper) Run(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-k.deps.DB.Promoted():
	}
	wait := startDelay
	for !k.gaveUp[looking] {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-k.deps.Clock.After(wait):
		}
		wait = k.look(ctx)
	}
	<-ctx.Done()
	return ctx.Err()
}

// look does what the file needs now and answers how long to wait for the next
// look.
func (k *Keeper) look(ctx context.Context) time.Duration {
	space, err := k.deps.DB.FileSpace(ctx)
	if err != nil {
		k.giveUp(ctx, looking, err)
		return lookEvery
	}
	wait := lookEvery
	switch {
	case !space.Incremental && !k.gaveUp[compacting]:
		obstacle, err := k.compact(ctx, space)
		if err != nil {
			k.giveUp(ctx, compacting, err)
			return wait
		}
		if obstacle == nil {
			// The compaction emptied the log.
			k.since = time.Time{}
			return wait
		}
		wait = k.waitFor(*obstacle, space)
	case space.Incremental && space.FreeBytes() > filestate.FreeSpaceKept && !k.gaveUp[returningPages]:
		if _, err := k.deps.DB.ReturnFreePages(ctx); err != nil {
			k.giveUp(ctx, returningPages, err)
		}
	}
	// THE LOG IS EMPTIED THOUGH A COMPACTION WAITS, whose wait may be for the very
	// disk it takes, but at the ordinary pace: a reader can keep it for minutes.
	now := k.deps.Clock.Now()
	if space.LogBytes > filestate.LogBytesKept && !k.gaveUp[resettingLog] && now.Sub(k.logTried) >= lookEvery {
		k.logTried = now
		if _, err := k.deps.DB.ResetLog(ctx); err != nil {
			k.giveUp(ctx, resettingLog, err)
		}
	}
	return wait
}

// obstacle is what keeps a compaction from running now.
type obstacle struct {
	// reason says it, in the words a record gives.
	reason string
	// passing says it can end within seconds.
	passing bool
}

// compact runs the compaction unless something stands against it, which it
// answers. Nothing is held while something does.
func (k *Keeper) compact(ctx context.Context, space filestate.FileSpace) (*obstacle, error) {
	select {
	case <-k.deps.DB.Alone():
	default:
		return &obstacle{reason: "another daemon may still have the file open"}, nil
	}
	switch k.deps.DB.StoredRowMoves() {
	case filestate.StoredRowsMoving:
		return &obstacle{reason: "stored rows are still being moved to their newer form"}, nil
	case filestate.StoredRowMoveFailed:
		return &obstacle{reason: "the move of the stored rows ended early; the next daemon goes on with it"}, nil
	}
	if room, err := k.hasRoom(space); err != nil || !room {
		return &obstacle{reason: "too little disk is free"}, err
	}
	if at := k.deps.Working(); at != "" {
		return &obstacle{reason: at, passing: true}, nil
	}
	release, held := k.deps.HoldRollouts()
	if !held {
		return &obstacle{reason: "a rollout is in flight or a workspace is being adopted", passing: true}, nil
	}
	defer release()
	// THE MOMENT IS LOOKED AT AGAIN WITH THE SLOT HELD, as near to the start as a
	// look can be.
	if at := k.deps.Working(); at != "" {
		return &obstacle{reason: at, passing: true}, nil
	}
	_, _, err := k.deps.DB.Compact(ctx)
	return nil, err // recorded by the store
}

// hasRoom reports whether every volume the compaction writes to has room for
// SPACE's live data roomFactor times.
func (k *Keeper) hasRoom(space filestate.FileSpace) (bool, error) {
	needed := uint64(space.LiveBytes()) * roomFactor
	for _, dir := range k.deps.Volumes {
		free, err := k.deps.Free(dir)
		if err != nil {
			k.deps.Log.Error(opCompaction, "could not tell how much disk is free; the state database is not compacted", dlog.WithCause(dlog.Context{"dir": dir}, err))
			return false, err
		}
		if free < needed {
			return false, nil
		}
	}
	return true, nil
}

// waitFor records, at most once per waitSaidEvery, that the compaction of a file
// of SPACE waits for O to end, and answers how long to wait for the next look.
func (k *Keeper) waitFor(o obstacle, space filestate.FileSpace) time.Duration {
	now := k.deps.Clock.Now()
	if k.since.IsZero() {
		k.since = now
	}
	if admitted, _ := k.waiting.Admit(now); admitted {
		k.deps.Log.Info(opCompaction, "the state database needs one compaction, which waits for its moment", dlog.Context{
			"reason": o.reason, "waited_ms": now.Sub(k.since).Milliseconds(),
			"file_bytes": space.Bytes(), "free_bytes": space.FreeBytes(), "live_bytes": space.LiveBytes(),
		})
	}
	if o.passing {
		return retryEvery
	}
	return lookEvery
}

// giveUp stops trying W in this daemon's life after it failed for CAUSE. The
// daemon's own end is no failure.
func (k *Keeper) giveUp(ctx context.Context, w work, cause error) {
	if ctx.Err() != nil {
		return
	}
	k.gaveUp[w] = true
	// WHAT FAILED RECORDED ITS CAUSE at ERROR; this says what follows.
	k.deps.Log.Info(opKeep, "will not try this again until the daemon next starts", dlog.WithCause(dlog.Context{"work": string(w)}, cause))
}
