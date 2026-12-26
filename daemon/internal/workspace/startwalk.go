package workspace

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"reflect"
	"slices"

	"zettel/daemon/internal/account"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/startsteps"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/wssummary"
)

// THE START'S TWO WALKS OVER EVERY WORKSPACE stand between the process's start
// and its first answered call, so what these verbs read for them is bounded by
// the kinds of fact there are and by the repositories and logins, never by the
// workspaces (docs/optimization/MERGE-AND-TOOLS.md): BindViews binds each
// workspace once, and PublishOpeningViews reads each kind of row in one query and
// each shared fact once. What a resolver reads of its own when it is first told
// of a workspace is the resolver's, and is still read for each one: the topbar's
// selections, model catalog and context usage, and the feed's opening page.
//
// NOTHING THEY READ ONCE CAN LEAVE A VIEW BEHIND THE STORE:
//   - A workspace's name and own rows are written while the walk runs, by a
//     session it adopted or a thread the boot opened. Every writer commits its
//     row and then installs its own view. The walk reads every row again after
//     its last install (openingWalk.finish), so a row committed before that read
//     is drawn from it, and a row committed after it is installed by its writer,
//     later than every install of the walk's.
//   - A repository's row and origin, its production standing, the name of its
//     lead and of its queue bypass's holder, neither of them a thread, a
//     workspace's priority and emoji-ack mark, the account roots' files and a
//     login's default model have no writer in this daemon before it serves.
// Both walks end before the daemon serves, so no client sees them under way.

// answers keeps what a read answered, by what it was asked, so that a walk asks
// each question once. A FAILURE IS NOT KEPT: a view that does without a fact it
// could not read is one workspace's, and the next one asks again.
type answers[K comparable, V any] map[K]V

// ask answers KEY from what is kept, reading it with READ until it is answered.
func (a answers[K, V]) ask(key K, read func() (V, error)) (V, error) {
	if kept, asked := a[key]; asked {
		return kept, nil
	}
	value, err := read()
	if err != nil {
		return value, err
	}
	a[key] = value
	return value, nil
}

// alone is the key of a question with one answer.
type alone struct{}

// walkFacts are the facts of a walk over every workspace: timedFacts, with the
// two facts of a repository that nothing in this daemon writes, its row and
// where its origin points, read once for all of its workspaces. Each origin is a
// git process.
type walkFacts struct {
	timedFacts
	listed  answers[alone, []workspacestate.Repository]
	origins answers[string, githubOrigin]
}

var _ viewFacts = walkFacts{}

// factsOfWalk is the facts of one walk, timed by STEPS when the start runs it.
func (v *verbs) factsOfWalk(steps *startsteps.Recorder, standings productionStandings) walkFacts {
	return walkFacts{
		timedFacts: v.factsTimed(steps, standings),
		listed:     answers[alone, []workspacestate.Repository]{},
		origins:    answers[string, githubOrigin]{},
	}
}

func (f walkFacts) repositories(ctx context.Context) ([]workspacestate.Repository, error) {
	return f.listed.ask(alone{}, func() ([]workspacestate.Repository, error) { return f.timedFacts.repositories(ctx) })
}

func (f walkFacts) origin(ctx context.Context, repoDir string) (githubOrigin, error) {
	return f.origins.ask(repoDir, func() (githubOrigin, error) { return f.timedFacts.origin(ctx, repoDir) })
}

// viewBinding is what a workspace's views were bound to: its own directory and
// its repository's, empty for a thread.
type viewBinding struct {
	dir        string
	repository string
}

// bindingOf answers what WS's views are bound to under these facts, false when
// its repository cannot be answered, which bindResolvers then says.
func (f walkFacts) bindingOf(ctx context.Context, ws workspacestate.Workspace) (viewBinding, bool) {
	if ws.IsThread() {
		return viewBinding{dir: ws.Dir}, true
	}
	repos, err := f.repositories(ctx)
	if err != nil {
		return viewBinding{}, false
	}
	repo, found := workspacestate.RepositoryWithID(repos, ws.Repo)
	return viewBinding{dir: ws.Dir, repository: repo.Dir}, found
}

// startBindings is what BindViews bound, which PublishOpeningViews does not bind
// again: by workspace, and what each repository's origin was read as.
type startBindings struct {
	bound   map[ids.WorkspaceID]viewBinding
	origins answers[string, githubOrigin]
}

// remember records that WS's views were just bound under FACTS. One whose
// repository's origin could not be read is not remembered: it links nowhere until
// a later bind reads the origin, so the opening walk binds it again.
func (b *startBindings) remember(ctx context.Context, facts walkFacts, ws workspacestate.Workspace) {
	binding, known := facts.bindingOf(ctx, ws)
	if !known {
		return
	}
	if !ws.IsThread() {
		origin, read := facts.origins[binding.repository]
		if !read {
			return
		}
		b.origins[binding.repository] = origin
	}
	b.bound[ws.ID] = binding
}

