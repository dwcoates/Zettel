package workspace

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/ids"
	"zettel/daemon/internal/registryfollow"
	"zettel/daemon/internal/state/sessionstate"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/tempdirs/tempdirstest"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wsm/wsmtest"
)

// twoDaemons is one state file held by two daemons, as a handover's is: the
// OLDER one is its store handle alone, whose writes stand for the verbs that
// daemon serves, and the NEWER one is the verbs under test, over a handle of
// its own, with the follower that brings its roster in line.
type twoDaemons struct {
	*fixture
	older    wsm.DB
	newer    wsm.DB
	follower *registryfollow.Follower
	// path is the state file.
	path string
	// ws is a workspace on a linked worktree, registered by the older daemon.
	ws ids.WorkspaceID
	// followed counts the older daemon's writes the newer one took.
	followed int
}

// openHandle opens one daemon's handle on the state file at PATH.
func openHandle(t *testing.T, path string) wsm.DB {
	t.Helper()
	return wsmtest.OpenFile(t, path, wsm.WithTemporaryGuard(tempdirstest.Guard(t)))
}

// newTwoDaemons is the two daemons with the workspace registered, before the
// newer one's follower has made its first check.
func newTwoDaemons(t *testing.T) *twoDaemons {
	t.Helper()
	path := filepath.Join(t.TempDir(), "wsm.db")
	d := &twoDaemons{fixture: newFixture(t), older: openHandle(t, path), path: path}
	d.newer = openHandle(t, path)
	d.mutable(t).deps.DB = d.newer
	repo := t.TempDir()
	for _, dir := range []string{repo, t.TempDir()} {
		ws, _, err := d.older.RegisterWorkspace(context.Background(), dir, workspacestate.RegisterFacts{
			Name: "before", Branch: "feature", ParentBranch: "master", RepoDir: repo,
		})
		if err != nil {
			t.Fatalf("RegisterWorkspace: %v", err)
		}
		d.ws = ws.ID
	}
	follower, err := registryfollow.New(registryfollow.Deps{
		Stamps: d.newer, Follow: d.verbs.FollowStoredRegistry, Followed: func() { d.followed++ }, Changes: d.newer.Changes, Log: dlog.NewTestLogger(),
	})
	if err != nil {
		t.Fatalf("registryfollow.New: %v", err)
	}
	d.follower = follower
	return d
}

// check runs one check of the newer daemon's follower, as a commit wakes it.
func (d *twoDaemons) check(t *testing.T) {
	t.Helper()
	if err := d.follower.Check(context.Background()); err != nil {
		t.Fatalf("Check: %v", err)
	}
}

// drawn is the workspace's row in the registry the newer daemon's roster last
// took.
func (d *twoDaemons) drawn(t *testing.T) workspacestate.Workspace {
	t.Helper()
	if len(d.sidebar.registries) == 0 {
		t.Fatal("the roster took no registry")
	}
	for _, ws := range d.sidebar.registries[len(d.sidebar.registries)-1].Workspaces {
		if ws.ID == d.ws {
			return ws
		}
	}
	t.Fatalf("the roster's registry carries no workspace %q", d.ws)
	return workspacestate.Workspace{}
}

func TestAnotherDaemonsRegistryWriteReachesThisRoster(t *testing.T) {
	high := workspacestate.Priority(1)
	tests := []struct {
		name  string
		write func(ctx context.Context, older wsm.DB, ws ids.WorkspaceID) error
		drawn func(ws workspacestate.Workspace) bool
	}{
		{
			name: "a rename",
			write: func(ctx context.Context, older wsm.DB, ws ids.WorkspaceID) error {
				return older.SetName(ctx, ws, "after")
			},
			drawn: func(ws workspacestate.Workspace) bool { return ws.Name == "after" },
		},
		{
			name: "a priority",
			write: func(ctx context.Context, older wsm.DB, ws ids.WorkspaceID) error {
				return older.SetPriority(ctx, ws, &high)
			},
			drawn: func(ws workspacestate.Workspace) bool { return ws.Priority != nil && *ws.Priority == high },
		},
		{
			name: "a move into the backlog",
			write: func(ctx context.Context, older wsm.DB, ws ids.WorkspaceID) error {
				return older.SetBacklogged(ctx, ws, true, time.Unix(1, 0))
			},
			drawn: func(ws workspacestate.Workspace) bool { return ws.Backlogged },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange: the newer daemon's roster stands, and its follower has
			// answered for everything written so far.
			d := newTwoDaemons(t)
			d.check(t)

			// Act.
			if err := tt.write(context.Background(), d.older, d.ws); err != nil {
				t.Fatalf("the older daemon's write: %v", err)
			}
			d.check(t)

			// Assert.
			if got := d.drawn(t); !tt.drawn(got) {
				t.Fatalf("the newer daemon's roster draws %+v, want the older daemon's write", got)
			}
		})
	}
}

