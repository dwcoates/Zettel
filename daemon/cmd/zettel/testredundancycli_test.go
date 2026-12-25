package main

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	testrunv1 "zettel/proto/testrun/v1"
	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/testsclient"
)

// redundancyDaemon streams FRAMES for any RunRedundancy, ending it with CUT,
// and answers each WatchRedundancy with the next of WATCHES, then ALWAYS when
// set, recording every request.
type redundancyDaemon struct {
	zettelv1connect.UnimplementedZettelHandler
	frames  []*zettelv1.RunRedundancyResponse
	cut     error
	watches []redundancyWatch
	always  *redundancyWatch
	got     *zettelv1.RunRedundancyRequest
	starts  int
	// clock is the follow's, which a watch's stand moves on.
	clock   *followClock
	watched []*zettelv1.WatchRedundancyRequest
}

// redundancyWatch is one watch's answer: stand, when set, runs first, then
// its frames, then CUT; hang, when set, stands in for both and holds the watch
// until its caller ends it.
type redundancyWatch struct {
	stand  func(*followClock)
	frames []*zettelv1.WatchRedundancyResponse
	cut    error
	hang   func()
}

func (d *redundancyDaemon) RunRedundancy(_ context.Context, req *connect.Request[zettelv1.RunRedundancyRequest], stream *connect.ServerStream[zettelv1.RunRedundancyResponse]) error {
	d.got = req.Msg
	d.starts++
	for _, f := range d.frames {
		if err := stream.Send(f); err != nil {
			return err
		}
	}
	return d.cut
}

func (d *redundancyDaemon) WatchRedundancy(ctx context.Context, req *connect.Request[zettelv1.WatchRedundancyRequest], stream *connect.ServerStream[zettelv1.WatchRedundancyResponse]) error {
	d.watched = append(d.watched, req.Msg)
	var w redundancyWatch
	switch {
	case len(d.watched) <= len(d.watches):
		w = d.watches[len(d.watched)-1]
	case d.always != nil:
		w = *d.always
	default:
		return connect.NewError(connect.CodeInternal, errors.New("a watch the test did not expect"))
	}
	if w.stand != nil {
		w.stand(d.clock)
	}
	if w.hang != nil {
		w.hang()
		<-ctx.Done()
		return ctx.Err()
	}
	for _, f := range w.frames {
		if err := stream.Send(f); err != nil {
			return err
		}
	}
	return w.cut
}

// followClock is the follow's clock: a pause passes at once, moving now on by
// its length, and a watch's bound passes only when the test expires it.
type followClock struct {
	mu    sync.Mutex
	now   time.Time
	bound func()
	// onPause, when set, runs during each pause.
	onPause func()
}

func (c *followClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *followClock) pause(ctx context.Context, d time.Duration) error {
	c.advance(d)
	if c.onPause != nil {
		c.onPause()
	}
	return ctx.Err()
}

func (c *followClock) after(_ time.Duration, f func()) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.bound = f
	return func() {}
}

// advance moves now on by D.
func (c *followClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// expire passes the standing watch's bound, its window gone by.
func (c *followClock) expire() {
	c.mu.Lock()
	c.now = c.now.Add(testsclient.UnwatchedBound)
	f := c.bound
	c.mu.Unlock()
	f()
}

// runRedundancyCLI runs `zettel test redundancy ARGS` against DAEMON
// from /wt/caller/src.
func runRedundancyCLI(t *testing.T, daemon *redundancyDaemon, args ...string) (int, string, string) {
	t.Helper()
	return runRedundancyFollow(t, context.Background(), daemon, &followClock{}, nil, args...)
}

// runRedundancyFollow is runRedundancyCLI on CTX and CLOCK; SERVING, when
// set, stands in for the daemon's address.
func runRedundancyFollow(t *testing.T, ctx context.Context, daemon *redundancyDaemon, clock *followClock, serving func() (string, error), args ...string) (int, string, string) {
	t.Helper()
	daemon.clock = clock
	_, handler := zettelv1connect.NewZettelHandler(daemon)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	var out, errOut bytes.Buffer
	deps := atCaller(cliDeps{
		address: func(string) (string, error) {
			if serving != nil && daemon.starts > 0 {
				return serving()
			}
			return server.URL, nil
		},
		client: func(string, ...connect.ClientOption) zettelv1connect.ZettelClient {
			return zettelv1connect.NewZettelClient(http.DefaultClient, server.URL)
		},
		now:   clock.Now,
		pause: clock.pause,
		after: clock.after,
	})
	code := runNoun(ctx, testNoun, append([]string{"redundancy"}, args...), deps, &out, &errOut)
	return code, out.String(), errOut.String()
}

func endedWith(code int32) *zettelv1.RunRedundancyResponse {
	return &zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Ended{Ended: &zettelv1.RedundancyRunEnded{ExitCode: code}}}
}

