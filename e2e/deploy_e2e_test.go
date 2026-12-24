// deploy_e2e_test.go — Deploy: one handover of a whole running stack.
//
// The daemon owns deploys: it builds every component into staging, judges
// each running process's build against the fresh one by content hash, and
// puts into service what is out of date. A stale DAEMON is replaced by the
// blue-green handover. An unforced deploy ENDS NO TURN.
//
// ONE STEP, ONE WORLD, ONE HANDOVER, over the two workspaces a handover
// differs on: one whose turn is running and whom nobody watches, and one that
// is free, with the real page mounted on it. The deploy's build is staged as
// one whose daemon is not the running one (harness.DeployStaleDaemon), and
// the store and sidecar are the real ones, whose own build reports the deploy
// reads. Every other rule of a deploy (refusals, a successor's own next
// deploy, the ordering of an adoption) is held by the daemon's unit tests.
package e2e

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"

	"zettel/e2e/kit"
	"zettel/e2e/kit/stack"
	frontendv1 "zettel/proto/frontend/v1"
	workspacev1 "zettel/proto/workspace/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/integration/harness"
)

// dpOutcome answers a successful deploy's decision for one component, or
// fails naming the whole answer.
func dpOutcome(t *testing.T, resp *connect.Response[zettelv1.DeployResponse], component zettelv1.DeployComponent) *zettelv1.DeployComponentOutcome {
	t.Helper()
	for _, o := range resp.Msg.GetSuccess().GetComponents() {
		if o.GetComponent() == component {
			return o
		}
	}
	t.Fatalf("Deploy = %v, want success deciding %s", resp.Msg, component)
	return nil
}

// dpHandingOver answers a deploy's daemon decision, which must be the
// handover.
func dpHandingOver(t *testing.T, resp *connect.Response[zettelv1.DeployResponse]) *zettelv1.DeployHandingOver {
	t.Helper()
	daemon := dpOutcome(t, resp, zettelv1.DeployComponent_DEPLOY_COMPONENT_DAEMON)
	if daemon.GetHandingOver() == nil {
		t.Fatalf("Deploy's daemon decision = %v, want handing_over", daemon)
	}
	return daemon.GetHandingOver()
}

// dpDial builds a raw Connect client against an arbitrary address, for
// reaching a handover's successor, whose address rides the shutdown_announced
// push and is never a harness field.
func dpDial(addr string) zettelv1connect.ZettelClient {
	client := &http.Client{
		Transport: &http2.Transport{
			AllowHTTP: true,
			DialTLSContext: func(ctx context.Context, network, a string, _ *tls.Config) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, network, a)
			},
		},
	}
	return zettelv1connect.NewZettelClient(client, "http://"+addr)
}

// dpAwaitAddrFile polls daemon.addr until it holds exactly want, bounded by
// the daemon's own context.
func dpAwaitAddrFile(t *testing.T, d *harness.Daemon, want string) {
	t.Helper()
	ticker := time.NewTicker(stack.PollInterval)
	defer ticker.Stop()
	for {
		if body, err := os.ReadFile(d.AddrFile()); err == nil && harness.AddrLine(string(body)) == want {
			return
		}
		select {
		case <-ticker.C:
		case <-d.Ctx().Done():
			t.Fatalf("daemon.addr never became %q after the handover: %v", want, d.Ctx().Err())
		}
	}
}

