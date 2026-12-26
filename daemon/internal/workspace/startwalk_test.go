package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/account"
	"zettel/daemon/internal/claudesettings"
	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/mergeapi"
	"zettel/daemon/internal/pullrefs"
	"zettel/daemon/internal/resolve/topbar"
	"zettel/daemon/internal/sidebarapi"
	"zettel/daemon/internal/startsteps"
	"zettel/daemon/internal/state"
	"zettel/daemon/internal/state/linkstate"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/viewstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/viewapi"
	"zettel/daemon/internal/wssummary"
)

// drawnViews is what a walk's installs leave standing, by workspace.
type drawnViews struct {
	Dirs    map[ids.WorkspaceID]string
	Namings map[ids.WorkspaceID]viewapi.TopbarNaming
	Account map[ids.WorkspaceID]viewapi.TopbarAccount
	Links   map[ids.WorkspaceID][]viewapi.TopbarLink
	Efforts map[ids.WorkspaceID]claudesettings.Effort
}

// drawnTopbar is a topbar.Resolver holding what a walk installs, whose every
// other method nil-panics.
type drawnTopbar struct {
	topbar.Resolver
	views drawnViews
	// binds counts each workspace's directory binds.
	binds map[ids.WorkspaceID]int
	// onAccount and onNaming, when set, run after each account and naming.
	onAccount, onNaming func(ids.WorkspaceID)
}

func newDrawnTopbar() *drawnTopbar {
	return &drawnTopbar{
		binds: map[ids.WorkspaceID]int{},
		views: drawnViews{
			Dirs: map[ids.WorkspaceID]string{}, Namings: map[ids.WorkspaceID]viewapi.TopbarNaming{}, Account: map[ids.WorkspaceID]viewapi.TopbarAccount{},
			Links: map[ids.WorkspaceID][]viewapi.TopbarLink{}, Efforts: map[ids.WorkspaceID]claudesettings.Effort{},
		},
	}
}

func (d *drawnTopbar) SetWorkspaceDir(ws ids.WorkspaceID, dir string) error {
	d.binds[ws]++
	d.views.Dirs[ws] = dir
	return nil
}

func (d *drawnTopbar) SetNaming(ws ids.WorkspaceID, naming viewapi.TopbarNaming) {
	d.views.Namings[ws] = naming
	if d.onNaming != nil {
		d.onNaming(ws)
	}
}

func (d *drawnTopbar) SetAccount(ws ids.WorkspaceID, account viewapi.TopbarAccount) {
	d.views.Account[ws] = account
	if d.onAccount != nil {
		d.onAccount(ws)
	}
}

func (d *drawnTopbar) SetLinks(ws ids.WorkspaceID, shown []viewapi.TopbarLink) {
	d.views.Links[ws] = shown
}

func (d *drawnTopbar) SetEffortSettings(ws ids.WorkspaceID, settings claudesettings.Effort) {
	d.views.Efforts[ws] = settings
}

// drawInto points the fixture's verbs at a fresh drawnTopbar.
func drawInto(t *testing.T, f *fixture) *drawnTopbar {
	t.Helper()
	drawn := newDrawnTopbar()
	f.mutable(t).deps.Topbar = drawn
	return drawn
}

// walkEachAlone brings every workspace up the way a pass over one workspace
// does, twice over: what a start read before its walks shared anything.
func walkEachAlone(t *testing.T, v *verbs) {
	t.Helper()
	ctx, log := context.Background(), v.deps.Log.Global()
	workspaces, err := v.deps.DB.ListWorkspaces(ctx)
	if err != nil {
		t.Fatalf("list the workspaces: %v", err)
	}
	for _, ws := range workspaces {
		if _, err := os.Stat(ws.Dir); err != nil {
			if err := v.deps.Summaries.Restore(ctx, ws.ID); err != nil {
				t.Fatalf("restore the summary of %q: %v", ws.ID, err)
			}
			continue
		}
		if err := v.bindResolvers(ctx, log, v.factsNow(nil), ws); err != nil {
			t.Fatalf("bind %q: %v", ws.ID, err)
		}
	}
	arrangement, err := v.deps.DB.ReadArrangement(ctx)
	if err != nil {
		t.Fatalf("read the arrangement: %v", err)
	}
	standings, err := v.readProductionStandings(ctx)
	if err != nil {
		t.Fatalf("read the production standings: %v", err)
	}
	for _, ws := range arrangement.RosterWorkspaces() {
		if ws.WorktreeOwed() {
			continue
		}
		if _, err := os.Stat(ws.Dir); err != nil {
			continue
		}
		if err := v.bringUpViews(ctx, log, v.factsNow(standings), ws); err != nil {
			t.Fatalf("bring up %q: %v", ws.ID, err)
		}
	}
	if _, err := v.installRegistry(ctx, log, opRegister, func(sidebarapi.Registry) {}); err != nil {
		t.Fatalf("install the registry: %v", err)
	}
}

// startWalks runs the start's two walks.
func startWalks(t *testing.T, v Verbs) {
	t.Helper()
	if err := v.BindViews(context.Background()); err != nil {
		t.Fatalf("BindViews: %v", err)
	}
	if err := v.PublishOpeningViews(context.Background()); err != nil {
		t.Fatalf("PublishOpeningViews: %v", err)
	}
}

// countedDB counts every query a walk makes. Its embedded store is nil, so a
// read this does not name panics rather than go uncounted.
type countedDB struct {
	State
	held  *fakeDB
	reads map[string]int
}

func (c *countedDB) ListWorkspaces(ctx context.Context) ([]workspacestate.Workspace, error) {
	c.reads["ListWorkspaces"]++
	return c.held.ListWorkspaces(ctx)
}

// InOneRead runs FN, whose reads are each counted where they are made: it asks
// the store for nothing of its own.
func (c *countedDB) InOneRead(ctx context.Context, fn func(context.Context) error) error {
	return c.held.InOneRead(ctx, fn)
}