func startedAs(run string) *zettelv1.RunRedundancyResponse {
	return &zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Started{Started: &zettelv1.RunRedundancyStarted{Run: &zettelv1.RedundancyRunId{Value: run}}}}
}

func ran(n uint64, text string) *zettelv1.RunRedundancyResponse {
	return &zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Line{Line: &zettelv1.RedundancyRunLine{Number: n, Text: text}}}
}

func runFailed(f *zettelv1.RedundancyRunFailure) *zettelv1.RunRedundancyResponse {
	return &zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Failure{Failure: f}}
}

func watching() *zettelv1.WatchRedundancyResponse {
	return &zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Watching{Watching: &zettelv1.WatchRedundancyWatching{}}}
}

func watchedLine(n uint64, text string) *zettelv1.WatchRedundancyResponse {
	return &zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Line{Line: &zettelv1.RedundancyRunLine{Number: n, Text: text}}}
}

func watchedEnd(code int32) *zettelv1.WatchRedundancyResponse {
	return &zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Ended{Ended: &zettelv1.RedundancyRunEnded{ExitCode: code}}}
}

func watchFailed(f *zettelv1.RedundancyRunFailure) *zettelv1.WatchRedundancyResponse {
	return &zettelv1.WatchRedundancyResponse{Frame: &zettelv1.WatchRedundancyResponse_Failure{Failure: f}}
}

func handingOver() *zettelv1.RedundancyRunFailure {
	return &zettelv1.RedundancyRunFailure{Detail: "handed over", Cause: &zettelv1.RedundancyRunFailure_TransferringAway{TransferringAway: &zettelv1.RedundancyRunTransferringAway{}}}
}

func unreachableService() *zettelv1.RedundancyRunFailure {
	return &zettelv1.RedundancyRunFailure{Detail: "the test service is unavailable",
		Cause: &zettelv1.RedundancyRunFailure_ServiceUnavailable{ServiceUnavailable: &zettelv1.RedundancyRunServiceUnavailable{}}}
}

