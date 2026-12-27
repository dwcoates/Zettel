//go:build integration

package integration

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/buildid"
	"zettel/shared/daemonaddr"
	"zettel/shared/layout"
	"zettel/shared/layout/layouttest"
)

// layout_move_test.go lands a commit that moves every location the layout names
// under a RUNNING daemon, and deploys it: the older version gates, builds and
// deploys that commit, and the new one serves from the new places.

// moveEveryEntry moves the checkout's tracked files where layouttest.Moved
// names them and rewrites the layout, as a landing's checkout update does. The
// build output stays where it was installed, being untracked. The new files
// stand before the layout names them, so the running daemon reads whole files
// at every instant.
func moveEveryEntry(t *testing.T, checkout string) {
	t.Helper()
	moved := filepath.Join(checkout, "moved")
	if err := os.MkdirAll(filepath.Join(moved, "src", "emacs", "lisp"), 0o755); err != nil {
		t.Fatalf("mkdir the moved tree: %v", err)
	}
	for _, link := range []string{"src/proto", "harness/prompts"} {
		target, err := os.Readlink(filepath.Join(checkout, link))
		if err != nil {
			t.Fatalf("read the %s link: %v", link, err)
		}
		at := filepath.Join(moved, link)
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatalf("mkdir the moved %s's parent: %v", link, err)
		}
		if err := os.Symlink(target, at); err != nil {
			t.Fatalf("move %s: %v", link, err)
		}
	}
	files := []string{"requirements.json", filepath.Join("src", "emacs", "lisp", "loader.el")}
	for _, file := range files {
		body, err := os.ReadFile(filepath.Join(checkout, file))
		if err != nil {
			t.Fatalf("read %s: %v", file, err)
		}
		if err := os.WriteFile(filepath.Join(moved, file), body, 0o644); err != nil {
			t.Fatalf("move %s: %v", file, err)
		}
	}
	// The module the loader names is new in this commit, so the elisp build
	// read from the new directory differs from every Emacs's.
	if err := os.WriteFile(filepath.Join(moved, "src", "emacs", "lisp", "core.el"), []byte("(provide 'core)\n"), 0o644); err != nil {
		t.Fatalf("write the moved module: %v", err)
	}
	layouttest.WriteEntries(t, checkout, layouttest.Moved())
	for _, old := range []string{filepath.Join("src", "proto"), "harness", "requirements.json", filepath.Join("src", "emacs", "lisp")} {
		if err := os.RemoveAll(filepath.Join(checkout, old)); err != nil {
			t.Fatalf("remove the old %s: %v", old, err)
		}
	}
}

func TestADeployOfACommitThatMovesEveryLayoutEntryTakesEverythingFromTheNewPlaces(t *testing.T) {
	t.Parallel()
	// Arrange: a daemon running as an install does, with a shim that has run a
	// turn, so its successor keeps the session and replaces its stale shim.
	d := harness.StartDaemon(t, harness.Opts{InCheckoutArtifacts: true, DurableState: true, Timeout: harness.HandoverChainTimeout})
	f := drainOpenWorkspace(t, d)
	f.shim.ExpectStartSession()
	f.shim.ExpectWatchSession()
	harness.AwaitHostView(t, d.Ctx(), d.WatchHost(f.ws), "the fresh host push")
	roster := d.WatchRoster()
	if ran := f.submit("the turn before", "k-move", conversationv1.PromptOrigin_PROMPT_ORIGIN_WEBAPP_USER_SENT); ran.GetSuccess() == nil {
		t.Fatalf("SubmitPrompt = %v, want the turn accepted", ran)
	}
	f.shim.ExpectStartTurn()
	f.shim.PushAgentFrame(mainAgent, successFrame(mainAgent, nil))
	awaitRoster(t, d, roster, "the workspace's turn ended", func(r *frontendv1.RosterPush) bool {
		return rosterRow(r, f.ws.GetId()).GetDone() != nil
	})
	awaitShimsJudged(t, d, f)
	moveEveryEntry(t, d.Checkout)
	at := func(rel string) string { return filepath.Join(d.Checkout, filepath.FromSlash(rel)) }
	places := layouttest.Moved().Artifacts
	want := layout.Places{Daemon: at(places["daemon"]), Shim: at(places["shim"]), Webapp: at(places["webapp"])}
	d.StageDeployBuild(harness.DeployStaleAll)

	// Act
	outcomes := deployOutcomes(t, d)
	successor := d.AwaitAdvertisement("the successor taking over", func(ad daemonaddr.Advertisement) bool {
		return ad.PIDKnown && ad.PID != d.PID()
	})
	d.AwaitRunLogRecordFromAnyProcess("the successor's takeover settling", func(r harness.LogRecord) bool {
		return r.PID == successor.PID && r.Message == takeoverSettledMessage
	})

	t.Run("the elisp build is read from the new directory", func(t *testing.T) {
		fresh, err := buildid.Elisp(d.Checkout)
		if err != nil {
			t.Fatalf("read the moved checkout's elisp build: %v", err)
		}
		if got := outcomes[zettelv1.DeployComponent_DEPLOY_COMPONENT_ELISP].GetBuild(); got != fresh || got == harness.PinnedElispBuild {
			t.Errorf("elisp build = %q, want the moved modules' %q", got, fresh)
		}
	})
	t.Run("the record names the new places", func(t *testing.T) {
		got, err := layout.Installed(d.Checkout)
		if err != nil || got != want {
			t.Errorf("installed = %+v, %v; want %+v", got, err, want)
		}
	})
	t.Run("the successor was spawned from the new daemon binary", func(t *testing.T) {
		starts, err := os.ReadFile(want.Daemon + ".ran")
		if err != nil || !strings.Contains(string(starts), "--joining") {
			t.Errorf("starts of %s = %q, %v; want the joining successor's", want.Daemon, starts, err)
		}
	})
	t.Run("the binary's build stamps stand beside it at the new place", func(t *testing.T) {
		for _, stamp := range []string{".built-sha", ".source-tree"} {
			if _, err := os.Stat(filepath.Join(filepath.Dir(want.Daemon), stamp)); err != nil {
				t.Errorf("no %s beside the new daemon: %v", stamp, err)
			}
		}
	})
	t.Run("the successor serves the webapp from the new dist", func(t *testing.T) {
		resp, err := d.HTTP().Get("http://" + successorOwnAddress(t, d) + "/")
		if err != nil {
			t.Fatalf("GET the webapp: %v", err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || !strings.Contains(string(body), harness.StagedWebappEntry) {
			t.Errorf("served %q, %v; want the fresh entry", body, err)
		}
	})
	t.Run("the successor replaces the old shim with one from the new bundle", func(t *testing.T) {
		if argv := awaitReplacementShim(t, d, f).Info().Argv; !slices.Contains(argv, want.Shim) {
			t.Errorf("the newer shim's argv = %q, want it to run %s", argv, want.Shim)
		}
	})
}