func (c *countedDB) ReadArrangement(ctx context.Context) (viewstate.Arrangement, error) {
	c.reads["ReadArrangement"]++
	return c.held.ReadArrangement(ctx)
}

func (c *countedDB) ListRepositories(ctx context.Context) ([]workspacestate.Repository, error) {
	c.reads["ListRepositories"]++
	return c.held.ListRepositories(ctx)
}

func (c *countedDB) Workspace(ctx context.Context, id ids.WorkspaceID) (workspacestate.Workspace, error) {
	c.reads["Workspace"]++
	return c.held.Workspace(ctx, id)
}

func (c *countedDB) Session(ctx context.Context, id ids.WorkspaceID) (sessionstate.Session, bool, error) {
	c.reads["Session"]++
	return c.held.Session(ctx, id)
}

func (c *countedDB) Sessions(ctx context.Context) ([]sessionstate.Session, error) {
	c.reads["Sessions"]++
	return c.held.Sessions(ctx)
}

func (c *countedDB) RemoteControl(ctx context.Context, id ids.WorkspaceID) (sessionstate.RemoteControl, error) {
	c.reads["RemoteControl"]++
	return c.held.RemoteControl(ctx, id)
}

func (c *countedDB) RemoteControlsOf(ctx context.Context, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID]sessionstate.RemoteControl, error) {
	c.reads["RemoteControlsOf"]++
	return c.held.RemoteControlsOf(ctx, workspaces)
}

func (c *countedDB) QueueBypass(ctx context.Context, id ids.WorkspaceID) (sessionstate.QueueBypass, error) {
	c.reads["QueueBypass"]++
	return c.held.QueueBypass(ctx, id)
}

func (c *countedDB) QueueBypassesOf(ctx context.Context, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID]sessionstate.QueueBypass, error) {
	c.reads["QueueBypassesOf"]++
	return c.held.QueueBypassesOf(ctx, workspaces)
}

func (c *countedDB) WorkspaceLinks(ctx context.Context, id ids.WorkspaceID) ([]linkstate.WorkspaceLink, error) {
	c.reads["WorkspaceLinks"]++
	return c.held.WorkspaceLinks(ctx, id)
}

func (c *countedDB) WorkspaceLinksOf(ctx context.Context, workspaces []ids.WorkspaceID) (map[ids.WorkspaceID][]linkstate.WorkspaceLink, error) {
	c.reads["WorkspaceLinksOf"]++
	return c.held.WorkspaceLinksOf(ctx, workspaces)
}

func (c *countedDB) AccountDefaultModel(ctx context.Context, configDir string) (string, bool, error) {
	c.reads["AccountDefaultModel"]++
	return c.held.AccountDefaultModel(ctx, configDir)
}

func (c *countedDB) Tasks(ctx context.Context) ([]workspacestate.Task, error) {
	c.reads["Tasks"]++
	return c.held.Tasks(ctx)
}

func (c *countedDB) Current(ctx context.Context) (*ids.WorkspaceID, error) {
	c.reads["Current"]++
	return c.held.Current(ctx)
}

func (c *countedDB) SidebarView(ctx context.Context) (viewstate.SidebarView, error) {
	c.reads["SidebarView"]++
	return c.held.SidebarView(ctx)
}

