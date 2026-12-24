//go:build integration

package integration

import (
	"strings"
	"testing"

	zettelv1 "zettel/proto/zettel/v1"

	"zettel/daemon/integration/harness"

	"connectrpc.com/connect"
)

// ---------------------------------------------------------------------------
// The login pty
// ---------------------------------------------------------------------------

func TestOpenLoginSpawnsThePtyAndReplaysItsScrollback(t *testing.T) {
	t.Parallel()
	// Arrange. There is one login terminal per account root, and every case's
	// workspace signs in as the same default account: this is the one case that
	// opens it, and it ends it before it finishes.
	f := newCanonicalRegistered(t)

	// Act
	resp, err := f.d.Client().OpenLogin(f.d.Ctx(), connect.NewRequest(&zettelv1.OpenLoginRequest{Workspace: f.ws}))
	if err != nil {
		t.Fatalf("OpenLogin = error %v, want a success", err)
	}
	if resp.Msg.GetSuccess() == nil {
		t.Fatalf("OpenLogin = %v, want a success naming the config dir", resp.Msg)
	}
	stream := f.d.WatchLogin(f.ws)
	defer loginEnd(t, f, stream)

	// Assert: the scrollback the pty already produced is replayed to a late
	// subscriber, which is the never-miss invariant for this stream.
	loginAwaitMarker(t, f, stream, harness.FakeClaudeLoginMarker)
}

// ---------------------------------------------------------------------------
// Suite-local helpers
// ---------------------------------------------------------------------------

// loginEnd ends F's login through the product's own call, and returns once its
// terminal says that it closed, so the daemon is left with no login open.
func loginEnd(t *testing.T, f *fixture, s *harness.Stream[*zettelv1.LoginTerminalOutput]) {
	t.Helper()
	resp, err := f.d.Client().CloseLogin(f.d.Ctx(), connect.NewRequest(&zettelv1.CloseLoginRequest{Workspace: f.ws}))
	if err != nil || resp.Msg.GetSuccess() == nil {
		t.Fatalf("CloseLogin = (%v, %v), want a success", resp, err)
	}
	harness.AwaitView(t, f.d.Ctx(), s, "the login terminal's closed frame", func(o *zettelv1.LoginTerminalOutput) bool {
		return o.GetClosed() != nil
	})
}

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