// holds reports whether WS's views stand bound as FACTS would bind them. A
// workspace registered since, or moved, or whose repository moved, is not.
func (b *startBindings) holds(ctx context.Context, facts walkFacts, ws workspacestate.Workspace) bool {
	bound, remembered := b.bound[ws.ID]
	if !remembered {
		return false
	}
	binding, known := facts.bindingOf(ctx, ws)
	return known && bound == binding
}

// ownRows are one workspace's own rows, as its views state them.
type ownRows struct {
	// name is the workspace's name.
	name string
	// session holds the account root the workspace's session record chose and
	// the one it is filed under, and nothing else of the record.
	session sessionstate.Session
	// remoteControl and queueBypass are nil for a workspace the registry no
	// longer holds.
	remoteControl *sessionstate.RemoteControl
	queueBypass   *sessionstate.QueueBypass
	links         []linkstate.WorkspaceLink
	stored        wssummary.Stored
}

// registered reports whether the registry held the workspace at every read of
// its rows.
func (r ownRows) registered() bool { return r.remoteControl != nil && r.queueBypass != nil }

// readOwnRows reads the own rows of the workspaces of RECORDS, in one read for
// each kind beside the records. A read that fails is recorded here, once, and
// returned.
func (v *verbs) readOwnRows(ctx context.Context, steps *startsteps.Recorder, records []workspacestate.Workspace) (map[ids.WorkspaceID]ownRows, error) {
	workspaces := make([]ids.WorkspaceID, len(records))
	for i, record := range records {
		workspaces[i] = record.ID
	}
	failed := func(kind string, err error) error {
		v.deps.Log.Global().Error(opRegister, "could not read the workspaces' own rows for the opening views", dlog.WithCause(dlog.Context{
			"rows": kind, "workspaces": len(workspaces),
		}, err))
		return fmt.Errorf("read the workspaces' %s: %w", kind, err)
	}
	leave := steps.Enter("sessions")
	recorded, err := v.deps.DB.Sessions(ctx)
	leave()
	if err != nil {
		return nil, failed("session records", err)
	}
	sessions := sessionstate.ByWorkspace(recorded)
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
	for _, record := range records {
		id := record.ID
		session := sessions[id]
		own := ownRows{
			name:    record.Name,
			session: sessionstate.Session{SelectedConfigDir: session.SelectedConfigDir, ConfigDir: session.ConfigDir},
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

	names         answers[ids.WorkspaceID, workspacestate.Workspace]
	rosters       answers[alone, []account.Account]
	accounts      answers[string, account.Account]
	defaultModels answers[string, string]
	settings      answers[string, claudesettings.Effort]
}

var _ viewFacts = (*openingFacts)(nil)

// openingFactsOver is the facts of one opening walk drawing from ROWS.
func (v *verbs) openingFactsOver(steps *startsteps.Recorder, standings productionStandings, rows map[ids.WorkspaceID]ownRows) *openingFacts {
	return &openingFacts{
		walkFacts:     v.factsOfWalk(steps, standings),
		rows:          rows,
		drawn:         map[ids.WorkspaceID]wssummary.Stored{},
		names:         answers[ids.WorkspaceID, workspacestate.Workspace]{},
		rosters:       answers[alone, []account.Account]{},
		accounts:      answers[string, account.Account]{},
		defaultModels: answers[string, string]{},
		settings:      answers[string, claudesettings.Effort]{},
	}
}

func (f *openingFacts) named(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	return f.names.ask(id, func() (workspacestate.Workspace, error) { return f.walkFacts.named(ctx, id) })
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

func (f *openingFacts) session(_ context.Context, id ids.WorkspaceID) (sessionstate.Session, error) {
	return f.rows[id].session, nil
}

func (f *openingFacts) remoteControl(_ context.Context, id ids.WorkspaceID) (sessionstate.RemoteControl, error) {
	return held(id, f.rows[id].remoteControl)
}

func (f *openingFacts) queueBypass(_ context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error) {
	return held(id, f.rows[id].queueBypass)
}

func (f *openingFacts) links(_ context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	return f.rows[id].links, nil
}

func (f *openingFacts) drawSummary(_ context.Context, id ids.WorkspaceID) error {
	stored := f.rows[id].stored
	f.v.deps.Summaries.Draw(id, f.drawn[id], stored)
	f.drawn[id] = stored
	return nil
}

// held answers ROW, or state.ErrNotFound for a workspace the registry does not
// hold, as the store's read of the one workspace does.
func held[T any](id ids.WorkspaceID, row *T) (T, error) {
	if row == nil {
		var none T
		return none, fmt.Errorf("workspace %s: %w", id, state.ErrNotFound)
	}
	return *row, nil
}

// PublishOpeningViews implements Verbs: PublishRegistry for the start, which
// publishes the same views in the same order and reads far less for them.
func (v *verbs) PublishOpeningViews(ctx context.Context) error {
	steps := startsteps.From(ctx)
	bindings := v.takeStartBindings()
	return v.publishWalkedRoster(ctx, steps, func(workspaces []workspacestate.Workspace, standings productionStandings) (rosterWalk, error) {
		leave := steps.Enter("stat")
		standing := withDirectories(workspaces)
		leave()
		rows, err := v.readOwnRows(ctx, steps, standing)
		if err != nil {
			return nil, err
		}
		facts := v.openingFactsOver(steps, standings, rows)
		facts.origins = bindings.origins
		return &openingWalk{v: v, facts: facts, bindings: bindings, walked: map[ids.WorkspaceID]bool{}}, nil
	})
}

// openingWalk is the start's rosterWalk.
type openingWalk struct {
	v        *verbs
	facts    *openingFacts
	bindings *startBindings
	// walked are the workspaces whose views were brought up.
	walked map[ids.WorkspaceID]bool
}

// bringUp brings WS's views up, leaving out the bind BindViews already made of
// it.
func (w *openingWalk) bringUp(ctx context.Context, log dlog.Logger, ws workspacestate.Workspace) error {
	w.walked[ws.ID] = true
	if _, read := w.facts.rows[ws.ID]; !read {
		// ITS DIRECTORY WAS MADE SINCE THE ROWS WERE READ (withDirectories).
		rows, err := w.v.readOwnRows(ctx, w.facts.steps, []workspacestate.Workspace{ws})
		if err != nil {
			return err
		}
		w.facts.rows[ws.ID] = rows[ws.ID]
	}
	if !w.bindings.holds(ctx, w.facts.walkFacts, ws) {
		return w.v.bringUpViews(ctx, log, w.facts, ws)
	}
	return w.draw(ctx, log, ws)
}

// draw publishes the naming of WS, whose views are bound.
func (w *openingWalk) draw(ctx context.Context, log dlog.Logger, ws workspacestate.Workspace) error {
	if err := w.v.publishNaming(ctx, log, w.facts, ws); err != nil {
		return fmt.Errorf("publish the naming of %q: %w", ws.ID, err)
	}
	return nil
}

// finish reads the record and the own rows of every workspace the walk brought up
// again, and draws each one whose rows are no longer what was drawn, until a read
// finds nothing changed: every view the walk installed then states a row that
// still stood after it was installed. A workspace the registry no longer holds is
// passed over, as whatever deleted it owns what is left of it.
func (w *openingWalk) finish(ctx context.Context, log dlog.Logger) error {
	defer w.facts.enter("read_again")()
	for {
		leave := w.facts.enter("workspaces")
		listed, err := w.v.deps.DB.ListWorkspaces(ctx)
		leave()
		if err != nil {
			log.Error(opRegister, "could not list the workspaces again after their opening views were published", dlog.WithCause(dlog.Context{"workspaces": len(w.walked)}, err))
			return fmt.Errorf("list the workspaces again: %w", err)
		}
		records := slices.DeleteFunc(listed, func(ws workspacestate.Workspace) bool { return !w.walked[ws.ID] })
		rows, err := w.v.readOwnRows(ctx, w.facts.steps, records)
		if err != nil {
			return err
		}
		drawn := w.facts.rows
		w.facts.rows = rows
		redrawn := false
		for _, ws := range records {
			if !rows[ws.ID].registered() || reflect.DeepEqual(rows[ws.ID], drawn[ws.ID]) {
				continue
			}
			log.Debug(opRegister, "the workspace's rows changed while the opening views were published; they are drawn again", dlog.Context{
				dlog.KeyWorkspaceID: string(ws.ID),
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

// withDirectories are those of WORKSPACES whose directory stands, the only ones a
// walk brings up: no row of a finished workspace whose directory is gone is read,
// so none that cannot be read stops a start that has no use for it. One that
// still owes its worktree is left out too, as the walk passes over it
// (settleGoneDirectory). A stat that does not say "not exist" is never read as
// gone.
func withDirectories(workspaces []workspacestate.Workspace) []workspacestate.Workspace {
	return slices.DeleteFunc(slices.Clone(workspaces), func(ws workspacestate.Workspace) bool {
		if ws.WorktreeOwed() {
			return true
		}
		_, err := os.Stat(ws.Dir)
		return errors.Is(err, fs.ErrNotExist)
	})
}