// TestTheStartReadsByKindNeverByWorkspace counts what a start's two walks read
// over the registry the start was slow with: 346 workspaces of 8 repositories on
// 2 logins, half of them finished with their directories gone.
func TestTheStartReadsByKindNeverByWorkspace(t *testing.T) {
	const present, gone, repositories, logins = 173, 173, 8, 2
	type reads struct {
		// DB are the queries of the state database, by the store's method.
		DB map[string]int
		// SummaryQueries are the queries made through the summaries' keeper,
		// two for every ask.
		SummaryQueries int
		// OriginReads are the git processes started.
		OriginReads int
		// RosterReads are the reads of every account root's files, and
		// SettingsReads the reads of one root's settings.
		RosterReads, SettingsReads int
	}
	cases := []struct {
		name string
		walk func(*testing.T, *verbs)
		want reads
	}{
		{
			name: "before, when each workspace was brought up as one alone is",
			walk: walkEachAlone,
			want: reads{
				DB: map[string]int{
					"ListWorkspaces": 1, "ReadArrangement": 2, "Sessions": 1, "Tasks": 1, "Current": 1, "SidebarView": 1,
					"ListRepositories": 2 * present, "Session": present, "RemoteControl": present, "QueueBypass": present,
					"WorkspaceLinks": present, "AccountDefaultModel": present,
				},
				SummaryQueries: 2 * (present + gone), OriginReads: 2 * present, RosterReads: present, SettingsReads: present,
			},
		},
		{
			name: "now",
			walk: func(t *testing.T, v *verbs) { startWalks(t, v) },
			want: reads{
				DB: map[string]int{
					"ListWorkspaces": 2, "ReadArrangement": 2, "Tasks": 1, "Current": 1, "SidebarView": 1,
					"ListRepositories": 2, "Sessions": 3, "RemoteControlsOf": 2, "QueueBypassesOf": 2, "WorkspaceLinksOf": 2,
					"AccountDefaultModel": logins,
				},
				SummaryQueries: 2 * 3, OriginReads: repositories, RosterReads: 1, SettingsReads: logins,
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the workspaces of one repository share one directory, so
			// the registry takes 8 directories and not 173.
			f := newFixture(t)
			root := t.TempDir()
			for i := range repositories {
				dir := filepath.Join(root, fmt.Sprintf("repo-%d", i))
				if err := os.Mkdir(dir, 0o755); err != nil {
					t.Fatalf("make a repository's directory: %v", err)
				}
				f.db.repositories = append(f.db.repositories, workspacestate.Repository{ID: ids.RepoID(fmt.Sprintf("repo-%d", i)), Dir: dir})
			}
			for i := range present + gone {
				id, repo := ids.WorkspaceID(fmt.Sprintf("w%d", i)), f.db.repositories[i%repositories]
				ws := workspacestate.Workspace{ID: id, Kind: workspacestate.WorkspaceKindRepository, Repo: repo.ID, Dir: repo.Dir, Name: string(id)}
				if i >= present {
					ws.Dir, ws.Finished = filepath.Join(root, "gone", string(id)), true
				}
				f.db.with(ws)
				f.db.sessions[id] = sessionstate.Session{Workspace: id, ConfigDir: fmt.Sprintf("/login-%d", i%logins)}
			}
			f.account.roster = []account.Account{{ConfigDir: "/login-0"}, {ConfigDir: "/login-1"}}
			drawInto(t, f)
			db := &countedDB{held: f.db, reads: map[string]int{}}
			v := f.mutable(t)
			v.deps.DB = db

			// Act.
			tc.walk(t, v)

			// Assert.
			got := reads{
				DB: db.reads, SummaryQueries: 2 * (len(f.summaries.restored) + len(f.summaries.storedReads)),
				OriginReads: len(f.git.originReads), RosterReads: f.account.rosterReads, SettingsReads: len(f.effortReads),
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("reads = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// variedRegistry arranges workspaces whose views differ in everything a walk
// draws: two repositories, a repository's, a subsection's and the one-shots'
// leads, a thread, a queue bypass held by another, a
// login outside the roster, links, remote control and production checks.
func variedRegistry(t *testing.T, f *fixture) {
	t.Helper()
	lead := f.workspace("lead", worktreeDir(t))
	lead.Leads = workspacestate.SpaceRepository
	f.db.with(lead)
	f.workspace("holder", worktreeDir(t))
	waiting := f.workspace("waiting", worktreeDir(t))
	waiting.Name = "waits"
	f.db.with(waiting)
	other := worktreeDir(t)
	f.db.repositories = append(f.db.repositories, workspacestate.Repository{ID: "repo-2", Dir: other, Name: "second"})
	f.db.with(workspacestate.Workspace{ID: "second", Kind: workspacestate.WorkspaceKindRepository, Dir: other, Repo: "repo-2", Name: "second"})
	f.db.with(workspacestate.Workspace{ID: "subsection", Kind: workspacestate.WorkspaceKindRepository, Dir: worktreeDir(t), Repo: "repo-1", Name: "Docs", Leads: workspacestate.SpaceSubsection})
	f.db.with(workspacestate.Workspace{ID: "one-shots", Kind: workspacestate.WorkspaceKindRepository, Dir: worktreeDir(t), Repo: "repo-1", Name: "One-shots", Leads: workspacestate.SpaceOneShots})
	f.db.with(workspacestate.Workspace{ID: "thread", Kind: workspacestate.WorkspaceKindThread, Dir: worktreeDir(t), Name: "a thread"})

	f.pullOwners["/config"] = "owner"
	f.git.origins = map[string]string{other: "git@github.com:ChessCom/second.git"}
	f.db.sessions["holder"] = sessionstate.Session{Workspace: "holder", ConfigDir: "/outside-the-roster"}
	f.db.sessions["second"] = sessionstate.Session{Workspace: "second", SelectedConfigDir: "/config", ConfigDir: "/outside-the-roster"}
	f.db.defaultModels = map[string]string{"/config": "opus", "/outside-the-roster": "sonnet"}
	f.db.setBypass("holder", sessionstate.QueueBypass{Holds: true, RepoID: "repo-1"})
	f.db.setBypass("waiting", sessionstate.QueueBypass{HeldBy: "holder", RepoID: "repo-1", ParkedVendorSessionID: "parked"})
	f.db.remote = map[ids.WorkspaceID]sessionstate.RemoteControl{"lead": {On: true}}
	f.db.links = map[ids.WorkspaceID][]linkstate.WorkspaceLink{"second": {{URL: "https://example.test/doc", Label: "the design", Shown: true, Owned: true}}}
	f.merge.productionStanding = mergeapi.ProductionStanding{On: true, Lead: "lead", Dir: "/repos/one"}
}

// TestEveryWalkDrawsTheSameViews holds what a start and a landing draw to what
// bringing each workspace up alone draws.
func TestEveryWalkDrawsTheSameViews(t *testing.T) {
	cases := []struct {
		name string
		walk func(*testing.T, *verbs)
	}{
		{name: "the start's two walks", walk: func(t *testing.T, v *verbs) { startWalks(t, v) }},
		{name: "the walk of a daemon that serves", walk: func(t *testing.T, v *verbs) {
			if err := v.PublishRegistry(context.Background()); err != nil {
				t.Fatalf("PublishRegistry: %v", err)
			}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			variedRegistry(t, f)
			alone := drawInto(t, f)
			walkEachAlone(t, f.mutable(t))
			footerDirs, targets := f.footer.dirs, f.feed.pullTargets
			f.footer.dirs, f.feed.pullTargets = nil, nil
			drawn := drawInto(t, f)

			// Act.
			tc.walk(t, f.mutable(t))

			// Assert.
			if len(alone.views.Namings) != 7 || !reflect.DeepEqual(drawn.views, alone.views) {
				t.Errorf("drawn = %+v, want %+v", drawn.views, alone.views)
			}
			if !reflect.DeepEqual(f.footer.dirs, footerDirs) {
				t.Errorf("footer directories = %v, want %v", f.footer.dirs, footerDirs)
			}
			if !reflect.DeepEqual(f.feed.pullTargets, targets) {
				t.Errorf("pull request targets = %v, want %v", f.feed.pullTargets, targets)
			}
		})
	}
}

// TestPublishOpeningViewsBindsOnlyWhatBindViewsDidNot covers a workspace whose
// binding stands, and each change between the two walks that ends one.
func TestPublishOpeningViewsBindsOnlyWhatBindViewsDidNot(t *testing.T) {
	cases := []struct {
		name string
		// before is arranged ahead of BindViews, between after it.
		before, between func(*testing.T, *fixture)
		// binds is how often w1 is bound in all, and origins how many origins
		// are read.
		binds, origins int
	}{
		{name: "nothing changed", binds: 1, origins: 1},
		{name: "the workspace moved", binds: 2, origins: 1,
			between: func(t *testing.T, f *fixture) {
				ws := f.db.workspaces["w1"]
				ws.Dir = worktreeDir(t)
				f.db.with(ws)
			}},
		{name: "its repository moved", binds: 2, origins: 2,
			between: func(t *testing.T, f *fixture) { f.db.repositories[0].Dir = worktreeDir(t) }},
		{name: "it was registered since", binds: 1, origins: 1,
			before: func(_ *testing.T, f *fixture) { delete(f.db.workspaces, "w1") },
			between: func(t *testing.T, f *fixture) {
				f.workspace("w1", worktreeDir(t))
			}},
		{name: "its repository's origin could not be read", binds: 2, origins: 2,
			before:  func(_ *testing.T, f *fixture) { f.git.originErr = errFake },
			between: func(_ *testing.T, f *fixture) { f.git.originErr = nil }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.pullOwners["/config"] = "owner"
			f.workspace("w1", worktreeDir(t))
			if tc.before != nil {
				tc.before(t, f)
			}
			drawn := drawInto(t, f)
			if err := f.verbs.BindViews(context.Background()); err != nil {
				t.Fatalf("BindViews: %v", err)
			}
			if tc.between != nil {
				tc.between(t, f)
			}

			// Act.
			err := f.verbs.PublishOpeningViews(context.Background())

			// Assert.
			if err != nil {
				t.Fatalf("PublishOpeningViews: %v", err)
			}
			if drawn.binds["w1"] != tc.binds || len(f.git.originReads) != tc.origins {
				t.Errorf("binds = %d and origins read = %v, want %d and %d of them", drawn.binds["w1"], f.git.originReads, tc.binds, tc.origins)
			}
			if got, want := drawn.views.Dirs["w1"], f.db.workspaces["w1"].Dir; got != want {
				t.Errorf("bound to %q, want %q", got, want)
			}
			if got := f.feed.pullTargets["w1"]; got == nil || *got != (pullrefs.Target{Owner: "owner", Repo: "fixture-repo"}) {
				t.Errorf("pull request target = %v, want the fixture's repository", got)
			}
		})
	}
}

// TestBringUpMadeLead covers a lead whose owed worktree was just made: its
// topbar holds the naming and the account it publishes on.
func TestBringUpMadeLead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	dir := worktreeDir(t)
	f.workspace("w1", worktreeDir(t))
	f.db.with(workspacestate.Workspace{ID: "docs", Kind: workspacestate.WorkspaceKindRepository, Dir: dir, Repo: "repo-1", Name: "Docs", Leads: workspacestate.SpaceSubsection})
	drawn := drawInto(t, f)

	// Act.
	err := f.verbs.BringUpMadeLead(context.Background(), "docs")

	// Assert.
	if err != nil {
		t.Fatalf("BringUpMadeLead: %v", err)
	}
	if _, account := drawn.views.Account["docs"]; !account || drawn.views.Namings["docs"].Name == "" || drawn.views.Dirs["docs"] != dir {
		t.Fatalf("drawn = %+v, want the lead's directory, naming and account", drawn.views)
	}
}

func TestBringUpMadeLeadRecordsALeadItCannotRead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	drawn := drawInto(t, f)
	f.db.workspaceErr = errFake

	// Act.
	err := f.verbs.BringUpMadeLead(context.Background(), "docs")

	// Assert.
	if !errors.Is(err, errFake) || len(drawn.views.Namings) != 0 {
		t.Fatalf("BringUpMadeLead = %v drawing %+v, want a failure and nothing drawn", err, drawn.views.Namings)
	}
	const message = "could not read the lead whose worktree was just made; its topbar is not drawn"
	if _, ok := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: opRegister, Message: message}); !ok {
		t.Fatalf("records = %+v, want the failed read at ERROR", f.log.logger.Records())
	}
}

// TestBringUpMadeLeadPassesOverALeadForgottenMeanwhile covers a lead deleted
// with its repository between its worktree's settle and its bring-up: nothing is
// drawn, and nothing failed.
func TestBringUpMadeLeadPassesOverALeadForgottenMeanwhile(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	drawn := drawInto(t, f)

	// Act.
	err := f.verbs.BringUpMadeLead(context.Background(), "forgotten")

	// Assert.
	if err != nil || len(drawn.binds) != 0 {
		t.Fatalf("BringUpMadeLead = %v binding %v, want no failure and nothing bound", err, drawn.binds)
	}
	requireRecord(t, f, "info", opRegister, "the workspace was forgotten before its views were brought up; there is nothing to draw")
	if _, failed := dlog.FindRecord(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError}); failed {
		t.Fatalf("records = %+v, want none at ERROR", f.log.logger.Records())
	}
}