func TestTestRedundancyBuildsTheRequest(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want *testrunv1.RedundancyRequest
	}{
		{name: "a package with only what is required", args: []string{"go", "-out", "/o", "-module", "../daemon", "-pkg", "./internal/x"},
			want: &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Go{Go: &testrunv1.RedundancyGo{
				Measurement: &testrunv1.RedundancyMeasurement{OutDir: "/o"}, ModuleDir: "daemon",
				Subject: &testrunv1.RedundancyGo_Package{Package: &testrunv1.RedundancyGoPackage{Package: "./internal/x"}}}}}},
		{name: "a package with every setting", args: []string{"go", "-out", "/o",
			"-pin", "TestA,TestB", "-keep-scratch", "-max-load", "6", "-quiet-wait", "1.5s", "-procs", "2",
			"-pkg", ".", "-tests", "a_test.go", "-tags", "integration", "-programs", "git", "-mutate", "./x,./y", "-runs", "5", "-jobs", "4"},
			want: &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Go{Go: &testrunv1.RedundancyGo{
				Measurement: &testrunv1.RedundancyMeasurement{OutDir: "/o", Pins: []string{"TestA", "TestB"},
					KeepScratch: true, MaxLoad: proto.Float64(6), QuietWaitMs: proto.Int64(1500), Procs: proto.Int32(2)},
				Subject: &testrunv1.RedundancyGo_Package{Package: &testrunv1.RedundancyGoPackage{Package: ".", TestFiles: []string{"a_test.go"}, Tags: "integration", Programs: []string{"git"}}},
				Mutate:  []string{"./x", "./y"}, Runs: proto.Int32(5), Jobs: proto.Int32(4)}}}},
		{name: "roster suites", args: []string{"go", "-out", "/o", "-roster-suite", "daemon"},
			want: &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Go{Go: &testrunv1.RedundancyGo{
				Measurement: &testrunv1.RedundancyMeasurement{OutDir: "/o"},
				Subject:     &testrunv1.RedundancyGo_RosterSuites{RosterSuites: &testrunv1.RedundancyGoRosterSuites{Names: []string{"daemon"}}}}}}},
		{name: "a vitest measurement", args: []string{"vitest", "-out", "/o", "-package", "../webapp", "-mutate", "src/**/*.ts,!src/fake/**", "-runs", "2",
			"-universe", "strict", "-max-coverage-drop", "0.5", "-baseline", "b.json", "-overhead", "250us"},
			want: &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Vitest{Vitest: &testrunv1.RedundancyVitest{
				Measurement: &testrunv1.RedundancyMeasurement{OutDir: "/o", Universe: testrunv1.RedundancyUniverse_REDUNDANCY_UNIVERSE_STRICT,
					MaxCoverageDrop: proto.Float64(0.5), Baseline: "src/b.json", OverheadUs: proto.Int64(250)}, PackageDir: "webapp", Mutate: []string{"src/**/*.ts", "!src/fake/**"}, Runs: proto.Int32(2)}}}},
		{name: "a report", args: []string{"report", "-in", "/o/measurement.json", "-universe", "kills-only"},
			want: &testrunv1.RedundancyRequest{Command: &testrunv1.RedundancyRequest_Report{Report: &testrunv1.RedundancyReport{
				MeasurementFile: "/o/measurement.json", Universe: testrunv1.RedundancyUniverse_REDUNDANCY_UNIVERSE_KILLS_ONLY}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			daemon := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{endedWith(0)}}

			// Act
			code, _, errOut := runRedundancyCLI(t, daemon, tc.args...)

			// Assert
			if code != exitSuccess || daemon.got.GetWorkspace().GetId() != "ws-caller" || !proto.Equal(daemon.got.GetRedundancy(), tc.want) {
				t.Fatalf("exit %d, stderr %q, request %v; want %v", code, errOut, daemon.got.GetRedundancy(), tc.want)
			}
		})
	}
}

func TestTestRedundancyReadsItsFiles(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	deleteSet := filepath.Join(dir, "delete.txt")
	suites := filepath.Join(dir, "suites.json")
	if err := os.WriteFile(deleteSet, []byte("# kept out\nTestA\n\nTestB/x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(suites, []byte(`[{"Package":"./internal/x","Tags":"integration","Tests":["a_test.go"],"Programs":["git"]}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	ends := func() *redundancyDaemon {
		return &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{endedWith(0)}}
	}
	goDaemon, vitestDaemon := ends(), ends()

	// Act
	code, _, errOut := runRedundancyCLI(t, goDaemon, "go", "-out", "/o", "-suites", suites)
	vitestCode, _, vitestErr := runRedundancyCLI(t, vitestDaemon, "vitest", "-out", "/o", "-package", ".", "-mutate", "x", "-delete", deleteSet)

	// Assert
	g := goDaemon.got.GetRedundancy().GetGo()
	want := &testrunv1.RedundancyGoSuite{Package: "./internal/x", Tags: "integration", TestFiles: []string{"a_test.go"}, Programs: []string{"git"}}
	if code != exitSuccess || len(g.GetSuites().GetSuites()) != 1 || !proto.Equal(g.GetSuites().GetSuites()[0], want) {
		t.Fatalf("exit %d, stderr %q, request %v", code, errOut, g)
	}
	v := vitestDaemon.got.GetRedundancy().GetVitest()
	if vitestCode != exitSuccess || strings.Join(v.GetMeasurement().GetDeleteCases(), ",") != "TestA,TestB/x" {
		t.Fatalf("exit %d, stderr %q, request %v", vitestCode, vitestErr, v)
	}
}

