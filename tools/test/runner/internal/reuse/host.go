package reuse

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"zettel/testrun/internal/command"
	"zettel/testrun/internal/confine"
	"zettel/testrun/internal/gitinfo"
	"zettel/testrun/roster"
)

// HostDeps are Deps over the real host: the checkout holding module, every
// checkout of its repository, the host's pass store, and the real go, git and
// sandbox-exec. What git ignores and the decision's cache are not among them:
// they are read once the suites are built (Runner.StartDeciding).
func HostDeps(module, self, profileDir string, seats SeatHolder, log Logger) (Deps, error) {
	abs, err := filepath.Abs(module)
	if err != nil {
		return Deps{}, fmt.Errorf("reuse: resolve the repository root %s: %w", module, err)
	}
	repo, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return Deps{}, fmt.Errorf("reuse: resolve the repository root %s: %w", module, err)
	}
	listed, err := gitinfo.Output(repo, "worktree", "list", "--porcelain")
	if err != nil {
		return Deps{}, err
	}
	roots, err := confine.Checkouts(repo, listed)
	if err != nil {
		return Deps{}, err
	}
	storeDir, err := DefaultStoreDir()
	if err != nil {
		return Deps{}, err
	}
	asked, whole := hostGoLists(repo, seats)
	return Deps{
		Repo: repo, DenyRoots: roots,
		ListIgnored:  func() (Ignored, error) { return ExecIgnored(repo) },
		IgnoredAmong: func(paths []string) ([]string, error) { return gitinfo.Ignores(repo, paths) },
		ReadBindings: func() (*Bindings, error) { return ReadBindings(repo) },
		Store:        Store{Dir: storeDir}, GoList: asked, WholeGoList: whole,
		Toolchain: hostToolchain(storeDir), HostFact: execHostFact(repo), Environ: os.Environ(),
		Self: self, ProfileDir: profileDir,
		Probe: func() error {
			return confine.ProbeSandbox(execProbe)
		},
		Head: func() (string, string, bool, error) {
			branch, commit, err := gitinfo.Head(repo)
			if err != nil {
				return "", "", false, err
			}
			dirty, err := gitinfo.Dirty(repo)
			return branch, commit, dirty, err
		},
		Now: time.Now,
		Log: log,
	}, nil
}

// hostGoLists are Deps.GoList and Deps.WholeGoList over the real go command,
// each listing holding one of seats and made once.
func hostGoLists(repo string, seats SeatHolder) (asked, whole GoLister) {
	asked = MemoGoList(HeldGoList(seats, ExecGoList))
	return asked, MemoGoList(WorkspaceGoList(repo, listedModules(roster.Suites), HeldGoList(seats, ExecWorkspaceList), asked))
}

// execProbe runs the sandbox probe's command within sandboxProbeLimit.
func execProbe(name string, args ...string) error {
	_, err := command.Combined(command.Call{
		What: "probe the sandbox", Limit: sandboxProbeLimit, Name: name, Args: args,
	})
	return err
}