// TestPublishRegistryPassesOverAWorkspaceForgottenMeanwhile covers one deleted
// after the walk read the arrangement and before it reached it.
func TestPublishRegistryPassesOverAWorkspaceForgottenMeanwhile(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	f.workspace("w2", worktreeDir(t))
	drawn := drawInto(t, f)
	f.db.afterReadArrangement = func() { delete(f.db.workspaces, "w1") }

	// Act.
	err := f.verbs.PublishRegistry(context.Background())

	// Assert.
	if err != nil || drawn.binds["w1"] != 0 || drawn.binds["w2"] != 1 {
		t.Fatalf("PublishRegistry = %v binding %v, want w2 alone bound", err, drawn.binds)
	}
}

func TestPublishRegistryRecordsAWorkspaceItCannotReadAgain(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	drawInto(t, f)
	f.db.afterReadArrangement = func() { f.db.workspaceErr = errFake }

	// Act.
	err := f.verbs.PublishRegistry(context.Background())

	// Assert.
	if !errors.Is(err, errFake) {
		t.Fatalf("PublishRegistry = %v, want %v", err, errFake)
	}
	requireRecord(t, f, "error", opRegister, "could not read the workspace again to bring its views up")
}

// TestNoRowIsDeletedWhileItsViewsAreBroughtUp pins both halves of
// verbs.rowDeletions: a deletion cannot begin at any read a bring-up makes, and
// no bring-up can begin while rows are being deleted.
func TestNoRowIsDeletedWhileItsViewsAreBroughtUp(t *testing.T) {
	bringUps := map[string]func(*fixture) error{
		"a made lead's":      func(f *fixture) error { return f.verbs.BringUpMadeLead(context.Background(), "w1") },
		"the serving walk's": func(f *fixture) error { return f.verbs.PublishRegistry(context.Background()) },
	}
	for name, bringUp := range bringUps {
		t.Run("bring-up: "+name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", worktreeDir(t))
			drawInto(t, f)
			v := f.mutable(t)
			reads := 0
			f.db.onWorkspace = func() {
				reads++
				if v.rowDeletions.TryLock() {
					v.rowDeletions.Unlock()
					t.Error("a deletion could begin while the views were brought up")
				}
			}

			// Act.
			err := bringUp(f)

			// Assert.
			if err != nil || reads == 0 {
				t.Fatalf("bring-up = %v over %d reads, want the row read", err, reads)
			}
			if !v.rowDeletions.TryLock() {
				t.Fatal("the row is still held after the bring-up")
			}
		})
	}
	deletions := map[string]func(*testing.T, *fixture) error{
		"a repository's forget": func(t *testing.T, f *fixture) error {
			repo, _ := forgettableRepository(t, f, "repo-a", "", 1)
			pointGitAt(f, repo.Dir)
			_, err := f.verbs.ForgetRepository(context.Background(), repoFile(t, repo.Dir))
			return err
		},
		"a purge": func(t *testing.T, f *fixture) error {
			return purgeOf(f, f.threadToPurge(t))
		},
	}
	for name, deletion := range deletions {
		t.Run("deletion: "+name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			v := f.mutable(t)
			deleted := 0
			f.db.onDeleteRows = func() {
				deleted++
				if v.rowDeletions.TryRLock() {
					v.rowDeletions.RUnlock()
					t.Error("a bring-up could begin while the rows were deleted")
				}
			}

			// Act.
			err := deletion(t, f)

			// Assert.
			if err != nil || deleted != 1 {
				t.Fatalf("deletion = %v, run %d times, want once", err, deleted)
			}
			if !v.rowDeletions.TryRLock() {
				t.Fatal("the rows are still held after the deletion")
			}
		})
	}
}