// dpSelect selects WS on CLIENT, naming it as asker in a failure.
func dpSelect(t *testing.T, ctx context.Context, client zettelv1connect.ZettelClient, whose string, ws *workspacev1.WorkspaceRef) {
	t.Helper()
	resp, err := client.SelectWorkspace(ctx, connect.NewRequest(&zettelv1.SelectWorkspaceRequest{Workspace: ws}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("SelectWorkspace on %s = (%v, %v), want success", whose, resp, err)
	}
}

// testADeployOverARunningTurnHandsItOverAndEndsNothing proves an unforced
// deploy that finds the daemon stale carries the whole running stack to the
// successor: a running turn and its shim, and a free workspace with the real
// page mounted on it, and ends nothing. The page answers its two asks and logs
// its record on the way (webapplayer_e2e_test.go).
//
// THE PAGE STANDS BEFORE THE DEPLOY, and says so itself (wlOpenPage's
// rendezvous): no sleep, and no assumption about how long a vitest boot takes.
//
// THE HOST ADOPT IS ISSUED FROM HERE, playing Emacs, the external system this
// suite mocks; THE WEB ADOPT IS THE PAGE'S OWN. No handover reloads a page
// (owner ruling, 2026-11-22): on `transferred` the mounted page adopts its
// workspace in place through the shared address, which the incumbent forwards
// to the successor, and attaches once at the successor
// (webapp/src/lifecycle/lifecycle.ts `adoptInPlace`,
// docs/protobuf-design/feed-resume.md). Its adopt is the rendezvous's web
// participant, so the host adopt succeeds only together with it.
//
// Seam: incumbent daemon -> successor daemon -> webapp, a running turn, its shim and a mounted page carried across a deploy
// Seam: interrupt-live-tool
// Seam: answer-path
func testADeployOverARunningTurnHandsItOverAndEndsNothing(t *testing.T) {
	// Arrange. The sidecar forwards its per-file diagnostics to the daemon it
	// was started against, and one can land after a workspace has moved. The
	// daemon refuses it correctly (transferring_away), but ClientLogError has
	// no such arm yet, so the refusal is recorded as UNLANDED
	// (docs/investigations/2026-09-21-doom-workspace-ux.md, item 8's class).
	w := stack.ScenarioLifecycleWorld(t, harness.Opts{DurableState: true, Timeout: stack.HandoverChainTimeout})
	w.ExpectWarnings("daemon.refusal.unlanded_arm.standing", "daemon.refusal.unlanded_arm")
	w.StageDeployBuild(harness.DeployStaleDaemon)
	running, onPage := w.NewWorkspace(t), w.NewWorkspace(t)

	// Arrange: THE PAGE ON SCREEN IS THE SELECTION, as Emacs shows only the
	// selected workspace's page: selected, the workspace stays visible through
	// the deploy's fold sweep, so the successor serves its page
	// (wsm.Visibility).
	dpSelect(t, w.Ctx(), w.Client(), "the incumbent", onPage)
	// Arrange: THE HOST PARTICIPANT, WHICH EMACS WOULD BE. The footer's
	// connectivity truth is the PAIR of participants, so without this hop the
	// page closes its composer; it is also the host half of the adoption
	// rendezvous below. Held on the world's whole budget, never one wait's.
	host := w.WatchHost(onPage)
	defer host.Close()
	harness.AwaitNext(t, w.Ctx(), host, "the fresh host push")
	page := wlOpenPage(t, w, onPage)
	wlRequireTheRecordJoins(t, w, onPage)

	// Arrange: a turn parked on a foreground shell that concludes on nothing
	// but an interrupt, RUNNING for as long as this step lets it.
	turn := stack.SubmitPrompt(t, w, running, "!bash-hold")
	stack.AwaitFeedRow(t, w, running, "the live foreground Bash unit the turn parks on", func(row *frontendv1.FeedRow) bool {
		call := row.GetActivity().GetSimpleToolCall()
		return call.GetName().GetText() == "Bash" &&
			strings.Contains(call.GetInput().GetText(), "tail -f /var/log/system.log") &&
			call.GetRunning() != nil
	})
	daemonStream := w.WatchDaemonStream()
	defer daemonStream.Close()

	// Act: deploy a daemon build WHILE the turn runs and the page stands.
	resp, err := w.Client().Deploy(w.Ctx(), connect.NewRequest(&zettelv1.DeployRequest{}))

	// Assert: the daemon is handed over, counting the running turn's
	// workspace, and not the page's free one, as busy.
	if err != nil {
		t.Fatalf("Deploy: %v", err)
	}
	if handover := dpHandingOver(t, resp); handover.GetBusy() != 1 || handover.GetForced() {
		t.Fatalf("handing_over = %v, want busy = 1 and unforced", handover)
	}
	// Assert: the real services report the fresh build, so the deploy left
	// them alone.
	for _, service := range []zettelv1.DeployComponent{
		zettelv1.DeployComponent_DEPLOY_COMPONENT_STORE, zettelv1.DeployComponent_DEPLOY_COMPONENT_SIDECAR,
	} {
		if o := dpOutcome(t, resp, service); o.GetUpToDate() == nil {
			t.Fatalf("%s = %v, want up to date: the world's real service runs the staged binary", service, o)
		}
	}
	if got := len(w.Services.InvocationsExcept(harness.PlatformServiceVerbs.Status)); got != 0 {
		t.Fatalf("service manager invocations = %d, want none: no service was out of date", got)
	}
	addr := harness.AwaitView(t, w.Ctx(), daemonStream, "shutdown_announced", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetShutdownAnnounced() != nil
	}).GetShutdownAnnounced().GetAddress()
	if addr == "" {
		t.Fatal("shutdown_announced.address is unset, want the successor's address")
	}
	successor := dpDial(addr)

	// Act: the host half of the page's rendezvous on the successor. "EVERY
	// EXPECTED PARTICIPANT SUCCEEDS TOGETHER" (daemon/internal/rollout/adopt.go),
	// so this returning is the page having adopted too.
	adopted := make(chan error, 1)
	go func() {
		_, err := successor.AdoptHostWorkspace(w.Ctx(), connect.NewRequest(&zettelv1.AdoptHostWorkspaceRequest{Workspace: onPage}))
		adopted <- err
	}()

	// Assert: A HANDOVER NEVER WAITS ON WORK (owner ruling, 2026-09-27). Both
	// workspaces transfer, the busy one mid-turn with its shim left running,
	// and the incumbent exits in an orderly way while the turn still runs.
	harness.AwaitView(t, w.Ctx(), host, "transferred",
		func(r *zettelv1.WatchHostWorkspaceResponse) bool { return r.GetTransferred() != nil })
	if code := w.AwaitExit(); code != 0 {
		t.Fatalf("the incumbent's exit code = %d, want an orderly 0 after the mid-turn handover", code)
	}
	dpAwaitAddrFile(t, w.Daemon, addr)
	if err := <-adopted; err != nil {
		t.Fatalf("adopting the workspace's host on the successor = error %v, want a success beside the page's own adopt", err)
	}

	// Assert (the page's half): the page moved in place, never quiet and never
	// reloaded, its views drawn again from the successor.
	page.requirePassed(t)
	// Assert: the free workspace is served by the successor.
	dpSelect(t, w.Ctx(), successor, "the successor", onPage)

	// Act: the turn ends the way its USER ends it, on the daemon that now
	// serves it. The deploy never did.
	stop, err := successor.Interrupt(w.Ctx(), connect.NewRequest(&zettelv1.InterruptRequest{
		Workspace: running,
		Target:    &zettelv1.InterruptRequest_Turn{Turn: &zettelv1.InterruptTurn{}},
	}))
	if err != nil {
		t.Fatalf("Interrupt(turn) on the successor: %v", err)
	}

	// Assert: THE TURN WAS STILL THERE TO INTERRUPT. Had the deploy ended it,
	// the successor would have found nothing running.
	if stop.Msg.GetSuccess().GetInterruptedTurn() == nil {
		t.Fatalf("Interrupt(turn) on the successor = %v, want success.interrupted_turn: the handover must have carried the running turn", stop.Msg)
	}
	ended := stack.AwaitFeedRowOn(t, w, successor, running, "turn "+turn.GetValue()+" to end on the successor", kit.EndsTurn(turn)).GetTurnEnded()
	if ended.GetInterrupted() == nil {
		t.Fatalf("turn ended = %v, want the user's own interrupt as its only ending", ended)
	}
}
