//go:build integration

package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	frontendv1 "zettel/proto/frontend/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/integration/harness"
)

// awaitStreamEnd reads a stream to its end and answers its last push and how
// it ended: nil for the end frame, the transport's error for a cut.
func awaitStreamEnd[T any](t *testing.T, d *harness.Daemon, s *harness.Stream[T], what string) (T, error) {
	t.Helper()
	ctx, cancel := d.WaitCtx()
	defer cancel()
	var last T
	for {
		select {
		case v, ok := <-s.C:
			if !ok {
				return last, s.Err()
			}
			last = v
		case <-ctx.Done():
			t.Fatalf("the %s stream was still open after the daemon exited: %v", what, ctx.Err())
			return last, nil
		}
	}
}

// streamEnd is how one stream ended: whether its last push was the planned
// `DaemonStreamEnding`, and the end's error.
type streamEnd struct {
	ending bool
	err    error
}

// TestEveryStandingStreamEndsWithItsEndFrameWhenTheDaemonExits pins the
// 2026-09-27 regression end to end, against a real daemon process: the exit
// left its standing streams to `http.Server.Shutdown`, which waits out its
// grace on an HTTP/1.1 stream that never goes idle and then CLOSES it -- and
// closes nothing at all on a hijacked h2c connection, leaving it to the
// process exit. Every client still watching read "producer closed without an
// end frame": Emacs, which speaks HTTP/1.1, on a workspace no transfer notice
// had reached and on its roster. Each stream now ends with its end frame
// before the process goes, on both transports -- and the three streams whose
// contract carries `DaemonStreamEnding` (host, roster, daemon) send it as
// their last push first, so a client reads the end as planned.
//
// ONE DAEMON holds the four streams at once, and a real SIGTERM is what ends
// it. So the test also holds what else one orderly exit must leave: exit code
// 0, daemon.addr withdrawn, and no ERROR from the serving surface or the state
// store. The exit cancels every standing request context, and a publish or a
// resolve still in flight then reads through a cancelled context, which used
// to be recorded as "daemon.wsm.workspace: refused the read" and
// "daemon.server.publish_host_workspace: could not resolve the workspace's log
// sink" at ERROR on EVERY shutdown.
func TestEveryStandingStreamEndsWithItsEndFrameWhenTheDaemonExits(t *testing.T) {
	t.Parallel()
	// EACH STREAM ONCE, EACH TRANSPORT TWICE: a covering set, not the
	// product (AGENTS.md, "A table's cases are chosen, never enumerated").
	// How a stream ends is its own (server's endStandingStream, unit-pinned
	// per stream by streams_test.go's
	// TestAPlannedCloseEndsEachStandingStreamWithItsEndingFrame); what a
	// transport does to a standing stream at exit is server-wide and the same
	// for every stream on it. HTTP/1.1 is what Emacs speaks.
	streams := []struct {
		name string
		open func(f *fixture, h2c, http1 zettelv1connect.ZettelClient) func() streamEnd
		// wantEnding is whether the stream's contract carries the planned
		// ending arm, which a planned exit must send as its last frame.
		wantEnding bool
	}{
		{
			name: "WatchHostWorkspace over HTTP/1.1",
			open: func(f *fixture, _, http1 zettelv1connect.ZettelClient) func() streamEnd {
				s := f.d.WatchHostOn(http1, f.ws)
				s.AwaitHeaders(f.t, f.d.Ctx(), "the host stream")
				return func() streamEnd {
					last, err := awaitStreamEnd(f.t, f.d, s, "host")
					return streamEnd{ending: last.GetEnding() != nil, err: err}
				}
			},
			wantEnding: true,
		},
		{
			name: "WatchWorkspaceRoster over h2c",
			open: func(f *fixture, h2c, _ zettelv1connect.ZettelClient) func() streamEnd {
				s := f.d.WatchRosterFramesOn(h2c)
				s.AwaitHeaders(f.t, f.d.Ctx(), "the roster stream")
				return func() streamEnd {
					last, err := awaitStreamEnd(f.t, f.d, s, "roster")
					return streamEnd{ending: last.GetEnding() != nil, err: err}
				}
			},
			wantEnding: true,
		},
		{
			name: "WatchDaemon over HTTP/1.1",
			open: func(f *fixture, _, http1 zettelv1connect.ZettelClient) func() streamEnd {
				s := f.d.WatchDaemonStreamOn(http1)
				s.AwaitHeaders(f.t, f.d.Ctx(), "the daemon stream")
				return func() streamEnd {
					last, err := awaitStreamEnd(f.t, f.d, s, "daemon")
					return streamEnd{ending: last.GetEnding() != nil, err: err}
				}
			},
			wantEnding: true,
		},
		{
			name: "WatchWebWorkspace over h2c",
			open: func(f *fixture, h2c, _ zettelv1connect.ZettelClient) func() streamEnd {
				s := f.d.WatchWebOn(h2c, f.ws)
				s.AwaitHeaders(f.t, f.d.Ctx(), "the web stream")
				return func() streamEnd {
					_, err := awaitStreamEnd(f.t, f.d, s, "web")
					return streamEnd{err: err}
				}
			},
		},
	}

	// Arrange: an opened workspace, whose footer is read to its opening view,
	// so the exit meets a live session's resolvers beside the four streams.
	f := newOpened(t, harness.Opts{})
	footer := f.d.WatchFooter(f.ws)
	awaitFooter(t, f, footer, "the footer's opening view", func(v *frontendv1.FooterView) bool {
		return v.GetStrip() != nil
	})
	h2c, http1 := f.d.Client(), f.d.DialHTTP1()
	ends := make([]func() streamEnd, len(streams))
	for i, stream := range streams {
		ends[i] = stream.open(f, h2c, http1)
	}
	advertised, err := os.ReadFile(f.d.AddrFile())
	if err != nil {
		t.Fatalf("read daemon.addr while serving: %v", err)
	}

	// Act
	f.d.Stop()

	// Assert
	if code := f.d.AwaitExit(); code != 0 {
		t.Fatalf("the daemon's exit code = %d, want an orderly 0", code)
	}
	for i, stream := range streams {
		end := ends[i]()
		if end.err != nil {
			t.Errorf("the %s stream ended with %v, want its end frame", stream.name, end.err)
			continue
		}
		if end.ending != stream.wantEnding {
			t.Errorf("the %s stream's last push was the planned ending = %v, want %v", stream.name, end.ending, stream.wantEnding)
		}
	}
	if !strings.HasPrefix(string(advertised), "127.0.0.1:") || !strings.HasSuffix(string(advertised), "\n") {
		t.Errorf("daemon.addr while serving = %q, want \"127.0.0.1:<port>\\n\"", advertised)
	}
	if _, err := os.Stat(f.d.AddrFile()); !os.IsNotExist(err) {
		t.Errorf("daemon.addr after SIGTERM: stat err = %v, want it removed on an orderly exit", err)
	}
	for _, record := range errorRecords(t, f.d) {
		if strings.HasPrefix(record.Operation, "daemon.server.") || strings.HasPrefix(record.Operation, "daemon.wsm.") {
			t.Errorf("an orderly exit under standing watches recorded an error: %s: %s %v",
				record.Operation, record.Message, record.Context)
		}
	}
}

// errorRecords is every ERROR record in every sink under the state root's logs
// directory, which is where both the run log and the per-workspace sink land.
func errorRecords(t *testing.T, d *harness.Daemon) []harness.LogRecord {
	t.Helper()
	sinks, err := filepath.Glob(filepath.Join(d.StateDir, "logs", "*.log"))
	if err != nil {
		t.Fatalf("globbing the daemon's log sinks: %v", err)
	}
	var out []harness.LogRecord
	for _, sink := range sinks {
		for _, record := range harness.ReadLog(t, sink) {
			if record.Level == "error" || record.Level == "fatal" {
				out = append(out, record)
			}
		}
	}
	return out
}