func TestPublishOpeningViewsBindsEveryWorkspaceWithNoBindViewsBeforeIt(t *testing.T) {
	// Arrange: the first opening walk uses up what BindViews bound.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	startWalks(t, f.verbs)
	drawn := drawInto(t, f)

	// Act.
	err := f.verbs.PublishOpeningViews(context.Background())

	// Assert.
	if err != nil || drawn.binds["w1"] != 1 {
		t.Fatalf("PublishOpeningViews = %v with %d binds, want one", err, drawn.binds["w1"])
	}
}

func TestBindViewsThatFailedRemembersNoBinding(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	f.summaries.err = errFake

	// Act.
	err := f.verbs.BindViews(context.Background())

	// Assert.
	if !errors.Is(err, errFake) || f.mutable(t).startBound != nil {
		t.Fatalf("BindViews = %v remembering %v, want the failure and nothing", err, f.mutable(t).startBound)
	}
}

// TestPublishOpeningViewsDrawsRowsWrittenWhileItWalks covers a workspace's name
// and each of its own rows, written after the walk read them, by a thread the boot
// opened or a session it adopted, whose own install the walk then overwrote.
func TestPublishOpeningViewsDrawsRowsWrittenWhileItWalks(t *testing.T) {
	link := linkstate.WorkspaceLink{URL: "https://example.test/doc", Label: "the design", Shown: true}
	cases := []struct {
		name  string
		write func(*fixture)
		drawn func(drawnViews) bool
	}{
		{name: "its name",
			write: func(f *fixture) {
				ws := f.db.workspaces["w1"]
				ws.Name = "named since"
				f.db.with(ws)
			},
			drawn: func(v drawnViews) bool { return v.Namings["w1"].Name == "named since" }},
		{name: "its account root",
			write: func(f *fixture) {
				f.db.sessions["w1"] = sessionstate.Session{Workspace: "w1", SelectedConfigDir: "/chosen"}
			},
			drawn: func(v drawnViews) bool {
				return v.Account["w1"].ConfigDir == "/chosen" && v.Namings["w1"].ConfigDir == "/chosen"
			}},
		{name: "its remote-control mode",
			write: func(f *fixture) { f.db.remote = map[ids.WorkspaceID]sessionstate.RemoteControl{"w1": {On: true}} },
			drawn: func(v drawnViews) bool { return v.Namings["w1"].RemoteControl }},
		{name: "its queue bypass standing",
			write: func(f *fixture) { f.db.setBypass("w1", sessionstate.QueueBypass{Holds: true}) },
			drawn: func(v drawnViews) bool { return v.Namings["w1"].QueueBypass.Holds }},
		{name: "its links",
			write: func(f *fixture) { f.db.links = map[ids.WorkspaceID][]linkstate.WorkspaceLink{"w1": {link}} },
			drawn: func(v drawnViews) bool {
				return reflect.DeepEqual(v.Links["w1"], ShownLinks([]linkstate.WorkspaceLink{link}))
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange: the write lands once w1's naming is drawn, or, for its
			// links, once the walk has read them.
			f := newFixture(t)
			f.workspace("w1", worktreeDir(t))
			f.workspace("w2", worktreeDir(t))
			drawn := drawInto(t, f)
			written := false
			drawn.onNaming = func(ws ids.WorkspaceID) {
				if ws == "w1" && !written {
					written = true
					tc.write(f)
				}
			}

			// Act.
			startWalks(t, f.verbs)

			// Assert.
			if !written || !tc.drawn(drawn.views) {
				t.Fatalf("drawn = %+v, want what was written while it walked (written: %t)", drawn.views, written)
			}
			if drawn.binds["w1"] != 1 {
				t.Errorf("w1 was bound %d times, want once: a changed row rebinds nothing", drawn.binds["w1"])
			}
		})
	}
}