func TestADaemonThatStartsAfterTheWriteDrawsIt(t *testing.T) {
	// Arrange: the older daemon wrote before the newer one's first check.
	d := newTwoDaemons(t)
	if err := d.older.SetName(context.Background(), d.ws, "after"); err != nil {
		t.Fatalf("SetName: %v", err)
	}

	// Act.
	d.check(t)

	// Assert.
	if got := d.drawn(t).Name; got != "after" {
		t.Fatalf("the newer daemon's roster draws the name %q, want %q", got, "after")
	}
}

// TestACommitWithNothingToFollowPublishesNothing covers the commits that wake
// the follower and are no other daemon's registry write.
func TestACommitWithNothingToFollowPublishesNothing(t *testing.T) {
	tests := []struct {
		name  string
		write func(ctx context.Context, d *twoDaemons) error
	}{
		{name: "none", write: func(context.Context, *twoDaemons) error { return nil }},
		{name: "another daemon's, elsewhere", write: func(ctx context.Context, d *twoDaemons) error {
			return d.older.PutFeedTextScale(ctx, 1.5)
		}},
		{name: "this daemon's own registry write", write: func(ctx context.Context, d *twoDaemons) error {
			return d.newer.SetName(ctx, d.ws, "after")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			d := newTwoDaemons(t)
			d.check(t)
			published := len(d.sidebar.calls)
			if err := tt.write(context.Background(), d); err != nil {
				t.Fatalf("write: %v", err)
			}

			// Act.
			d.check(t)

			// Assert.
			if got := d.sidebar.calls[published:]; len(got) != 0 {
				t.Fatalf("roster calls = %v, want none", got)
			}
		})
	}
}

// writesBeforeTasks is a store handle that has another daemon write once, just
// before its tasks are read.
type writesBeforeTasks struct {
	wsm.DB
	write func()
}

func (d *writesBeforeTasks) Tasks(ctx context.Context) ([]workspacestate.Task, error) {
	if write := d.write; write != nil {
		d.write = nil
		write()
	}
	return d.DB.Tasks(ctx)
}

// TestARegistryIsOfTheOneStateItsRevisionNames: another daemon writes while the
// registry is read. The part read after the write is no newer than the
// revision, and the next check takes the write.
func TestARegistryIsOfTheOneStateItsRevisionNames(t *testing.T) {
	// Arrange.
	d := newTwoDaemons(t)
	d.mutable(t).deps.DB = &writesBeforeTasks{DB: d.newer, write: func() {
		if _, err := d.older.CreateTask(context.Background(), "a task"); err != nil {
			t.Errorf("CreateTask: %v", err)
		}
	}}

	// Act.
	d.check(t)
	first := len(d.sidebar.registries)
	d.check(t)

	// Assert.
	if first != 1 || len(d.sidebar.registries) != 2 {
		t.Fatalf("the roster took %d registries and then %d, want one from each check", first, len(d.sidebar.registries)-first)
	}
	read, followed := d.sidebar.registries[0], d.sidebar.registries[1]
	if len(read.Tasks) != 0 || len(followed.Tasks) != 1 || followed.Revision <= read.Revision {
		t.Fatalf("read %d tasks at revision %d, then %d at %d; want the task with its own revision alone",
			len(read.Tasks), read.Revision, len(followed.Tasks), followed.Revision)
	}
}

// letGo is a store handle that runs LETTING at the end of each InOneRead, while
// the read still holds the store.
type letGo struct {
	wsm.DB
	letting func()
}

func (d *letGo) InOneRead(ctx context.Context, fn func(context.Context) error) error {
	return d.DB.InOneRead(ctx, func(ctx context.Context) error {
		defer d.letting()
		return fn(ctx)
	})
}

// TestTheRegistryIsComposedAfterTheStoreIsLetGo: composing asks the filesystem
// for each repository's directory, which may never answer. A repository whose
// directory is gone shows when it was asked.
func TestTheRegistryIsComposedAfterTheStoreIsLetGo(t *testing.T) {
	// Arrange.
	d := newTwoDaemons(t)
	repositories, err := d.newer.ListRepositories(context.Background())
	if err != nil || len(repositories) != 1 {
		t.Fatalf("ListRepositories = (%v, %v), want the one", repositories, err)
	}
	if err := os.RemoveAll(repositories[0].Dir); err != nil {
		t.Fatal(err)
	}
	log := dlog.NewTestLogger()
	gone := func() bool {
		_, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "debug", Operation: opRoster, Message: "the repository's directory is gone; it is not published in the roster"})
		return ok
	}
	askedWhileHeld := false
	v := d.mutable(t)
	v.deps.DB = &letGo{DB: d.newer, letting: func() { askedWhileHeld = gone() }}

	// Act.
	reg, err := v.readRegistry(context.Background(), log, "daemon.workspace.test")

	// Assert.
	if err != nil || len(reg.Repositories) != 0 || !gone() {
		t.Fatalf("readRegistry = (%v, %v), want the repository left out, and recorded", reg.Repositories, err)
	}
	if askedWhileHeld {
		t.Fatal("the filesystem was asked while the read held the store")
	}
}

