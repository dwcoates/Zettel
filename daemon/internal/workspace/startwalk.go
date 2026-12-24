package workspace

import (
	"context"
	"fmt"
	"reflect"

	"zettel/daemon/internal/account"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/startsteps"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wssummary"
)

// THE START'S TWO WALKS OVER EVERY WORKSPACE stand between the process's start
// and its first answered call, so what they read is bounded by the kinds of
// fact there are and by the repositories and logins, never by the workspaces
// (docs/optimization/MERGE-AND-TOOLS.md): BindViews binds each workspace once,
// and PublishOpeningViews reads each kind of row in one query and each shared
// fact once.
//
// NOTHING THEY READ ONCE CAN LEAVE A VIEW BEHIND THE STORE:
//   - A workspace's own rows are written while the walk runs, by a session it
//     adopted. Every writer commits its row and then installs its own view. The
//     walk reads every row again after its last install (openingWalk.finish), so a
//     row committed before that read is drawn from it, and a row committed after
//     it is installed by its writer, later than every install of the walk's.
//   - A repository's row and origin, a workspace's name, the account roots'
//     files and a login's default model have no writer in this daemon before it
//     serves.
// Both walks end before the daemon serves, so no client sees them under way.

// answers keeps what a read answered, by what it was asked, so that a walk asks
// each question once. A failure is an answer too: the walk meets it again
// wherever it asks again, and the read that failed is made, and recorded by its
// leaf, once.
type answers[K comparable, V any] map[K]answer[V]

type answer[V any] struct {
	value V
	err   error
}

// ask answers KEY from what is kept, reading it with READ the first time.
func (a answers[K, V]) ask(key K, read func() (V, error)) (V, error) {
	kept, asked := a[key]
	if !asked {
		kept.value, kept.err = read()
		a[key] = kept
	}
	return kept.value, kept.err
}

// alone is the key of a question with one answer.
type alone struct{}

// walkFacts are the facts of a walk over every workspace: timedFacts, with the
// two facts of a repository that nothing in this daemon writes, its row and
// where its origin points, read once for all of its workspaces. Each origin is a
// git process.
type walkFacts struct {
	timedFacts
	listed  answers[alone, []wsm.Repository]
	origins answers[string, githubOrigin]
}

var _ viewFacts = walkFacts{}

// factsOfWalk is the facts of one walk, timed by STEPS when the start runs it.
func (v *verbs) factsOfWalk(steps *startsteps.Recorder, standings productionStandings) walkFacts {
	return walkFacts{
		timedFacts: v.factsTimed(steps, standings),
		listed:     answers[alone, []wsm.Repository]{},
		origins:    answers[string, githubOrigin]{},
	}
}

func (f walkFacts) repositories(ctx context.Context) ([]wsm.Repository, error) {
	return f.listed.ask(alone{}, func() ([]wsm.Repository, error) { return f.timedFacts.repositories(ctx) })
}

func (f walkFacts) origin(ctx context.Context, repoDir string) (githubOrigin, error) {
	return f.origins.ask(repoDir, func() (githubOrigin, error) { return f.timedFacts.origin(ctx, repoDir) })
}

// viewBinding is what a workspace's views were bound to: its own directory and
// its repository's, empty for a thread.
type viewBinding struct {
	dir     string
	repoDir string
}

// bindingOf answers what WS's views are bound to under these facts, false when
// its repository cannot be answered, which bindResolvers then says.
func (f walkFacts) bindingOf(ctx context.Context, ws wsm.Workspace) (viewBinding, bool) {
	if ws.IsThread() {
		return viewBinding{dir: ws.Dir}, true
	}
	repos, err := f.repositories(ctx)
	if err != nil {
		return viewBinding{}, false
	}
	repo, found := wsm.RepositoryWithID(repos, ws.Repo)
	return viewBinding{dir: ws.Dir, repoDir: repo.Dir}, found
}

// startBindings is what BindViews bound, which PublishOpeningViews does not bind
// again: by workspace, and what each repository's origin was read as.
type startBindings struct {
	bound   map[ids.WorkspaceID]viewBinding
	origins answers[string, githubOrigin]
}

// remember records that WS's views were bound under FACTS. A repository whose
// origin could not be read is not remembered: its workspaces link nowhere until
// a later bind reads it, so the opening walk binds them again.
func (b *startBindings) remember(ctx context.Context, facts walkFacts, ws wsm.Workspace) {
	binding, known := facts.bindingOf(ctx, ws)
	if !known {
		return
	}
	if binding.repoDir != "" {
		origin := facts.origins[binding.repoDir]
		if origin.err != nil {
			return
		}
		b.origins[binding.repoDir] = origin
	}
	b.bound[ws.ID] = binding
}

// holds reports whether WS's views stand bound as FACTS would bind them. A
// workspace registered since, or moved, or whose repository moved, is not.
func (b *startBindings) holds(ctx context.Context, facts walkFacts, ws wsm.Workspace) bool {
	bound, remembered := b.bound[ws.ID]
	if !remembered {
		return false
	}
	binding, known := facts.bindingOf(ctx, ws)
	return known && bound == binding
}