func TestPublishOpeningViewsReadsAgainUntilNothingChanges(t *testing.T) {
	// Arrange: the redraw of the first change meets a second.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	drawn := drawInto(t, f)
	namings := 0
	drawn.onNaming = func(ids.WorkspaceID) {
		namings++
		switch namings {
		case 1:
			f.db.setBypass("w1", sessionstate.QueueBypass{Holds: true})
		case 2:
			f.db.setBypass("w1", sessionstate.QueueBypass{Holds: false, ParkedVendorSessionID: "parked"})
		}
	}

	// Act.
	startWalks(t, f.verbs)

	// Assert.
	if got := drawn.views.Namings["w1"].QueueBypass; namings != 3 || got.Holds || len(got.Offers) != 4 {
		t.Fatalf("bypass chip = %+v after %d namings, want the second change drawn by the third", got, namings)
	}
}

func TestPublishOpeningViewsDrawsASummaryWrittenWhileItWalks(t *testing.T) {
	first := wssummary.Stored{Summary: workspacestate.WorkspaceSummary{Short: "the work"}, Activity: "Read the code."}
	cases := []struct {
		name string
		then map[ids.WorkspaceID]wssummary.Stored
	}{
		{name: "one replaced", then: map[ids.WorkspaceID]wssummary.Stored{"w1": {Summary: workspacestate.WorkspaceSummary{Short: "other work"}}}},
		{name: "one cleared", then: map[ids.WorkspaceID]wssummary.Stored{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", worktreeDir(t))
			f.summaries.stored = map[ids.WorkspaceID]wssummary.Stored{"w1": first}
			drawInto(t, f).onNaming = func(ids.WorkspaceID) { f.summaries.stored = tc.then }

			// Act.
			startWalks(t, f.verbs)

			// Assert.
			want := []drawnSummary{{ws: "w1", stored: first}, {ws: "w1", drawn: first, stored: tc.then["w1"]}}
			if !reflect.DeepEqual(f.summaries.draws, want) {
				t.Fatalf("draws = %+v, want %+v", f.summaries.draws, want)
			}
		})
	}
}

func TestPublishOpeningViewsPassesOverAWorkspaceDeletedWhileItWalks(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	namings := 0
	drawInto(t, f).onNaming = func(ids.WorkspaceID) {
		namings++
		delete(f.db.workspaces, "w1")
		f.db.links = map[ids.WorkspaceID][]linkstate.WorkspaceLink{"w1": {{URL: "https://example.test/doc"}}}
	}

	// Act.
	startWalks(t, f.verbs)

	// Assert.
	if namings != 1 || len(errorsOf(f)) != 0 {
		t.Fatalf("w1 was named %d times with errors %v, want once and none", namings, errorsOf(f))
	}
}

// errorsOf is every ERROR the fixture's verbs recorded.
func errorsOf(f *fixture) []dlog.Record {
	return dlog.FilterRecords(f.log.logger.Records(), dlog.RecordQuery{Level: dlog.LevelError})
}

// TestPublishOpeningViewsAnswersAFailedReadOfTheOwnRows covers each batched
// read, at the walk's first read of the rows and at its second.
func TestPublishOpeningViewsAnswersAFailedReadOfTheOwnRows(t *testing.T) {
	kinds := []struct {
		rows string
		fail func(*fixture)
		// recorded is false for the summaries, which their own keeper records
		// and the fake does not.
		recorded bool
	}{
		{rows: "session records", fail: func(f *fixture) { f.db.sessionErr = errFake }, recorded: true},
		{rows: "remote-control modes", fail: func(f *fixture) { f.db.remoteErr = errFake }, recorded: true},
		{rows: "queue bypass standings", fail: func(f *fixture) { f.db.bypassErr = errFake }, recorded: true},
		{rows: "links", fail: func(f *fixture) { f.db.linksReadErr = errFake }, recorded: true},
		{rows: "summaries", fail: func(f *fixture) { f.summaries.err = errFake }},
	}
	for _, kind := range kinds {
		for _, again := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, read again: %t", kind.rows, again), func(t *testing.T) {
				// Arrange.
				f := newFixture(t)
				f.workspace("w1", worktreeDir(t))
				drawn := drawInto(t, f)
				if again {
					drawn.onNaming = func(ids.WorkspaceID) { kind.fail(f) }
				} else {
					kind.fail(f)
				}

				// Act.
				err := f.verbs.PublishOpeningViews(context.Background())

				// Assert.
				if !errors.Is(err, errFake) || !strings.Contains(err.Error(), "publish the opening roster: read the workspaces' "+kind.rows) {
					t.Fatalf("PublishOpeningViews = %v, want the failed read named", err)
				}
				recorded := recordsAt(f.log, opRegister, dlog.LevelError)
				if !kind.recorded {
					if len(recorded) != 0 {
						t.Fatalf("errors = %v, want none beside the keeper's own", recorded)
					}
					return
				}
				if len(recorded) != 1 || recorded[0]["rows"] != kind.rows || recorded[0]["cause"] != errFake.Error() {
					t.Fatalf("errors = %v, want the one read of the %s", recorded, kind.rows)
				}
			})
		}
	}
}

