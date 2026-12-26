// Package watcherstoretest opens a Watcher store over a real daemon store
// for a test: the attach reads the daemon's own schema, so a test cannot pass
// over a table the daemon does not have.
//
// THE DAEMON'S FILE IS CREATED ONCE PER TEST BINARY, and every case opens its
// own copy of it (wsmtest.FreshFile).
package watcherstoretest

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/state/workspacestate"
	"zettel/daemon/internal/stateroot"
	"zettel/daemon/internal/tempdirs"
	"zettel/daemon/internal/wsm"
	"zettel/daemon/internal/wsm/wsmtest"
)

// CopyFile copies FROM to TO.
func CopyFile(t testing.TB, from, to string) {
	t.Helper()
	in, err := os.Open(from)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(out, in); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
}

// Guard admits the workspaces a case registers under its own temporary
// directory DIR, which the daemon's store refuses otherwise.
func Guard(t testing.TB, dir string) tempdirs.Guard {
	t.Helper()
	guard, err := tempdirs.New(os.TempDir(), filepath.Dir(dir))
	if err != nil {
		t.Fatalf("watcherstoretest: build the temporary-directory guard: %v", err)
	}
	return guard
}

// DaemonDB is the daemon's own state client, whose file the Watcher attaches.
// The Watcher's tests name it here, so the store is linked by this helper alone.
type DaemonDB = wsm.DB

// Daemon opens a fresh daemon store in DIR that attaches the
// Watcher's file beside it, and answers its path.
func Daemon(t testing.TB, dir string) (DaemonDB, string) {
	t.Helper()
	path := filepath.Join(dir, "wsm.db")
	wsmtest.FreshFile(t, path)
	daemon := wsmtest.OpenFile(t, path, wsm.WithLogger(dlog.Nowhere()),
		wsm.WithWatcherFile(filepath.Join(dir, stateroot.WatcherDBName)), wsm.WithTemporaryGuard(Guard(t, dir)))
	return daemon, path
}

// Opener opens a Watcher store at PATH over the daemon's at DAEMONPATH
// (watcherstore.Open), handed in so this package imports no store of its own
// and the store's own tests can use it.
type Opener[S io.Closer] func(ctx context.Context, path, daemonPath string, log dlog.Logger) (S, error)

// Open opens a fresh Watcher store with OPEN over a fresh daemon store in a
// temporary directory, logging to LOG, and answers the directory.
func Open[S io.Closer](t testing.TB, log dlog.Logger, open Opener[S]) (S, DaemonDB, string) {
	t.Helper()
	dir := t.TempDir()
	daemon, daemonPath := Daemon(t, dir)
	s, err := open(context.Background(), filepath.Join(dir, stateroot.WatcherDBName), daemonPath, log)
	if err != nil {
		t.Fatalf("watcherstoretest: open the Watcher store: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s, daemon, dir
}

// Workspace registers a workspace named NAME in DAEMON, on a LINKED worktree
// under the test's temporary directory of a repository whose main checkout is
// registered first and stays open. A repository's lead is never backlogged or
// closed, so a test that closes its workspace needs one that is not the lead.
func Workspace(t testing.TB, daemon DaemonDB, name string) workspacestate.Workspace {
	t.Helper()
	repoDir := t.TempDir()
	if _, _, err := daemon.RegisterWorkspace(context.Background(), repoDir, workspacestate.RegisterFacts{Name: "main-of-" + name, Branch: "master", ParentBranch: "master", RepoDir: repoDir}); err != nil {
		t.Fatalf("watcherstoretest: RegisterWorkspace(main): %v", err)
	}
	dir := t.TempDir()
	ws, _, err := daemon.RegisterWorkspace(context.Background(), dir, workspacestate.RegisterFacts{Name: name, Branch: "feature", ParentBranch: "master", RepoDir: repoDir})
	if err != nil {
		t.Fatalf("watcherstoretest: RegisterWorkspace: %v", err)
	}
	return ws
}
