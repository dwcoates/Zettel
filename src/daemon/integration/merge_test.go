//go:build integration

package integration

import (
	"path/filepath"
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// merge_test.go lands one real merge through the running daemon, against a
// repository whose `.zettel/lifecycle.yaml` the harness writes
// (Repo.DeploysAsZettel for Zettel's own), with a FAKE tools/test/test-all.sh
// (Repo.TestAllScript) checked in to the repository, so the gate runs it from
// the tree it tests, and the deploy's fake build at d.Deploy. There is no real
// git anywhere. What a merge does step by step is internal/merge's to prove.
//
// A workspace registered by RegisterWorkspace alone carries no creation job,
// so every fixture here that needs layout facts goes through CreateWorkspace
// for real, exactly as the contract requires (internal/merge's layoutFor
// refuses a merge with no recorded creation job).

// mergeCleanRepo builds a self-repo with a scripted tools/test/test-all.sh and one
// child workspace, whose merge runs one pre-deploy prompt in the child's session
// and lands with no conflict (the merge tab always succeeds cleanly absent a
// scripted conflict).
func mergeCleanRepo(t *testing.T) (f *fixture, d *harness.Daemon, repo *harness.Repo, script *harness.Recorder) {
	t.Helper()
	repo = harness.NewRepo(t)
	script = repo.TestAllScript()
	repo.DeploysAsZettel()
	// A merge-spanning wait chains dozens of subprocesses; see harness.MergeChainTimeout.
	d = harness.StartDaemon(t, harness.Opts{DurableState: true, Timeout: harness.MergeChainTimeout})
	repoRef := mergeRepositoryRef(t, d, repo)
	f = mergeCreateChild(t, d, repoRef, "clean", "do the clean thing", harness.PreDeployPrompts("run the setup script"))
	return f, d, repo, script
}

// TestALandedMergeIsSeenByEveryObserver lands one clean one-shot merge and
// reads it from every place a landing shows: the feed's success row, the
// footer, the roster, the absence of a desktop banner and the removed worktree.
// On its way it runs the merge's pre-deploy prompt in the requester's session,
// the one path from a merge through the prompt queue and the shim to the feed
// and back that every brief a merge sends its requester takes.
//
// ONE ACT, SEVERAL OBSERVERS (AGENTS.md "A case may share an expensive
// fixture, never a slice another case reads"): each observation is its own
// named case, so one that fails reports without hiding the others. The waits
// bound to the daemon (the landing's deploy, the banner settling, the
// worktree's removal) run in the test itself, around the observers.
func TestALandedMergeIsSeenByEveryObserver(t *testing.T) {
	t.Parallel()
	// Arrange
	f, d, _, script := mergeCleanRepo(t)
	script.SetExitCode(0)
	script.SetStdout("daemon: passed in 1s\n")
	dir := f.ws.GetDir()
	// EVERY STREAM THIS TEST READS IS OPENED BEFORE THE MERGE IS ENQUEUED.
	// The footer's merged substatus is a momentary status the daemon's own
	// successor push retires after footer.DefaultMomentaryDwell, and the
	// merged roster row is closed out right behind it — so a watch opened
	// after the terminal feed row has already arrived is a watch that opens
	// on the state AFTER the one it is waiting for.
	//
	// THE TEARDOWN'S ORDER IS NOT ASSERTED FROM HERE. Publishing the terminal
	// row and removing the worktree are both the daemon's, in that order, and
	// internal/merge's TestTerminalIsPublishedBeforeTheWorktreeIsRemoved holds
	// that ordering deterministically.
	root := f.watchRootFeed()
	footer := f.d.WatchFooter(f.ws)
	roster := f.d.WatchRoster()

	// Act
	harness.CommitWork(t, f.ws.GetDir())
	if _, err := d.Client().FinishWorkspace(d.Ctx(), connect.NewRequest(harness.FinishRequest(f.ws))); err != nil {
		t.Fatalf("FinishWorkspace = error %v, want the deploy enqueued", err)
	}
	preDeploy := answerPreDeployPrompt(t, f)
	mergeRow := awaitRow(t, f, root, "the merge's success", func(row *frontendv1.FeedRow) bool {
		return row.GetActivity().GetMerge().GetSuccess() != nil
	})
	d.AwaitLandingDeployed()
	d.AwaitLogRecord(d.RunLogPath(), "the landed merge's resolution, which raises no banner", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.desktopnotify.merge_banner" && r.Message == "a landed merge raises no desktop banner"
	})

	// Assert
	t.Run("the pre-deploy prompt starts its turn with the merge's origin", func(t *testing.T) {
		if preDeploy.origin != conversationv1.PromptOrigin_PROMPT_ORIGIN_MERGE_BEFORE_ACTION {
			t.Errorf("StartTurn.origin = %v, want PROMPT_ORIGIN_MERGE_BEFORE_ACTION", preDeploy.origin)
		}
	})
	t.Run("the pre-deploy turn's end is drawn in its hook tab", func(t *testing.T) {
		if got, want := preDeploy.concluded.GetParent().GetRow().GetValue(), preDeploy.tab.GetId().GetValue(); got != want {
			t.Errorf("the concluded row's parent = %q, want the hook tab %q", got, want)
		}
	})
	t.Run("the pre-deploy turn's end is not on the root feed", func(t *testing.T) {
		// The workspace's own first turn ended on the root before the merge was
		// enqueued, so only a row of the pre-deploy prompt's turn is a fault.
		page, _ := f.openFeed(nil)
		if page.GetSuccess() == nil {
			t.Fatalf("OpenFeed(root) = %v, want its page", page)
		}
		for _, row := range page.GetSuccess().GetRows() {
			if row.GetTurnEnded() != nil && row.GetTurn().GetValue() == preDeploy.concluded.GetTurn().GetValue() {
				t.Errorf("the root feed carries %v, want it in the hook tab only", row)
			}
		}
	})
	t.Run("the pre-deploy hook tab settles succeeded", func(t *testing.T) {
		if preDeploy.settled.GetMergeTab().GetHookPrompt().GetSettled().GetSucceeded() == nil {
			t.Errorf("hook tab = %v, want succeeded", preDeploy.settled.GetMergeTab().GetHookPrompt())
		}
	})
	t.Run("the feed's success row carries the landed commit", func(t *testing.T) {
		if mergeRow.GetActivity().GetMerge().GetSuccess().GetCommit() == "" {
			t.Errorf("FeedMergeSuccess = %v, want a landed commit", mergeRow.GetActivity().GetMerge().GetSuccess())
		}
	})
	t.Run("the footer reads merged", func(t *testing.T) {
		awaitFooter(t, f, footer, "the footer's merged status", func(v *frontendv1.FooterView) bool {
			return v.GetStrip().GetStatus().GetMerged() != nil
		})
	})
	t.Run("the roster lists it under recently merged, its page row merged or settled", func(t *testing.T) {
		// A MERGED ROW IS IN NO STREAM: the push takes the workspace out of the
		// workspaces stream into the summary, and its page draws the arm the
		// roster last derived, which is MERGED until the session ends and
		// INACTIVE after. A merged workspace's arm move publishes no push, so
		// the page is read once the push has moved it.
		awaitRoster(t, f.d, roster, "the merged workspace under recently_merged", func(r *frontendv1.RosterPush) bool {
			return leftForMerged(t, f.d, r, f.ws.GetId(), func(row *frontendv1.RosterRow) bool {
				return row.GetMerged() != nil || row.GetInactive() != nil
			})
		})
	})
	t.Run("no merge banner rose", func(t *testing.T) {
		var merges [][]string
		for _, words := range f.d.PostedBanners() {
			banner := [][]string{words}
			if bannerCarrying(banner, "🔀") || bannerCarrying(banner, "🎉") ||
				bannerCarrying(banner, "❌") || bannerCarrying(banner, "⛔") {
				merges = append(merges, words)
			}
		}
		if len(merges) != 0 {
			t.Errorf("merge banners %q, want none: a landed merge raises no banner", merges)
		}
	})
	t.Run("the merge commit was made with nothing checked out", func(t *testing.T) {
		made := 0
		var checkouts [][]string
		for _, call := range d.Git.Calls() {
			switch args := strings.Join(call.Args, " "); {
			case strings.Contains(args, " commit-tree -p "):
				made++
			case strings.Contains(args, " worktree add --detach "), strings.Contains(args, " merge --no-ff "):
				checkouts = append(checkouts, call.Args)
			}
		}
		if made != 1 {
			t.Errorf("git made %d merge commits of the branch's own tree, want one", made)
		}
		if len(checkouts) != 0 {
			t.Errorf("git checked a tree out for the merge commit: %v", checkouts)
		}
	})

	// Assert: the worktree is removed once the terminal state has settled.
	d.AwaitFileGone(dir)
}