// TestPublishOpeningViewsAnswersAFailedNaming covers a naming that fails for a
// workspace BindViews bound, one the opening walk binds, and one drawn again.
func TestPublishOpeningViewsAnswersAFailedNaming(t *testing.T) {
	cases := []struct {
		name string
		// bound runs BindViews first; again fails only the redraw.
		bound, again bool
	}{
		{name: "a workspace already bound", bound: true},
		{name: "a workspace the walk binds"},
		{name: "a workspace drawn again", bound: true, again: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.workspace("w1", worktreeDir(t))
			drawn := drawInto(t, f)
			if tc.bound {
				if err := f.verbs.BindViews(context.Background()); err != nil {
					t.Fatalf("BindViews: %v", err)
				}
			}
			if tc.again {
				drawn.onNaming = func(ids.WorkspaceID) {
					f.db.sessions["w1"] = sessionstate.Session{Workspace: "w1", SelectedConfigDir: "/chosen"}
					f.db.defaultModelErr = errFake
				}
			} else {
				f.db.defaultModelErr = errFake
			}

			// Act.
			err := f.verbs.PublishOpeningViews(context.Background())

			// Assert.
			if !errors.Is(err, errFake) || !strings.Contains(err.Error(), `publish the opening roster: publish the naming of "w1"`) {
				t.Fatalf("PublishOpeningViews = %v, want the naming's failure", err)
			}
			if recorded := recordsAt(f.log, opRegister, dlog.LevelError); len(recorded) != 1 {
				t.Fatalf("errors = %v, want one", recorded)
			}
		})
	}
}

func TestPublishOpeningViewsIsTimedByKindOfRead(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	f.workspace("w2", worktreeDir(t))
	drawInto(t, f)
	if err := f.verbs.BindViews(context.Background()); err != nil {
		t.Fatalf("BindViews: %v", err)
	}
	steps := tickingRecorder()

	// Act.
	err := f.verbs.PublishOpeningViews(startsteps.With(context.Background(), steps))
	_, taken := steps.End()

	// Assert.
	want := map[string]int{
		"arrangement": 1, "stat": 1, "production_standings": 1, "repositories": 1, "install_roster": 1,
		"sessions": 1, "remote_control": 1, "queue_bypass": 1, "links": 1, "summaries": 1,
		"account_roster": 1, "default_model": 1, "effort_settings": 1,
		// Four directories: the two workspaces', and the made-up repository and
		// merge queue leads', which owe theirs and are brought up no further.
		"directories": 4, "draw_account": 2, "draw_naming": 2, "draw_links": 2,
		"read_again": 1, "read_again.workspaces": 1, "read_again.sessions": 1, "read_again.remote_control": 1,
		"read_again.queue_bypass": 1, "read_again.links": 1, "read_again.summaries": 1,
	}
	if got := entered(taken); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("PublishOpeningViews = %v through steps %v, want %v", err, got, want)
	}
}

// TestPublishRegistryReadsEachWorkspacesRowsAsItReachesIt holds a serving
// daemon's walk to rows as they stand: one written while the walk runs, before
// it reaches the read, is what it draws.
func TestPublishRegistryReadsEachWorkspacesRowsAsItReachesIt(t *testing.T) {
	// Arrange: the account is drawn before the remote-control mode is read.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	drawn := drawInto(t, f)
	drawn.onAccount = func(ids.WorkspaceID) {
		f.db.remote = map[ids.WorkspaceID]sessionstate.RemoteControl{"w1": {On: true}}
	}

	// Act.
	err := f.verbs.PublishRegistry(context.Background())

	// Assert.
	if err != nil || !drawn.views.Namings["w1"].RemoteControl {
		t.Fatalf("PublishRegistry = %v drawing %+v, want the mode written while it walked", err, drawn.views.Namings["w1"])
	}
}

// TestAFailedOriginReadUnlinksOneWorkspace covers an origin whose first read
// fails and whose next is answered: the workspace whose bind met the failure links
// nowhere until it is bound again, and no other is touched.
func TestAFailedOriginReadUnlinksOneWorkspace(t *testing.T) {
	cases := []struct {
		name string
		walk func(*testing.T, *fixture)
		// linked is how many of the three workspaces the walk leaves linked, and
		// binds how often they were bound in all.
		linked, binds int
	}{
		{name: "a serving daemon's walk", linked: 2, binds: 3, walk: func(t *testing.T, f *fixture) {
			if err := f.verbs.PublishRegistry(context.Background()); err != nil {
				t.Fatalf("PublishRegistry: %v", err)
			}
		}},
		{name: "the start's, whose second walk binds it again", linked: 3, binds: 4, walk: func(t *testing.T, f *fixture) {
			startWalks(t, f.verbs)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			f := newFixture(t)
			f.pullOwners["/config"] = "owner"
			for _, id := range []ids.WorkspaceID{"w1", "w2", "w3"} {
				f.workspace(id, worktreeDir(t))
			}
			f.git.onOriginRead = func() {
				f.git.originErr = nil
				if len(f.git.originReads) == 1 {
					f.git.originErr = errFake
				}
			}
			drawn := drawInto(t, f)

			// Act.
			tc.walk(t, f)

			// Assert.
			linked, binds := 0, 0
			for _, target := range f.feed.pullTargets {
				if target != nil {
					linked++
				}
			}
			for _, count := range drawn.binds {
				binds += count
			}
			if linked != tc.linked || binds != tc.binds || len(f.git.originReads) != 2 {
				t.Fatalf("%d linked by %d binds and %d origin reads, want %d by %d and 2", linked, binds, len(f.git.originReads), tc.linked, tc.binds)
			}
		})
	}
}

func TestPublishRegistryReadsEachRepositorysOriginOnce(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	for _, id := range []ids.WorkspaceID{"w1", "w2", "w3"} {
		f.workspace(id, worktreeDir(t))
	}
	drawn := drawInto(t, f)

	// Act.
	err := f.verbs.PublishRegistry(context.Background())

	// Assert.
	if want := []string{f.db.repositories[0].Dir}; err != nil || !slices.Equal(f.git.originReads, want) || len(drawn.binds) != 3 {
		t.Fatalf("PublishRegistry = %v reading origins %v for %d binds, want %v for 3", err, f.git.originReads, len(drawn.binds), want)
	}
}