func TestTestRedundancyRefuses(t *testing.T) {
	unknownField := filepath.Join(t.TempDir(), "suites.json")
	if err := os.WriteFile(unknownField, []byte(`[{"Package":"./x","Prebuild":true}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty.txt")
	if err := os.WriteFile(empty, []byte("# nothing\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		args []string
		want string
	}{
		{name: "no measurement named", args: nil, want: "name the measurement"},
		{name: "a flag where the measurement goes", args: []string{"-out", "/o"}, want: "name the measurement"},
		{name: "an unknown measurement", args: []string{"bogus"}, want: `unknown measurement "bogus"`},
		{name: "no -out", args: []string{"go", "-pkg", "."}, want: "-out is required"},
		{name: "two subjects", args: []string{"go", "-out", "/o", "-pkg", ".", "-roster-suite", "daemon"}, want: "name exactly one of -pkg, -roster-suite and -suites"},
		{name: "no subject", args: []string{"go", "-out", "/o"}, want: "name exactly one of -pkg, -roster-suite and -suites"},
		{name: "an unknown universe", args: []string{"vitest", "-out", "/o", "-package", ".", "-mutate", "x", "-universe", "wide"}, want: `unknown -universe "wide"`},
		{name: "a module outside the worktree", args: []string{"go", "-out", "/o", "-pkg", ".", "-module", "/elsewhere"}, want: "outside the workspace's worktree"},
		{name: "a deletion set naming no case", args: []string{"vitest", "-out", "/o", "-package", ".", "-mutate", "x", "-delete", empty}, want: "names no case"},
		{name: "an unreadable deletion set", args: []string{"vitest", "-out", "/o", "-package", ".", "-mutate", "x", "-delete", "/no/such/file"}, want: "read -delete"},
		{name: "a vitest measurement mutating nothing", args: []string{"vitest", "-out", "/o", "-package", "."}, want: "-mutate is required"},
		{name: "a vitest measurement of no package", args: []string{"vitest", "-out", "/o", "-mutate", "x"}, want: "-package is required"},
		{name: "a report of nothing", args: []string{"report"}, want: "-in is required"},
		{name: "a suite list with a field the request cannot carry", args: []string{"go", "-out", "/o", "-suites", unknownField}, want: `unknown field "Prebuild"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			daemon := &redundancyDaemon{}

			// Act
			code, _, errOut := runRedundancyCLI(t, daemon, tc.args...)

			// Assert
			if code != exitFailure || daemon.got != nil || !strings.Contains(errOut, tc.want) {
				t.Fatalf("exit %d, request %v, stderr %q; want a refusal containing %q and nothing sent", code, daemon.got, errOut, tc.want)
			}
		})
	}
}

func TestTestRedundancyRefusedAsHandedOverIsSentNowhereElse(t *testing.T) {
	cases := []struct {
		name string
	}{
		{name: "the measurement is answered as refused and the address its refusal names is never dialed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			successor := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{endedWith(0)}}
			_, successorHandler := zettelv1connect.NewZettelHandler(successor)
			successorServer := httptest.NewServer(successorHandler)
			t.Cleanup(successorServer.Close)
			incumbent := &redundancyDaemon{frames: []*zettelv1.RunRedundancyResponse{redundancyHandedOver(successorServer.URL)}}
			_, incumbentHandler := zettelv1connect.NewZettelHandler(incumbent)
			incumbentServer := httptest.NewServer(incumbentHandler)
			t.Cleanup(incumbentServer.Close)
			var out, errOut bytes.Buffer
			deps := atCaller(cliDeps{
				address: func(string) (string, error) { return incumbentServer.URL, nil },
				client: func(address string, _ ...connect.ClientOption) zettelv1connect.ZettelClient {
					return zettelv1connect.NewZettelClient(http.DefaultClient, address)
				},
			})

			// Act
			code := runNoun(context.Background(), testNoun, []string{"redundancy", "report", "-in", "/o/m.json"}, deps, &out, &errOut)

			// Assert
			if code != exitRefused || successor.got != nil {
				t.Fatalf("exit %d, successor request %v; stdout %q stderr %q; want refused with nothing resent", code, successor.got, out.String(), errOut.String())
			}
		})
	}
}

// redundancyHandedOver is a daemon's answer for a workspace it handed to the
// successor at ADDRESS.
func redundancyHandedOver(address string) *zettelv1.RunRedundancyResponse {
	return &zettelv1.RunRedundancyResponse{Frame: &zettelv1.RunRedundancyResponse_Error{Error: &zettelv1.RunRedundancyError{
		Cause: &zettelv1.RunRedundancyError_TransferringAway{TransferringAway: &zettelv1.RunRedundancyTransferringAway{Address: address}}}}}
}