// preDeployPrompt is what a merge's pre-deploy prompt was seen to do.
type preDeployPrompt struct {
	// origin is the origin its turn started with.
	origin conversationv1.PromptOrigin
	// tab is its hook tab while live, and settled the same tab once settled.
	tab, settled *frontendv1.FeedRow
	// concluded is the row its turn's end drew.
	concluded *frontendv1.FeedRow
}

// answerPreDeployPrompt awaits the pre-deploy prompt F's running merge hands
// F's session, ends its turn, and answers what the merge's feed drew of it.
func answerPreDeployPrompt(t *testing.T, f *fixture) preDeployPrompt {
	t.Helper()
	var seen preDeployPrompt
	seen.origin = f.shim.ExpectStartTurn().GetOrigin()
	bubble := f.awaitRowInFeed(nil, "the merge bubble's head", func(row *frontendv1.FeedRow) bool {
		return row.GetActivity().GetMerge() != nil
	}).GetId()
	seen.tab = f.awaitRowInFeed(bubble, "the pre-deploy hook tab, live", func(row *frontendv1.FeedRow) bool {
		return row.GetMergeTab().GetHookPrompt() != nil && row.GetMergeTab().GetLabel().GetText() == "pre-deploy"
	})
	pushConcludedTurn(f.shim, mainAgent, "pre-deploy-done")
	// A TAB ROW IS NOT ITSELF A FEED (feed.proto): its content is the bubble's
	// own rows parented to it, so the turn's end is read off the bubble.
	seen.concluded = f.awaitRowInFeed(bubble, "the pre-deploy turn's end", func(row *frontendv1.FeedRow) bool {
		return row.GetTurnEnded().GetConcluded() != nil
	})
	seen.settled = f.awaitRowInFeed(bubble, "the pre-deploy hook tab, settled", func(row *frontendv1.FeedRow) bool {
		return row.GetMergeTab().GetHookPrompt().GetSettled() != nil
	})
	return seen
}