func TestAnswersAskAQuestionUntilItIsAnswered(t *testing.T) {
	// Arrange: the first read fails.
	kept, reads := answers[string, int]{}, 0
	read := func() (int, error) {
		reads++
		if reads == 1 {
			return 0, errFake
		}
		return reads, nil
	}

	// Act.
	_, failed := kept.ask("a", read)
	answered, err := kept.ask("a", read)
	again, againErr := kept.ask("a", read)
	other, otherErr := kept.ask("b", read)

	// Assert.
	if !errors.Is(failed, errFake) || err != nil || againErr != nil || otherErr != nil {
		t.Fatalf("errors = %v, %v, %v, %v, want the first read's alone", failed, err, againErr, otherErr)
	}
	if answered != 2 || again != 2 || other != 3 {
		t.Fatalf("answers = %d, %d and %d, want 2 kept and 3 for the other question", answered, again, other)
	}
}

func TestPublishOpeningViewsReadsNoRowOfAWorkspaceWhoseDirectoryIsGone(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	gone := f.workspace("gone", worktreeDir(t))
	gone.Dir, gone.Finished = filepath.Join(gone.Dir, "gone"), true
	f.db.with(gone)
	drawInto(t, f)

	// Act.
	err := f.verbs.PublishOpeningViews(context.Background())

	// Assert: the summaries are asked of the same workspaces every row is.
	want := [][]ids.WorkspaceID{{"w1"}, {"w1"}}
	if err != nil || !reflect.DeepEqual(f.summaries.storedReads, want) {
		t.Fatalf("PublishOpeningViews = %v reading the rows of %v, want %v", err, f.summaries.storedReads, want)
	}
}

// openingWalkOver is the start's walk over a workspace whose rows it has not
// read, as of one whose directory was made after they were.
func openingWalkOver(t *testing.T, f *fixture) *openingWalk {
	t.Helper()
	v := f.mutable(t)
	return &openingWalk{v: v, bindings: newStartBindings(), walked: map[ids.WorkspaceID]bool{}, facts: v.openingFactsOver(nil, nil, map[ids.WorkspaceID]ownRows{})}
}

func TestTheOpeningWalkReadsTheRowsOfAWorkspaceItHasNoneOf(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := f.workspace("w1", worktreeDir(t))
	f.db.remote = map[ids.WorkspaceID]sessionstate.RemoteControl{"w1": {On: true}}
	drawn := drawInto(t, f)
	walk := openingWalkOver(t, f)

	// Act.
	err := walk.bringUp(context.Background(), f.log.Global(), ws)

	// Assert.
	if err != nil || !drawn.views.Namings["w1"].RemoteControl {
		t.Fatalf("bringUp = %v drawing %+v, want its own rows drawn", err, drawn.views.Namings["w1"])
	}
}

func TestTheOpeningWalkAnswersAFailedReadOfTheRowsItHasNoneOf(t *testing.T) {
	// Arrange.
	f := newFixture(t)
	ws := f.workspace("w1", worktreeDir(t))
	f.db.remoteErr = errFake
	walk := openingWalkOver(t, f)

	// Act.
	err := walk.bringUp(context.Background(), f.log.Global(), ws)

	// Assert.
	if recorded := recordsAt(f.log, opRegister, dlog.LevelError); !errors.Is(err, errFake) || len(recorded) != 1 {
		t.Fatalf("bringUp = %v recording %v, want the read's failure recorded once", err, recorded)
	}
}

func TestPublishOpeningViewsAnswersAFailedSecondListing(t *testing.T) {
	// Arrange: the listing fails only once the views are drawn.
	f := newFixture(t)
	f.workspace("w1", worktreeDir(t))
	drawInto(t, f).onNaming = func(ids.WorkspaceID) { f.db.listWorkspacesErr = errFake }

	// Act.
	err := f.verbs.PublishOpeningViews(context.Background())

	// Assert.
	if !errors.Is(err, errFake) || !strings.Contains(err.Error(), "publish the opening roster: list the workspaces again") {
		t.Fatalf("PublishOpeningViews = %v, want the listing's failure", err)
	}
	if recorded := recordsAt(f.log, opRegister, dlog.LevelError); len(recorded) != 1 || recorded[0]["cause"] != errFake.Error() {
		t.Fatalf("errors = %v, want the one listing", recorded)
	}
}

func TestOwnRowsAreRegisteredOnlyWhenEveryReadHeldTheWorkspace(t *testing.T) {
	cases := []struct {
		name string
		rows ownRows
		want bool
	}{
		{name: "held throughout", rows: ownRows{remoteControl: &sessionstate.RemoteControl{}, queueBypass: &sessionstate.QueueBypass{}}, want: true},
		{name: "deleted between the two reads", rows: ownRows{remoteControl: &sessionstate.RemoteControl{}}},
		{name: "deleted ahead of both"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act.
			got := tc.rows.registered()

			// Assert.
			if got != tc.want {
				t.Fatalf("registered = %t, want %t", got, tc.want)
			}
		})
	}
}

// TestOpeningFactsAnswerNotFoundForAWorkspaceTheRegistryDropped is the arm of a
// workspace deleted between the read of the roster and the read of its rows.
func TestOpeningFactsAnswerNotFoundForAWorkspaceTheRegistryDropped(t *testing.T) {
	cases := []struct {
		name string
		read func(*openingFacts) error
	}{
		{name: "its remote-control mode", read: func(f *openingFacts) error {
			_, err := f.remoteControl(context.Background(), "w1")
			return err
		}},
		{name: "its queue bypass standing", read: func(f *openingFacts) error {
			_, err := f.queueBypass(context.Background(), "w1")
			return err
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			facts := &openingFacts{rows: map[ids.WorkspaceID]ownRows{"w1": {}}}

			// Act.
			err := tc.read(facts)

			// Assert.
			if !errors.Is(err, state.ErrNotFound) || !strings.Contains(err.Error(), "w1") {
				t.Fatalf("read = %v, want wsm.ErrNotFound naming w1", err)
			}
		})
	}
}