// TestTheRegistryIsReadFromFollowedTablesAlone hides every table of the state
// file whose writes do not move the registry's revision, and reads the
// registry with a row of each kind it draws stored. A read that starts to draw
// on such a table fails here, naming it: another daemon's write to it would
// never reach this roster. The Watcher's rows are another file's, which no
// daemon writes, so they are no part of this.
func TestTheRegistryIsReadFromFollowedTablesAlone(t *testing.T) {
	// Arrange: a raw connection beside the daemons', with the engine's rewrite
	// of the names a trigger or a foreign key holds switched off.
	d := newTwoDaemons(t)
	ctx := context.Background()
	record, err := d.older.Workspace(ctx, d.ws)
	if err != nil {
		t.Fatalf("Workspace: %v", err)
	}
	if _, err := d.older.CreateSubsection(ctx, record.Repo, "a subsection"); err != nil {
		t.Fatalf("CreateSubsection: %v", err)
	}
	if _, err := d.older.CreateTask(ctx, "a task"); err != nil {
		t.Fatalf("CreateTask: %v", err)
	}
	if err := d.older.PutSession(ctx, sessionstate.Session{Workspace: d.ws, HostSessionID: "host", ConfigDir: "/account", StartedAt: time.Unix(1, 0)}); err != nil {
		t.Fatalf("PutSession: %v", err)
	}
	raw, err := sql.Open("sqlite", "file:"+d.path+"?_pragma=legacy_alter_table(1)&_pragma=foreign_keys(0)")
	if err != nil {
		t.Fatalf("open the raw connection: %v", err)
	}
	t.Cleanup(func() { raw.Close() })
	raw.SetMaxOpenConns(1)
	var followed, unfollowed []string
	rows, err := raw.Query(`SELECT name, (SELECT count(*) FROM sqlite_master AS made WHERE made.type = 'trigger' AND made.tbl_name = held.name
		AND made.sql LIKE '%UPDATE registry_revision%') FROM sqlite_master AS held WHERE type = 'table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	for rows.Next() {
		var name string
		var triggers int
		if err := rows.Scan(&name, &triggers); err != nil {
			t.Fatalf("scan a table: %v", err)
		}
		switch {
		case name == "registry_revision":
		case triggers == 0:
			unfollowed = append(unfollowed, name)
		case triggers == 3:
			followed = append(followed, name)
		default:
			t.Fatalf("table %s has %d triggers that move the revision, want one each for insert, update and delete", name, triggers)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatalf("list the tables: %v", err)
	}
	if len(followed) == 0 || len(unfollowed) == 0 {
		t.Fatalf("followed tables %v and others %v, want some of each", followed, unfollowed)
	}
	for _, name := range unfollowed {
		if _, err := raw.Exec(`ALTER TABLE "` + name + `" RENAME TO "` + name + `_hidden"`); err != nil {
			t.Fatalf("hide %s: %v", name, err)
		}
	}

	// Act.
	_, err = d.mutable(t).readRegistry(ctx, dlog.NewTestLogger(), opRegister)

	// Assert.
	if err != nil {
		t.Fatalf("the registry reads a table whose writes do not move its revision (give it a layout step with wsm's registryTriggersDDL): %v", err)
	}
}

// A CHILD THAT FINISHES ON THE OTHER DAEMON raises that daemon's edges alone,
// so the daemon serving the parent hears of it by following the registry.
func TestAChildFinishedByAnotherDaemonIsToldToTheOneItsParentWaitsIn(t *testing.T) {
	// Arrange
	d := newTwoDaemons(t)
	d.check(t)

	// Act
	if err := d.older.MarkFinished(context.Background(), d.ws, workspacestate.Finish{At: time.Unix(1, 0), By: workspacestate.FinishByUser, Outcome: workspacestate.OutcomeDelivered}); err != nil {
		t.Fatalf("MarkFinished: %v", err)
	}
	d.check(t)

	// Assert
	if d.followed != 1 {
		t.Fatalf("told of %d of the other daemon's writes, want the finish", d.followed)
	}
}
