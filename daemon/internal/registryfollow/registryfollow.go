// Package registryfollow keeps this daemon's roster on the registry WSM stores
// when ANOTHER daemon wrote it.
//
// A HANDOVER RUNS TWO DAEMONS, EACH SERVING A ROSTER. A select, a rename, a
// priority or any other change of a workspace lands on the daemon that owns the
// workspace, which writes it into the state file both share and pushes its own
// roster; a client watching the OTHER daemon's roster heard nothing for as long
// as the handover lasted. The state file is the channel: the registry has a
// revision that moves in the transaction of every write to it
// (workspacestate.RegistryStamp), so the follower reads it on every commit the file
// signals (wsm.DB.Changes) and, when it moved by a commit that was not this
// daemon's own, has the workspace verbs publish the registry as it stands
// (workspace.Verbs.FollowStoredRegistry).
//
// IT IS NOT TOLD WHAT CHANGED, and nothing here names a field. A notice between
// the daemons could be lost, or arrive at one that has only just started; a
// revision read from the file cannot be missed.
package registryfollow

import (
	"context"
	"errors"

	"zettel/daemon/internal/ctxend"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/daemon/internal/pathfollow"
	"zettel/daemon/internal/sqlrows"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/logging/clock"
	"zettel/logging/logsite"
)

const (
	opRun   = "daemon.registryfollow.run"
	opCheck = "daemon.registryfollow.check"
)

// Stamps is where the stored registry stands (wsm.DB.RegistryStamp).
type Stamps interface {
	RegistryStamp(ctx context.Context) (workspacestate.RegistryStamp, error)
}

// Follow publishes the stored registry, which stands at STORED, unless the
// roster already holds that revision, and answers the one the roster then holds
// (workspace.Verbs.FollowStoredRegistry). It records its own failures.
type Follow func(ctx context.Context, stored int64) (revision int64, err error)

// Deps are the follower's collaborators.
type Deps struct {
	// Stamps is the state client.
	Stamps Stamps
	// Follow is the workspace verbs' follow.
	Follow Follow
	// Followed is told each follow after the first that landed, so another
	// daemon's write is judged here for what it clears: a workspace finished or
	// retargeted there leaves the family of one whose finish waits here
	// (workspace.StandingFinishes.ReconsiderAll). The first is this daemon's
	// opening read, and its boot judges every standing finish itself. It only
	// appends.
	Followed func()
	// Changes signals every commit to the state file, this daemon's or
	// another's (wsm.DB.Changes): a read happens on a commit, never on a
	// clock, so another daemon's write reaches this roster as it lands.
	Changes pathfollow.Source
	// Log is the global logger: the registry is no one workspace's fact.
	Log dlog.Logger
}

// Follower watches the state file for another daemon's registry writes.
type Follower struct {
	deps Deps
	// seen is the stamp the roster has answered for; valid only once known is
	// true. Touched only by the one goroutine Run is called on.
	seen  workspacestate.RegistryStamp
	known bool
	// clock times the waits between checks a host shortage refused.
	clock clock.Clock
}

// New builds the follower, refusing a missing collaborator rather than running
// on a zero value.
func New(deps Deps) (*Follower, error) {
	switch {
	case deps.Stamps == nil:
		return nil, errors.New("registryfollow: Stamps is required")
	case deps.Follow == nil:
		return nil, errors.New("registryfollow: Follow is required")
	case deps.Followed == nil:
		return nil, errors.New("registryfollow: Followed is required")
	case deps.Changes == nil:
		return nil, errors.New("registryfollow: Changes is required")
	case deps.Log == nil:
		return nil, errors.New("registryfollow: Log is required")
	}
	return &Follower{deps: deps, clock: clock.System{}}, nil
}

// Run follows the state file's commits for the daemon's whole serving
// lifetime: the watch is taken FIRST and a check made at once, so a daemon
// that starts beside another converges before the first commit and no commit
// between the two is missed. A check's failures never end the loop; a watch
// that fails does, recorded at ERROR, because nothing would wake it again.
func (f *Follower) Run(ctx context.Context) error {
	changes, stop := f.deps.Changes(ctx)
	defer stop()
	f.deps.Log.Debug(opRun, "the registry follower follows the state file's commits", nil)
	f.checkThroughShortage(ctx)
	for {
		select {
		case <-ctx.Done():
			f.deps.Log.Debug(opRun, "the registry follower stopped with its context", nil)
			return ctx.Err()
		case err := <-changes:
			if err != nil {
				f.deps.Log.Error(opRun, "the state file's commits could not be followed; another daemon's registry writes are no longer followed",
					dlog.Context{"cause": err.Error()})
				return err
			}
			f.checkThroughShortage(ctx)
		}
	}
}

// checkThroughShortage checks until no host shortage refuses it, or ctx ends:
// a check that waited for the next commit left the roster behind until one came.
func (f *Follower) checkThroughShortage(ctx context.Context) {
	retry := hostshortage.NewRetry(f.clock, f.deps.Log, opCheck, "the check for another daemon's registry writes")
	for {
		err := f.Check(ctx)
		if ctx.Err() != nil {
			return
		}
		if !sqlrows.RefusedByShortage(err) {
			retry.Recovered()
			return
		}
		if retry.Wait(ctx, err) != nil {
			return
		}
	}
}

// Check reads the registry's stamp and follows the stored registry when
// another daemon may have moved it since the roster last answered for it, or
// when no follow has succeeded yet.
//
//   - An unmoved revision is nothing to publish, whoever committed.
//   - A revision moved while every commit was this daemon's own is this
//     daemon's own write, which the verb that made it publishes.
//   - Any other move is followed. Commits of both daemons read together are one
//     move, and following it publishes both.
//
// A FAILED FOLLOW IS TAKEN AGAIN ON THE NEXT COMMIT: the stamp it answered for
// is not recorded as seen, so the next check follows whatever moved. Every
// failure is recorded here but a host shortage's, which Run records, and
// answered.
func (f *Follower) Check(ctx context.Context) error {
	stamp, err := f.deps.Stamps.RegistryStamp(ctx)
	if ctx.Err() == nil && sqlrows.RefusedByShortage(err) {
		return err
	}
	if err != nil {
		ctxend.Log(err, f.deps.Log, dlog.LevelDebug, opCheck, logsite.Msg("the read of the registry's stamp ended with its context"),
			logsite.Msg("could not read the registry's stamp; another daemon's registry write is not followed on this commit"), dlog.Context{"cause": err.Error()})
		return err
	}
	if f.known && (stamp.Revision == f.seen.Revision || stamp.Others == f.seen.Others) {
		f.seen = stamp
		return nil
	}
	revision, err := f.deps.Follow(ctx, stamp.Revision)
	if err != nil {
		if ctx.Err() == nil && sqlrows.RefusedByShortage(err) {
			return err
		}
		f.deps.Log.Info(opCheck, "the follow did not land; the next commit takes it again", dlog.Context{"cause": err.Error()})
		return err
	}
	if f.known {
		f.deps.Followed()
	}
	// THE REVISION PUBLISHED, NOT THE ONE THE STAMP READ: a write that landed
	// between the two is in the registry already, and is not followed again.
	f.seen, f.known = workspacestate.RegistryStamp{Revision: revision, Others: stamp.Others}, true
	return nil
}
