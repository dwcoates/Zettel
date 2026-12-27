package harness

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"zettel/daemon/internal/lifecycleconfig"
	"zettel/shared/layout"
	"zettel/shared/layout/layouttest"
)

// EVERY FIXTURE REPOSITORY STATES ITS DEPLOY. A repository with no
// `.zettel/lifecycle.yaml` refuses every deploy (no_deploy_config), so a
// fixture repository carries one exactly as a real repository's author would
// write one: HooksOnlyDeploy by default, ZettelDeploy once a test makes the
// repository Zettel's own (DeploysAsZettel).

// HooksOnlyDeploy is a deploy that runs its request's hooks and nothing else:
// no local merge and no deploy hook.
const HooksOnlyDeploy = "pre_deploy: {}\n"

// DeployLandingScript is the path, relative to a repository's main checkout
// root, of the deploy hook ZettelDeploy names.
const DeployLandingScript = "tools/deploy/deploy-landing.sh"

// ZettelSeedVersion is the version tag DeploysAsZettel seeds.
const ZettelSeedVersion = "0.0.1"

// ZettelDeploy is Zettel's own deploy, as its repository commits it:
// the local merge, tested and version-tagged, then a deploy hook that asks
// the daemon to roll out what landed on main.
const ZettelDeploy = `pre_deploy:
  local_merge:
    tests:
      zettel_suites:
        script_path: tools/test/test-all.sh
    version_tag: {}
deploy:
  user_or_workspace:
    hook:
      script:
        path: ` + DeployLandingScript + `
        timeout_seconds: 60
    runs_for:
      main: {}
`

// WriteDeployConfig replaces the repository's deploy config with BODY.
func (r *Repo) WriteDeployConfig(body string) {
	r.t.Helper()
	writeFile(r.t, lifecycleconfig.Path(r.Dir), body)
}

// DeploysAsZettel makes the repository deploy as Zettel's own does
// (ZettelDeploy), with Zettel's REAL deploy hook, tools/deploy/deploy-landing.sh,
// copied in verbatim: the front door it execs is linked to the daemon binary
// under test, and the hook inherits the daemon's ZETTEL_STATE_DIR and the
// deploy's environment, so it calls back the daemon exactly as in production.
//
// ZettelDeploy versions its landings, so a repository holding no tag is given
// ZettelSeedVersion: every landing on main increments a tag it can reach.
func (r *Repo) DeploysAsZettel() {
	r.t.Helper()
	r.WriteDeployConfig(ZettelDeploy)
	r.seedVersion()
	r.checkInLayout()
	source := filepath.Join(RepoRoot(r.t), DeployLandingScript)
	script, err := os.ReadFile(source)
	if err != nil {
		r.t.Fatalf("harness: read %s: %v", source, err)
	}
	writeExecutable(r.t, filepath.Join(r.Dir, DeployLandingScript), string(script))
	if err := linkFrontDoor(filepath.Join(r.Dir, frontDoorOf(r.t, string(script))), DaemonBinary(r.t)); err != nil {
		r.t.Fatalf("harness: %v", err)
	}
}

// checkInLayout checks the standard layout in, as every commit of Zettel's own
// repository carries one: the merge queue's handover check reads it from the
// tip and from the branch. A repository that already carries one keeps it.
func (r *Repo) checkInLayout() {
	r.t.Helper()
	if slices.Contains(r.w.read().Repo(r.Dir).CheckedIn, layout.File) {
		return
	}
	layouttest.WriteEntries(r.t, r.Dir, layouttest.Standard())
	r.CheckIn(layout.File)
}

// seedVersion gives a repository holding no tag ZettelSeedVersion.
func (r *Repo) seedVersion() {
	r.t.Helper()
	if len(r.Tags()) == 0 {
		r.Tag(ZettelSeedVersion)
	}
}

// linkFrontDoor links DOOR to BINARY. A test restating its repository's deploy
// (a fresh daemon on the same repository) calls DeploysAsZettel again, so
// a door already linked to BINARY is left as it is; a door that is anything
// else is no door this harness made, and is refused.
func linkFrontDoor(door, binary string) error {
	if err := os.MkdirAll(filepath.Dir(door), 0o755); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(door), err)
	}
	if target, err := os.Readlink(door); err == nil && target == binary {
		return nil
	}
	if err := os.Symlink(binary, door); err != nil {
		return fmt.Errorf("link the front door %s: %w", door, err)
	}
	return nil
}

// frontDoorOf answers the path, relative to the repository root, SCRIPT's
// `FRONT_DOOR=` line names: read off the script, so the harness never restates
// it.
func frontDoorOf(t testing.TB, script string) string {
	t.Helper()
	for _, line := range strings.Split(script, "\n") {
		if value, ok := strings.CutPrefix(line, "FRONT_DOOR="); ok {
			return strings.Trim(value, `"`)
		}
	}
	t.Fatalf("harness: %s names no FRONT_DOOR", DeployLandingScript)
	return ""
}
