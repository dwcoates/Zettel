//go:build integration

package integration

import (
	"testing"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"
	"zettel/daemon/internal/daemonpeers"

	"connectrpc.com/connect"
)

// TestAHandoverOnASharedAddressIsReachedOnlyThroughThatAddress is the stable
// socket design end to end (docs/investigations/
// 2026-11-18-stable-sockets-design.md): every call a client makes goes to the
// one address the socket holder keeps. The incumbent announces that address,
// forwards the transferred workspace's adoption to its successor, and after
// it exits the same address is answered by the successor, with daemon.addr
// naming it throughout. No client ever needs a daemon's private address.
// Emacs's own stream moves with the address, while the incumbent still serves
// (docs/investigations/2026-12-23-editor-across-a-handover.md). Seam: the
// editor relay between two real daemons.
func TestAHandoverOnASharedAddressIsReachedOnlyThroughThatAddress(t *testing.T) {
	t.Parallel()
	// Arrange: a holder, and a daemon serving its shared address.
	holder := harness.StartSocketHolder(t)
	selfRepo := harness.NewRepo(t)
	script := selfRepo.TestAllScript()
	script.SetExitCode(0)
	script.SetStdout("daemon: passed in 1s\n")
	selfRepo.DeploysAsZettel()
	d := harness.StartDaemon(t, harness.Opts{
		DurableState: true,
		Holder:       holder,
		Timeout:      harness.HandoverChainTimeout,
		// The incumbent keeps serving until the host adopts, so the test can
		// see Emacs move while it does.
		ExtraEnv: []string{adoptAwaitsParticipantsEnv},
	})
	d.AwaitAddrMatching(holder.Address, func(addr string) bool { return addr == holder.Address })
	f := drainOpenWorkspace(t, d)
	f.shim.ExpectStartSession()
	f.shim.ExpectWatchSession()
	host := d.WatchHost(f.ws)
	harness.AwaitHostView(t, d.Ctx(), host, "the fresh host push")
	daemonStream := d.WatchDaemonStream()
	shared := drainDial(holder.Address)

	// Act: hand over.
	drainTriggerDeploy(t, d, selfRepo, harness.DeployStaleDaemon)
	announced := harness.AwaitView(t, d.Ctx(), daemonStream, "shutdown_announced", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetShutdownAnnounced() != nil
	}).GetShutdownAnnounced()

	// Assert: the stand-down names the shared address, never the successor's own.
	if got := announced.GetAddress(); got != holder.Address {
		t.Fatalf("the stand-down named %q, want the shared address %q", got, holder.Address)
	}

	// Assert: the successor knew Emacs before the handover was announced.
	stood := d.AwaitRunLogRecordFromAnyProcess("the successor standing the relayed editor", func(r harness.LogRecord) bool {
		return r.PID != d.PID() && r.Operation == "daemon.server.relay_editor" &&
			r.Message == "the editor stands here through the daemon holding its stream"
	})
	announcement := d.AwaitUnscopedRunLogRecord("the incumbent's announcement", func(r harness.LogRecord) bool {
		return r.PID == d.PID() && r.Message == "announced the stand-down and snapshotted the expected participants"
	})
	if stood.Timestamp > announcement.Timestamp {
		t.Fatalf("the successor stood the editor at %s, want it before the announcement at %s", stood.Timestamp, announcement.Timestamp)
	}
	harness.AwaitView(t, d.Ctx(), host, "transferred", func(r *zettelv1.WatchHostWorkspaceResponse) bool {
		return r.GetTransferred() != nil
	})

	// Assert: the successor compares no held pages while the incumbent runs,
	// since a page's report may still stand on the incumbent.
	d.AwaitRunLogRecordFromAnyProcess("the successor's held-page table reading that the incumbent runs", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.pageheld.views" &&
			r.Message == "another daemon of this state root runs; the page views and Emacs's report may stand on different daemons, so nothing is compared"
	})

	// Act: Emacs follows the shared address once it is the successor's, with
	// its first stream still standing.
	harness.AwaitView(t, d.Ctx(), daemonStream, "successor_accepting", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetSuccessorAccepting() != nil
	})
	moved := d.WatchDaemonStreamOn(drainDial(holder.Address))
	harness.AwaitView(t, d.Ctx(), moved, "the successor's elisp verdict", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetElispCurrent() != nil
	})

	// Assert: the incumbent, still serving, ends the first stream because the
	// successor stands the same Emacs there now, not because it exits.
	d.AwaitUnscopedRunLogRecord("the incumbent's Emacs stream giving way to the successor's", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.server.relay_editor" &&
			r.Message == "an Emacs stream was superseded; it ends once it has written what it was owed"
	})
	harness.AwaitView(t, d.Ctx(), daemonStream, "the first stream's planned ending", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetEnding() != nil
	})

	// Assert: the successor takes Emacs's recency reach with the incumbent
	// still running (on 2026-12-23 it refused 581 of them over 40 minutes).
	reach, err := drainDial(holder.Address).ReportRecencyReach(d.Ctx(), connect.NewRequest(&zettelv1.ReportRecencyReachRequest{}))
	if err != nil || reach.Msg.GetSuccess() == nil {
		t.Fatalf("ReportRecencyReach through the shared address = (%v, %v), want the successor to take it", reach, err)
	}

	// Assert: what the incumbent has for Emacs reaches it on its new stream.
	// The call is marked, so the incumbent answers it itself.
	request := connect.NewRequest(&zettelv1.RequestAddRepositoryRequest{})
	request.Header().Set(daemonpeers.ForwardedHeader, "1")
	asked, err := d.PrivateClient().RequestAddRepository(d.Ctx(), request)
	if err != nil || asked.Msg.GetSuccess() == nil {
		t.Fatalf("RequestAddRepository on the incumbent = (%v, %v), want it to have an Emacs to ask", asked, err)
	}
	harness.AwaitView(t, d.Ctx(), moved, "the incumbent's request to add a repository", func(r *zettelv1.WatchDaemonResponse) bool {
		return r.GetAddRepositoryRequested() != nil
	})

	// Act: the host adopts through the shared address (the workspace has no
	// page, so the host is its one participant); the incumbent forwards it
	// to the successor.
	adopt, err := shared.AdoptHostWorkspace(d.Ctx(), connect.NewRequest(&zettelv1.AdoptHostWorkspaceRequest{Workspace: f.ws}))

	// Assert
	if err != nil || adopt.Msg.GetSuccess() == nil {
		t.Fatalf("AdoptHostWorkspace through the shared address = (%v, %v), want it forwarded and adopted", adopt, err)
	}
	if code := d.AwaitExit(); code != 0 {
		t.Fatalf("the incumbent's exit code = %d, want an orderly 0", code)
	}

	// Assert: the same address is the successor's now, and daemon.addr names it.
	if resp, err := shared.DaemonHealth(d.Ctx(), connect.NewRequest(&zettelv1.DaemonHealthRequest{})); err != nil || resp == nil {
		t.Fatalf("DaemonHealth through the shared address after the handover = (%v, %v), want the successor's answer", resp, err)
	}
	d.AwaitAddrMatching(holder.Address, func(addr string) bool { return addr == holder.Address })
}