// mergeRepositoryRef registers a repository's main worktree and reads back
// the daemon-minted RepositoryRef from the roster — the echo token
// CreateWorkspace takes back.
func mergeRepositoryRef(t *testing.T, d *harness.Daemon, repo *harness.Repo) *workspacev1.RepositoryRef {
	t.Helper()
	harness.Register(t, d, repo.Dir)
	roster := d.WatchRoster()
	got := awaitRoster(t, d, roster, "the repository's roster section", func(r *frontendv1.RosterPush) bool {
		return mergeFindRepoKey(r, repo.Dir) != nil
	})
	ref := mergeFindRepoKey(got, repo.Dir)
	if ref == nil {
		t.Fatalf("no roster repository section for %s", repo.Dir)
	}
	return ref
}

// mergeFindRepoKey finds a repository section by its worktree.
//
// A repository is keyed by its COMMON DIR -- registration derives it from git
// and it is `<worktree>/.git` for an ordinary checkout -- so a worktree's
// section is found under either spelling rather than the worktree's alone.
func mergeFindRepoKey(r *frontendv1.RosterPush, dir string) *workspacev1.RepositoryRef {
	for _, s := range r.GetWorkspaces().GetRepository().GetSpaces() {
		switch spaceKey(s).GetDir() {
		case dir, filepath.Join(dir, ".git"):
			return spaceKey(s)
		}
	}
	return nil
}

// mergeCreateChild creates a top-level child workspace in a repository via
// CreateWorkspace (recording real layout facts), waits for its fake shim to
// spawn, and concludes its initial turn so the workspace starts idle.
func mergeCreateChild(t *testing.T, d *harness.Daemon, repoRef *workspacev1.RepositoryRef, name, prompt string, hooks *zettelv1.CreateWorkspaceDeployHooks) *fixture {
	t.Helper()
	resp, err := d.Client().CreateWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.CreateWorkspaceRequest{
		Originator:    &zettelv1.WorkspaceOriginator{Originator: &zettelv1.WorkspaceOriginator_UserOrWorkspace{UserOrWorkspace: &zettelv1.WorkspaceOriginatorUserOrWorkspace{}}},
		Repository:    repoRef,
		Requester:     harness.User(),
		ContextOrigin: harness.Fresh(),
		Form: &zettelv1.CreateWorkspaceRequest_Standard{Standard: &zettelv1.CreateWorkspaceStandard{
			Relationship:  harness.Peer(),
			InitialPrompt: said(prompt),
			Name:          strPtr(name),
			DeployHooks:   hooks,
		}},
	}))
	if err != nil {
		t.Fatalf("CreateWorkspace(%s) = error %v, want a success", name, err)
	}
	ws := resp.Msg.GetSuccess().GetWorkspace()
	if ws.GetId() == "" {
		t.Fatalf("CreateWorkspace(%s) = %v, want a success carrying a workspace ref", name, resp.Msg)
	}
	shim := d.Shim(ws)
	shim.ExpectStartSession()
	shim.ExpectStartTurn()
	// The fake records StartTurn on ARRIVAL; the terminal frame must not be
	// pushed until the daemon has the turn OPEN, or the terminal names no turn
	// and everything waiting on that turn's end waits forever.
	d.AwaitWorkspaceLogOperationCount(ws.GetDir(), harness.OpTurnOpened, 1)
	pushConcludedTurn(shim, mainAgent, name+"-initial")
	// The initial prompt asked the new workspace's agent for its summary, and
	// the agent sets it as it answers, so the prompts a test sends next carry
	// only their own words.
	harness.SetSummary(t, d, ws, harness.SeededLongSummary, harness.SeededShortSummary)
	// A created workspace is an OPENED one, so all three connectivity hops are
	// up (daemon.md invariant 11): without the two client streams its footer
	// reads disconnected, which outranks every merge substatus.
	return &fixture{d: d, ws: ws, shim: shim, t: t,
		host: d.WatchHost(ws), web: d.WatchWeb(ws)}
}

// leftForMerged reports whether PUSH has taken WS out of its streams into
// the Recently Merged summary, and its merged page draws it as OK says.
func leftForMerged(t *testing.T, d *harness.Daemon, push *frontendv1.RosterPush, ws string, ok func(*frontendv1.RosterRow) bool) bool {
	t.Helper()
	if rosterRow(push, ws) != nil || push.GetRecentlyMerged().GetHeader().GetCount().GetWorkspaces() == 0 {
		return false
	}
	row := mergedRowOf(t, d, ws)
	return row != nil && ok(row)
}
