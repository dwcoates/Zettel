//go:build integration

package integration

import (
	"strings"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// ---------------------------------------------------------------------------
// SessionHealth
// ---------------------------------------------------------------------------

// TestALinkSeveredUnderALiveShimIsReportedUntilItServesAgain covers a
// severing's whole life: the footer draws the link severed, the session's
// link_severed fault opens, and once the watches re-open and serve under the
// same live shim the fault closes on its link_restored edge, leaving the
// session healthy (2026-11-16: rows stood severed while their workspaces
// worked).
func TestALinkSeveredUnderALiveShimIsReportedUntilItServesAgain(t *testing.T) {
	t.Parallel()
	// Arrange
	f := newCanonical(t)
	// The sweep covers every test; the declared records are evidence of a session fault the test opens, the shim link the test severs.
	f.d.ExpectWarnings("daemon.health.open_fault", "daemon.health.session",
		"daemon.sessionwatcher.link_fault", "daemon.sessionwatcher.reopen",
		"daemon.sessionwatcher.watch_session", "daemon.shimclient.redial")
	footer := f.d.WatchFooter(f.ws)

	// Act: sever the session stream without killing the shim process.
	f.shim.DropStream(harness.StreamSession)

	// Assert: drawn severed, then the severing closed on its own edge.
	awaitFooter(t, f, footer, "disconnected.severed once the link dies", func(v *frontendv1.FooterView) bool {
		return v.GetStrip().GetStatus().GetZettelFault().GetSevered() != nil
	})
	f.d.AwaitOwnRunLogRecord("the severing closed once the link served again", func(r harness.LogRecord) bool {
		return r.Operation == "daemon.health.close_on_edge" && r.Context["kind"] == "link_severed" && r.Context["edge"] == "link_restored"
	})
	resp, err := f.d.Client().SessionHealth(f.d.Ctx(), connect.NewRequest(&zettelv1.SessionHealthRequest{Workspace: f.ws}))
	if err != nil || resp.Msg.GetSuccess().GetHealthy() == nil {
		t.Fatalf("SessionHealth = (%v, %v), want healthy once the link serves again", resp, err)
	}
}

// ---------------------------------------------------------------------------
// The login pty
// ---------------------------------------------------------------------------

func TestOpenLoginSpawnsThePtyAndReplaysItsScrollback(t *testing.T) {
	t.Parallel()
	// Arrange
	f := newRegisteredInGroup(t, groupLoginTerminal)

	// Act
	resp, err := f.d.Client().OpenLogin(f.d.Ctx(), connect.NewRequest(&zettelv1.OpenLoginRequest{Workspace: f.ws}))
	if err != nil {
		t.Fatalf("OpenLogin = error %v, want a success", err)
	}
	if resp.Msg.GetSuccess() == nil {
		t.Fatalf("OpenLogin = %v, want a success naming the config dir", resp.Msg)
	}
	stream := f.d.WatchLogin(f.ws)

	// Assert: the scrollback the pty already produced is replayed to a late
	// subscriber, which is the never-miss invariant for this stream.
	loginAwaitMarker(t, f, stream, harness.FakeClaudeLoginMarker)
}

// ---------------------------------------------------------------------------
// Suite-local helpers
// ---------------------------------------------------------------------------

// loginAwaitMarker reads terminal bytes until the accumulated output carries
// the text, so a marker split across writes still satisfies the wait.
func loginAwaitMarker(t *testing.T, f *fixture, s *harness.Stream[*zettelv1.LoginTerminalOutput], want string) {
	t.Helper()
	var seen strings.Builder
	harness.AwaitView(t, f.d.Ctx(), s, "the terminal text "+want, func(o *zettelv1.LoginTerminalOutput) bool {
		seen.Write(o.GetBytes().GetData())
		return strings.Contains(seen.String(), want)
	})
}