// ownRows are one workspace's own rows, as its views state them.
type ownRows struct {
	// session holds the account root the workspace's session record chose and
	// the one it is filed under, and nothing else of the record.
	session wsm.Session
	// remoteControl and queueBypass are nil for a workspace the registry no
	// longer holds.
	remoteControl *wsm.RemoteControl
	queueBypass   *wsm.QueueBypass
	links         []wsm.WorkspaceLink
	stored        wssummary.Stored
}

// readOwnRows reads the own rows of WORKSPACES, in one read for each kind. A read
// that fails is recorded here, once, and returned.
func (v *verbs) readOwnRows(ctx context.Context, steps *startsteps.Recorder, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID]ownRows, error) {
	failed := func(kind string, err error) error {
		v.deps.Log.Global().Error(opRegister, "could not read the workspaces' own rows for the opening views", dlog.WithCause(dlog.Context{
			"rows": kind, "workspaces": len(workspaces),
		}, err))
		return fmt.Errorf("read the workspaces' %s: %w", kind, err)
	}
	leave := steps.Enter("sessions")
	sessions, err := wsm.SessionsByWorkspace(ctx, v.deps.DB)
	leave()
	if err != nil {
		return nil, failed("session records", err)
	}
	leave = steps.Enter("remote_control")
	remote, err := v.deps.DB.RemoteControlsOf(ctx, workspaces)
	leave()
	if err != nil {
		return nil, failed("remote-control modes", err)
	}
	leave = steps.Enter("queue_bypass")
	bypass, err := v.deps.DB.QueueBypassesOf(ctx, workspaces)
	leave()
	if err != nil {
		return nil, failed("queue bypass standings", err)
	}
	leave = steps.Enter("links")
	links, err := v.deps.DB.WorkspaceLinksOf(ctx, workspaces)
	leave()
	if err != nil {
		return nil, failed("links", err)
	}
	leave = steps.Enter("summaries")
	stored, err := v.deps.Summaries.StoredOf(ctx, workspaces)
	leave()
	if err != nil {
		// THE KEEPER RECORDED IT.
		return nil, fmt.Errorf("read the workspaces' summaries: %w", err)
	}
	rows := make(map[ids.WorkspaceID]ownRows, len(workspaces))
	for _, id := range workspaces {
		session := sessions[id]
		own := ownRows{
			session: wsm.Session{SelectedConfigDir: session.SelectedConfigDir, ConfigDir: session.ConfigDir},
			links:   links[id],
			stored:  stored[id],
		}
		if standing, held := remote[id]; held {
			own.remoteControl = &standing
		}
		if standing, held := bypass[id]; held {
			own.queueBypass = &standing
		}
		rows[id] = own
	}
	return rows, nil
}

// openingFacts are the facts of the start's opening walk: walkFacts, with each
// workspace's own rows answered from one read of them all, and what the
// workspaces on one login share read once for that login.
type openingFacts struct {
	walkFacts
	// rows are the own rows the walk is drawing from; openingWalk.finish moves
	// them on.
	rows map[ids.WorkspaceID]ownRows
	// drawn is the summary and activity the walk last drew of each workspace.
	drawn map[ids.WorkspaceID]wssummary.Stored

	names         answers[ids.WorkspaceID, wsm.Workspace]
	rosters       answers[alone, []account.Account]
	accounts      answers[string, account.Account]
	defaultModels answers[string, string]
	settings      answers[string, claudesettings.Effort]
}

var _ viewFacts = (*openingFacts)(nil)

func (f *openingFacts) named(ctx context.Context, id ids.WorkspaceID) (wsm.Workspace, error) {
	return f.names.ask(id, func() (wsm.Workspace, error) { return f.walkFacts.named(ctx, id) })
}

func (f *openingFacts) roster(ctx context.Context) ([]account.Account, error) {
	return f.rosters.ask(alone{}, func() ([]account.Account, error) { return f.walkFacts.roster(ctx) })
}

func (f *openingFacts) accountAt(ctx context.Context, configDir string) (account.Account, error) {
	return f.accounts.ask(configDir, func() (account.Account, error) { return f.walkFacts.accountAt(ctx, configDir) })
}

func (f *openingFacts) defaultModel(ctx context.Context, configDir string) (string, error) {
	return f.defaultModels.ask(configDir, func() (string, error) { return f.walkFacts.defaultModel(ctx, configDir) })
}

func (f *openingFacts) effortSettings(configDir string) (claudesettings.Effort, error) {
	return f.settings.ask(configDir, func() (claudesettings.Effort, error) { return f.walkFacts.effortSettings(configDir) })
}

func (f *openingFacts) session(_ context.Context, id ids.WorkspaceID) (wsm.Session, error) {
	return f.rows[id].session, nil
}

func (f *openingFacts) remoteControl(_ context.Context, id ids.WorkspaceID) (wsm.RemoteControl, error) {
	return held(id, f.rows[id].remoteControl)
}

func (f *openingFacts) queueBypass(_ context.Context, id ids.WorkspaceID) (wsm.QueueBypass, error) {
	return held(id, f.rows[id].queueBypass)
}

