package workspace

import (
	"context"
	"fmt"

	"zettel/daemon/internal/account"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/ghrefs"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/startsteps"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
)

// viewFacts is everything a workspace's views are brought up from
// (bringUpViews): one method per kind of read. WHAT a view states is decided
// once, by bringUpViews and what it calls; a viewFacts decides only where each
// read is answered from, so a pass over every workspace and a pass over one draw
// the same views from the same facts.
type viewFacts interface {
	// enter times what the views' own installs take, as steps of a start
	// (startsteps.Recorder.Enter).
	enter(step string) (leave func())
	// production is every repository's production standing, read once by the
	// pass (readProductionStandings).
	production() productionStandings
	// repositories lists the registry's repositories.
	repositories(ctx context.Context) ([]workspacestate.Repository, error)
	// origin reads what the `origin` remote of the repository checked out at
	// REPODIR names.
	origin(ctx context.Context, repoDir string) (githubOrigin, error)
	// named reads the workspace a chip names: a repository's lead, or the
	// holder of its queue bypass mode.
	named(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error)
	// roster reads every account root the daemon knows.
	roster(ctx context.Context) ([]account.Account, error)
	// accountAt reads the one account root CONFIGDIR.
	accountAt(ctx context.Context, configDir string) (account.Account, error)
	// defaultModel answers the login CONFIGDIR's default model
	// (loginDefaultModel).
	defaultModel(ctx context.Context, configDir string) (string, error)
	// effortSettings reads the effort level CONFIGDIR's settings persist.
	effortSettings(configDir string) (claudesettings.Effort, error)
	// session, remoteControl, queueBypass and links read workspace ID's own
	// rows.
	session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, error)
	remoteControl(ctx context.Context, id ids.WorkspaceID) (sessionstate.RemoteControl, error)
	queueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error)
	links(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error)
	// drawSummary draws workspace ID's stored summary and activity.
	drawSummary(ctx context.Context, id ids.WorkspaceID) error
}

// githubOrigin is what a repository's `origin` remote names
// (ghrefs.OriginRepository): REMOTE as git holds it, empty for none, and the
// GitHub repository's NAME when it is on github.com.
type githubOrigin struct {
	name     string
	remote   string
	onGithub bool
}

// liveFacts answers every read from where the fact lives, when it is asked: the
// facts of a pass that brings up one workspace.
type liveFacts struct {
	v         *verbs
	standings productionStandings
}

// factsNow is the liveFacts of a pass holding STANDINGS, nil for one that draws
// no production checks.
func (v *verbs) factsNow(standings productionStandings) liveFacts {
	return liveFacts{v: v, standings: standings}
}

var _ viewFacts = liveFacts{}

func (liveFacts) enter(string) func() { return func() {} }

func (f liveFacts) production() productionStandings { return f.standings }

func (f liveFacts) repositories(ctx context.Context) ([]workspacestate.Repository, error) {
	return f.v.deps.DB.ListRepositories(ctx)
}

func (f liveFacts) origin(ctx context.Context, repoDir string) (githubOrigin, error) {
	_, name, remote, onGithub, err := ghrefs.OriginRepository(ctx, f.v.deps.Git, repoDir)
	return githubOrigin{name: name, remote: remote, onGithub: onGithub}, err
}

func (f liveFacts) named(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	return f.v.deps.DB.Workspace(ctx, id)
}

func (f liveFacts) roster(ctx context.Context) ([]account.Account, error) {
	return f.v.deps.Accounts.Roster(ctx)
}

func (f liveFacts) accountAt(ctx context.Context, configDir string) (account.Account, error) {
	return f.v.deps.Accounts.Read(ctx, configDir)
}

func (f liveFacts) defaultModel(ctx context.Context, configDir string) (string, error) {
	return loginDefaultModel(ctx, f.v.deps.DB, f.v.deps.Accounts, configDir)
}

func (f liveFacts) effortSettings(configDir string) (claudesettings.Effort, error) {
	return f.v.deps.ReadEffortSettings(configDir)
}

func (f liveFacts) session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, error) {
	session, _, err := f.v.deps.DB.Session(ctx, id)
	if err != nil {
		return sessionstate.Session{}, fmt.Errorf("read the session record of %q: %w", id, err)
	}
	return session, nil
}

func (f liveFacts) remoteControl(ctx context.Context, id ids.WorkspaceID) (sessionstate.RemoteControl, error) {
	return f.v.deps.DB.RemoteControl(ctx, id)
}

func (f liveFacts) queueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error) {
	return f.v.deps.DB.QueueBypass(ctx, id)
}

func (f liveFacts) links(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	return f.v.deps.DB.WorkspaceLinks(ctx, id)
}

func (f liveFacts) drawSummary(ctx context.Context, id ids.WorkspaceID) error {
	return f.v.deps.Summaries.Restore(ctx, id)
}

// timedFacts are liveFacts whose every read, and every install made with them,
// is a step of the daemon's start (startsteps): what the start's record says
// each kind of read cost.
type timedFacts struct {
	liveFacts
	steps *startsteps.Recorder
}

var _ viewFacts = timedFacts{}

// factsTimed is factsNow for a walk the start may be running: STEPS is nil for
// any other, and times nothing.
func (v *verbs) factsTimed(steps *startsteps.Recorder, standings productionStandings) timedFacts {
	return timedFacts{liveFacts: v.factsNow(standings), steps: steps}
}

func (f timedFacts) enter(step string) func() { return f.steps.Enter(step) }

func (f timedFacts) repositories(ctx context.Context) ([]workspacestate.Repository, error) {
	defer f.steps.Enter("repositories")()
	return f.liveFacts.repositories(ctx)
}

func (f timedFacts) origin(ctx context.Context, repoDir string) (githubOrigin, error) {
	defer f.steps.Enter("origin")()
	return f.liveFacts.origin(ctx, repoDir)
}

func (f timedFacts) named(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	defer f.steps.Enter("named_workspace")()
	return f.liveFacts.named(ctx, id)
}

func (f timedFacts) roster(ctx context.Context) ([]account.Account, error) {
	defer f.steps.Enter("account_roster")()
	return f.liveFacts.roster(ctx)
}

func (f timedFacts) accountAt(ctx context.Context, configDir string) (account.Account, error) {
	defer f.steps.Enter("account_root")()
	return f.liveFacts.accountAt(ctx, configDir)
}

func (f timedFacts) defaultModel(ctx context.Context, configDir string) (string, error) {
	defer f.steps.Enter("default_model")()
	return f.liveFacts.defaultModel(ctx, configDir)
}

func (f timedFacts) effortSettings(configDir string) (claudesettings.Effort, error) {
	defer f.steps.Enter("effort_settings")()
	return f.liveFacts.effortSettings(configDir)
}

func (f timedFacts) session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, error) {
	defer f.steps.Enter("sessions")()
	return f.liveFacts.session(ctx, id)
}

func (f timedFacts) remoteControl(ctx context.Context, id ids.WorkspaceID) (sessionstate.RemoteControl, error) {
	defer f.steps.Enter("remote_control")()
	return f.liveFacts.remoteControl(ctx, id)
}

func (f timedFacts) queueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error) {
	defer f.steps.Enter("queue_bypass")()
	return f.liveFacts.queueBypass(ctx, id)
}

func (f timedFacts) links(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	defer f.steps.Enter("links")()
	return f.liveFacts.links(ctx, id)
}

func (f timedFacts) drawSummary(ctx context.Context, id ids.WorkspaceID) error {
	defer f.steps.Enter("summaries")()
	return f.liveFacts.drawSummary(ctx, id)
}
