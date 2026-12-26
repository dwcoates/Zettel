//go:build integration

package integration

import (
	"runtime"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// deploy_test.go drives the daemon's own deploy through the Deploy rpc. The
// harness's fake build (harness/deploybuild.go) stages exactly what runs
// unless a test stages a change, so no test builds for real, and the
// services' build reports are stated so no test reaches launchd.

// deployOutcomes asks the daemon to deploy and answers its decisions by
// component.
func deployOutcomes(t *testing.T, d *harness.Daemon) map[zettelv1.DeployComponent]*zettelv1.DeployComponentOutcome {
	t.Helper()
	resp, err := d.Client().Deploy(d.Ctx(), connect.NewRequest(&zettelv1.DeployRequest{}))
	if err != nil {
		t.Fatalf("Deploy = error %v, want an answer", err)
	}
	success := resp.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("Deploy = %v, want its decisions", resp.Msg)
	}
	out := map[zettelv1.DeployComponent]*zettelv1.DeployComponentOutcome{}
	for _, o := range success.GetComponents() {
		out[o.GetComponent()] = o
	}
	return out
}

// TestADeployPushesTheWebappReloadToAStaleWebview is one whole deploy that
// finds only the webapp out of date: what it decides of every component, what
// the open webview is told, and the update line it draws on the footer while it
// runs.
//
// ITS DAEMON IS ITS OWN: a deploy is the daemon's one, and another case's
// running beside it answers already_deploying.
func TestADeployPushesTheWebappReloadToAStaleWebview(t *testing.T) {
	t.Parallel()
	// Arrange: an open webview on the served build, and a build whose webapp
	// is newer.
	f := newOpened(t, harness.Opts{})
	host := f.d.WatchHost(f.ws)
	footer := f.d.WatchFooter(f.ws)
	harness.AwaitHostView(t, f.d.Ctx(), host, "the fresh host push")
	awaitFooter(t, f, footer, "the footer after readiness", func(v *frontendv1.FooterView) bool {
		return v.GetStrip().GetStatus().GetIdle() != nil
	})
	f.d.StageDeployBuild(harness.DeployStaleWebapp)

	// Act
	outcomes := deployOutcomes(t, f.d)

	t.Run("the reload is pushed to the one workspace with a stale webview", func(t *testing.T) {
		if webapp := outcomes[zettelv1.DeployComponent_DEPLOY_COMPONENT_WEBAPP]; webapp.GetReloadPushed().GetRecipients() != 1 {
			t.Errorf("webapp = %v, want the reload pushed to one recipient", webapp)
		}
		awaitViewWithin(t, f.d, host, "reload_webapp", func(r *zettelv1.WatchHostWorkspaceResponse) bool {
			return r.GetReloadWebapp() != nil
		})
	})
	t.Run("every other component is up to date, from one build and no service restart", func(t *testing.T) {
		upToDate := []zettelv1.DeployComponent{
			zettelv1.DeployComponent_DEPLOY_COMPONENT_STORE, zettelv1.DeployComponent_DEPLOY_COMPONENT_SIDECAR,
			zettelv1.DeployComponent_DEPLOY_COMPONENT_DAEMON, zettelv1.DeployComponent_DEPLOY_COMPONENT_SHIM,
		}
		// On macOS the fake launcher's build report names the build the deploy
		// stages, so it too is up to date and nothing kickstarts it.
		if runtime.GOOS == "darwin" {
			upToDate = append(upToDate, zettelv1.DeployComponent_DEPLOY_COMPONENT_LAUNCHER)
		}
		for _, component := range upToDate {
			if o := outcomes[component]; o.GetUpToDate() == nil || o.GetBuild() == "" {
				t.Errorf("%s = %v, want up to date and naming the fresh build", component, o)
			}
		}
		// No Emacs is connected, so its elisp is never said to be current.
		if o := outcomes[zettelv1.DeployComponent_DEPLOY_COMPONENT_ELISP]; o.GetNoEditor() == nil || o.GetBuild() == "" {
			t.Errorf("elisp = %v, want no editor and naming the fresh build", o)
		}
		if got := len(f.d.Deploy.Invocations()); got != 1 {
			t.Errorf("builds = %d, want one", got)
		}
		if got := len(f.d.Services.InvocationsExcept(harness.PlatformServiceVerbs.Status)); got != 0 {
			t.Errorf("service manager invocations = %d, want none: no service was out of date", got)
		}
	})
	t.Run("the footer draws each phase in order, and the finished deploy leaves it", func(t *testing.T) {
		awaitFooter(t, f, footer, "the building line", func(v *frontendv1.FooterView) bool {
			return v.GetStrip().GetDeploy().GetBuilding() != nil
		})
		awaitFooter(t, f, footer, "the installing line", func(v *frontendv1.FooterView) bool {
			return v.GetStrip().GetDeploy().GetInstalling() != nil
		})
		awaitFooter(t, f, footer, "the deploy leaving the strip", func(v *frontendv1.FooterView) bool {
			return v.GetStrip().GetDeploy() == nil
		})
	})
}