func (f *openingFacts) links(_ context.Context, id ids.WorkspaceID) ([]wsm.WorkspaceLink, error) {
	return f.rows[id].links, nil
}

func (f *openingFacts) drawSummary(_ context.Context, id ids.WorkspaceID) error {
	stored := f.rows[id].stored
	f.v.deps.Summaries.Draw(id, f.drawn[id], stored)
	f.drawn[id] = stored
	return nil
}

// held answers ROW, or wsm.ErrNotFound for a workspace the registry does not
// hold, as the store's read of the one workspace does.
func held[T any](id ids.WorkspaceID, row *T) (T, error) {
	if row == nil {
		var none T
		return none, fmt.Errorf("workspace %s: %w", id, wsm.ErrNotFound)
	}
	return *row, nil
}

// PublishOpeningViews implements Verbs: PublishRegistry for the start, which
// publishes the same views in the same order and reads far less for them.
func (v *verbs) PublishOpeningViews(ctx context.Context) error {
	steps := startsteps.From(ctx)
	bindings := v.takeStartBindings()
	return v.publishWalkedRoster(ctx, steps, func(workspaces []wsm.Workspace, standings productionStandings) (rosterWalk, error) {
		rows, err := v.readOwnRows(ctx, steps, workspaceIDs(workspaces))
		if err != nil {
			return nil, err
		}
		facts := &openingFacts{
			walkFacts:     v.factsOfWalk(steps, standings),
			rows:          rows,
			drawn:         map[ids.WorkspaceID]wssummary.Stored{},
			names:         answers[ids.WorkspaceID, wsm.Workspace]{},
			rosters:       answers[alone, []account.Account]{},
			accounts:      answers[string, account.Account]{},
			defaultModels: answers[string, string]{},
			settings:      answers[string, claudesettings.Effort]{},
		}
		facts.origins = bindings.origins
		return &openingWalk{v: v, facts: facts, bindings: bindings}, nil
	})
}

// openingWalk is the start's rosterWalk.
type openingWalk struct {
	v        *verbs
	facts    *openingFacts
	bindings *startBindings
	// walked are the workspaces whose views were brought up, in order.
	walked []wsm.Workspace
}

// bringUp brings WS's views up, leaving out the bind BindViews already made of
// it.
func (w *openingWalk) bringUp(ctx context.Context, log dlog.Logger, ws wsm.Workspace) error {
	w.walked = append(w.walked, ws)
	if !w.bindings.holds(ctx, w.facts.walkFacts, ws) {
		return w.v.bringUpViews(ctx, log, w.facts, ws)
	}
	return w.draw(ctx, log, ws)
}

// draw publishes the naming of WS, whose views are bound.
func (w *openingWalk) draw(ctx context.Context, log dlog.Logger, ws wsm.Workspace) error {
	if err := w.v.publishNaming(ctx, log, w.facts, ws); err != nil {
		return fmt.Errorf("publish the naming of %q: %w", ws.ID, err)
	}
	return nil
}

// finish reads the own rows of every workspace the walk brought up again, and
// draws each one whose rows are no longer what was drawn, until a read finds
// nothing changed: every view the walk installed then states a row that still
// stood after it was installed. A workspace the registry no longer holds is
// passed over, as whatever deleted it owns what is left of it.
func (w *openingWalk) finish(ctx context.Context, log dlog.Logger) error {
	defer w.facts.enter("read_again")()
	for {
		drawn := w.facts.rows
		rows, err := w.v.readOwnRows(ctx, w.facts.steps, workspaceIDs(w.walked))
		if err != nil {
			return err
		}
		w.facts.rows = rows
		redrawn := false
		for _, ws := range w.walked {
			if rows[ws.ID].remoteControl == nil || reflect.DeepEqual(rows[ws.ID], drawn[ws.ID]) {
				continue
			}
			log.Debug(opRegister, "the workspace's rows changed while the opening views were published; they are drawn again", dlog.Context{
				"workspace": string(ws.ID),
			})
			if err := w.draw(ctx, log, ws); err != nil {
				return err
			}
			redrawn = true
		}
		if !redrawn {
			return nil
		}
	}
}

// takeStartBindings answers what BindViews bound and forgets it, so that only the
// opening walk that follows it leaves a bind out. A daemon that bound nothing
// first remembers nothing, and its walk binds every workspace.
func (v *verbs) takeStartBindings() *startBindings {
	bindings := v.startBound
	v.startBound = nil
	if bindings == nil {
		bindings = newStartBindings()
	}
	return bindings
}

func newStartBindings() *startBindings {
	return &startBindings{bound: map[ids.WorkspaceID]viewBinding{}, origins: answers[string, githubOrigin]{}}
}

// workspaceIDs are the ids of WORKSPACES, in order.
func workspaceIDs(workspaces []wsm.Workspace) []ids.WorkspaceID {
	out := make([]ids.WorkspaceID, len(workspaces))
	for i, ws := range workspaces {
		out[i] = ws.ID
	}
	return out
}
