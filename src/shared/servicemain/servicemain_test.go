package servicemain

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"zettel/logging/buildreport"
	"zettel/logging/logsite"
	"zettel/logging/profiling"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/tempdirs/tempdirstest"
)

// testService is a service as its command names itself.
var testService = Service{Program: "zettel-workspace-test", Op: "test.service", HolderSocket: "test", Build: buildreport.ServiceWatcher, ProbeTimeout: 100 * time.Millisecond}

// shortDir is a directory whose path fits a unix socket's length limit.
func shortDir(t *testing.T) string { return tempdirstest.ShortDir(t, "sm") }

func records(log *dlog.TestLogger, level, op string) []dlog.Record {
	return dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: level, Operation: op})
}

func TestWaitForAnswersWhetherTheGroupFinishedWithinItsBound(t *testing.T) {
	tests := []struct {
		name  string
		hold  bool
		bound time.Duration
		want  bool
	}{
		{"a finished group is done", false, time.Second, true},
		{"a group still running past the bound is not", true, 20 * time.Millisecond, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var wg sync.WaitGroup
			release := make(chan struct{})
			if tt.hold {
				wg.Add(1)
				go func() { <-release; wg.Done() }()
				defer close(release)
			}

			// Act
			got := WaitFor(&wg, tt.bound)

			// Assert
			if got != tt.want {
				t.Fatalf("WaitFor() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestListenServesOnTheInheritedListener(t *testing.T) {
	// Arrange: a bound socket handed over as a file descriptor.
	ln, err := net.Listen("unix", filepath.Join(shortDir(t), "h.sock"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	file, err := ln.(*net.UnixListener).File()
	if err != nil {
		t.Fatalf("File(): %v", err)
	}
	log := dlog.NewTestLogger()

	// Act
	got, err := testService.Listen(Listener{FD: int(file.Fd())}, log)

	// Assert
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	_ = got.Close()
	if r := records(log, dlog.LevelInfo, "test.service.listen"); len(r) != 1 {
		t.Fatalf("INFO records = %+v, want the one inherited-listener record", r)
	}
}

func TestListenRefusesAnInheritedDescriptorThatIsNoListenerAndRecordsIt(t *testing.T) {
	// Arrange: a regular file's descriptor.
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	log := dlog.NewTestLogger()

	// Act
	_, err = testService.Listen(Listener{FD: int(file.Fd())}, log)

	// Assert
	if err == nil {
		t.Fatal("Listen() accepted a descriptor that is no listener")
	}
	if r := records(log, dlog.LevelError, "test.service.listen"); len(r) != 1 {
		t.Fatalf("ERROR records = %+v, want the one refusal", r)
	}
}

func TestListenBindsItsOwnSocketWithNoHolder(t *testing.T) {
	// Arrange
	socket := filepath.Join(shortDir(t), "own.sock")
	log := dlog.NewTestLogger()

	// Act
	ln, err := testService.Listen(Listener{Socket: socket, FD: -1}, log)

	// Assert
	if err != nil {
		t.Fatalf("Listen() error = %v", err)
	}
	defer func() { _ = ln.Close() }()
	if ln.Addr().String() != socket {
		t.Fatalf("listening on %s, want %s", ln.Addr(), socket)
	}
}

func TestListenRefusesASocketAnotherServiceHoldsAndRecordsIt(t *testing.T) {
	// Arrange: a live listener already holds the path.
	socket := filepath.Join(shortDir(t), "taken.sock")
	held, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = held.Close() }()
	log := dlog.NewTestLogger()

	// Act
	_, err = testService.Listen(Listener{Socket: socket, FD: -1}, log)

	// Assert
	if err == nil {
		t.Fatal("Listen() bound a socket another service holds")
	}
	if r := records(log, dlog.LevelError, "test.service.listen"); len(r) != 1 {
		t.Fatalf("ERROR records = %+v, want the one refusal", r)
	}
}

func TestListenFailsAndRecordsWhenTheHolderIsAbsent(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()

	// Act
	_, err := testService.Listen(Listener{Holder: filepath.Join(shortDir(t), "no-holder.sock"), FD: -1}, log)

	// Assert
	if err == nil {
		t.Fatal("Listen() took a listener from a holder that is not there")
	}
	if r := records(log, dlog.LevelError, "test.service.listen"); len(r) != 1 {
		t.Fatalf("ERROR records = %+v, want the one failed take", r)
	}
}

func TestProfileLifeDoesNothingOutsideAProfilingRun(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()

	// Act
	stop, err := testService.ProfileLife(log, func(string) string { return "" })

	// Assert
	if err != nil {
		t.Fatalf("ProfileLife() = %v, want no error", err)
	}
	stop()
	if r := log.Records(); len(r) != 0 {
		t.Fatalf("records = %+v, want none", r)
	}
}

func TestProfileLifeWritesTheServicesProfileAtItsStop(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	log := dlog.NewTestLogger()

	// Act
	stop, err := testService.profileLife(log, &heldProfile{}, exitProfileInto(dir))
	if err != nil {
		t.Fatalf("ProfileLife() = %v, want no error", err)
	}
	stop()

	// Assert
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.cpu.pprof", testService.Program, os.Getpid()))
	if raw, err := os.ReadFile(path); err != nil || len(raw) == 0 {
		t.Fatalf("the profile %s = %d bytes, %v; want a written profile", path, len(raw), err)
	}
	for _, op := range []string{"test.service.profiling.exit_started", "test.service.profiling.exit_stopped"} {
		if r := records(log, dlog.LevelInfo, op); len(r) != 1 {
			t.Fatalf("INFO records of %s = %+v, want one", op, r)
		}
	}
}

func TestProfileLifeRefusesAndRecordsAProfileItCannotStart(t *testing.T) {
	// Arrange: the profiles directory is a file.
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	log := dlog.NewTestLogger()

	// Act
	stop, err := testService.profileLife(log, &heldProfile{}, exitProfileInto(file))

	// Assert
	if err == nil || stop != nil || !strings.HasPrefix(err.Error(), testService.Program+": ") {
		t.Fatalf("ProfileLife() = stop set %v, %v; want no stop and an error naming %s", stop != nil, err, testService.Program)
	}
	if r := records(log, dlog.LevelError, "test.service.profiling.failed"); len(r) != 1 {
		t.Fatalf("ERROR records = %+v, want the one failed start", r)
	}
}

// heldProfile is a CPU profile that costs nothing: it writes its whole content
// as it stops, as the runtime's does without the 200 ms that one sleeps.
type heldProfile struct{ into io.Writer }

func (p *heldProfile) Start(w io.Writer) error { p.into = w; return nil }
func (p *heldProfile) Stop()                   { _, _ = io.WriteString(p.into, "a cpu profile") }

// exitProfileInto is the environment of a profiling run whose profiles go into
// DIR.
func exitProfileInto(dir string) func(string) string {
	return func(k string) string {
		if k == profiling.ExitProfileEnvironment {
			return dir
		}
		return ""
	}
}

func TestAnnounceBuildWritesTheServicesReport(t *testing.T) {
	// Arrange
	dir := t.TempDir()
	log := dlog.NewTestLogger()
	getenv := func(k string) string {
		if k == buildreport.DirEnv {
			return dir
		}
		return ""
	}

	// Act
	testService.AnnounceBuild(log, getenv)

	// Assert
	if _, err := os.Stat(buildreport.Path(dir, testService.Build)); err != nil {
		t.Fatalf("the report was not written: %v", err)
	}
	if r := records(log, dlog.LevelInfo, "test.service.buildreport"); len(r) != 1 {
		t.Fatalf("INFO records = %+v, want the one report record", r)
	}
}

func TestAnnounceBuildRecordsAReportItCannotWrite(t *testing.T) {
	// Arrange: the report directory is a file.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	log := dlog.NewTestLogger()

	// Act
	testService.AnnounceBuild(log, func(k string) string {
		if k == buildreport.DirEnv {
			return filepath.Join(blocker, "run")
		}
		return ""
	})

	// Assert
	if r := records(log, dlog.LevelError, "test.service.buildreport"); len(r) != 1 {
		t.Fatalf("ERROR records = %+v, want the one failed write", r)
	}
}

// fakeServer serves until it is shut down, or answers serveErr at once;
// shutdownErr fails its drain.
type fakeServer struct {
	serveErr    error
	shutdownErr error
	stopped     chan struct{}
	shutdowns   int
}

func newFakeServer() *fakeServer { return &fakeServer{stopped: make(chan struct{})} }

func (f *fakeServer) Serve(net.Listener) error {
	if f.serveErr != nil {
		return f.serveErr
	}
	<-f.stopped
	return http.ErrServerClosed
}

func (f *fakeServer) Shutdown(context.Context) error {
	f.shutdowns++
	close(f.stopped)
	return f.shutdownErr
}

// untilStopped is a loop that runs until the service stops, answering ANSWER.
func untilStopped(answer error) Loop {
	return Loop{Name: "steady", Run: func(ctx context.Context) error {
		<-ctx.Done()
		return answer
	}}
}

func TestServeStopsOnEachOfItsEnds(t *testing.T) {
	boom := errors.New("boom")
	tests := []struct {
		name    string
		arrange func(signals chan os.Signal, srv *fakeServer) []Loop
		want    string
		record  string
	}{
		{name: "a termination signal", arrange: func(signals chan os.Signal, _ *fakeServer) []Loop { signals <- syscall.SIGTERM; return nil },
			record: "received a termination signal"},
		{name: "a loop's failure", arrange: func(chan os.Signal, *fakeServer) []Loop {
			return []Loop{{Name: "broken", Run: func(context.Context) error { return boom }}}
		}, want: "zettel-workspace-test: loop broken: boom", record: "a service loop ended on a failure"},
		{name: "the server's own failure", arrange: func(_ chan os.Signal, srv *fakeServer) []Loop { srv.serveErr = boom; return nil }, want: "boom",
			record: "serving ended on a failure"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			signals, srv := make(chan os.Signal, 1), newFakeServer()
			loops := append(tt.arrange(signals, srv), untilStopped(nil))
			log := dlog.NewTestLogger()

			// Act
			err := testService.Serve(Run{Server: srv, Signals: signals, Loops: loops, ShutdownGrace: time.Second, LoopsGrace: time.Second}, log)

			// Assert
			if (tt.want == "" && err != nil) || (tt.want != "" && (err == nil || err.Error() != tt.want)) {
				t.Fatalf("Serve = %v, want %q", err, tt.want)
			}
			if srv.shutdowns != 1 {
				t.Fatalf("shutdowns %d; want the server drained once", srv.shutdowns)
			}
			if len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Operation: "test.service", Message: tt.record})) != 1 {
				t.Fatalf("records = %+v, want %q", log.Records(), tt.record)
			}
			if len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelInfo, Operation: "test.service", Message: "the service's stop steps ended"})) != 1 {
				t.Fatalf("records = %+v, want the stop recorded", log.Records())
			}
		})
	}
}

func TestServeRecordsALoopFailureWithItsLoopAndCause(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()
	broken := Loop{Name: "broken", Run: func(context.Context) error { return errors.New("the watcher died") }}

	// Act
	_ = testService.Serve(Run{Server: newFakeServer(), Signals: make(chan os.Signal), Loops: []Loop{broken}, ShutdownGrace: time.Second, LoopsGrace: time.Second}, log)

	// Assert
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "test.service", Message: "a service loop ended on a failure"})
	if !ok || rec.Context["loop"] != "broken" || rec.Context["cause"] != "the watcher died" {
		t.Fatalf("records = %+v, want the failure recorded with its loop and cause", log.Records())
	}
}

func TestServeStopsCleanlyOnEachCleanEndOfALoop(t *testing.T) {
	for _, tc := range []struct {
		name string
		loop Loop
	}{
		{"a loop that ends with nil", untilStopped(nil)},
		{"a loop that ends with its context's cancellation", untilStopped(context.Canceled)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			signals := make(chan os.Signal, 1)
			signals <- syscall.SIGTERM
			log := dlog.NewTestLogger()

			// Act
			err := testService.Serve(Run{Server: newFakeServer(), Signals: signals, Loops: []Loop{tc.loop}, ShutdownGrace: time.Second, LoopsGrace: time.Second}, log)

			// Assert
			if err != nil {
				t.Fatalf("Serve = %v, want a clean stop", err)
			}
			if errs := records(log, dlog.LevelError, "test.service"); len(errs) != 0 {
				t.Fatalf("ERROR records = %+v, want none", errs)
			}
			if len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelDebug, Operation: "test.service", Message: "a service loop ended with its context"})) != 1 {
				t.Fatalf("records = %+v, want the loop's end recorded", log.Records())
			}
		})
	}
}

func TestServeRunsTheLoopsUnderTheGivenContext(t *testing.T) {
	// Arrange: a parent context carrying a value the loop reads.
	type key struct{}
	parent := context.WithValue(context.Background(), key{}, "parent")
	seen := make(chan any, 1)
	loop := Loop{Name: "reader", Run: func(ctx context.Context) error { seen <- ctx.Value(key{}); <-ctx.Done(); return nil }}
	signals := make(chan os.Signal, 1)
	srv := newFakeServer()

	// Act
	done := make(chan error, 1)
	go func() {
		done <- testService.Serve(Run{Server: srv, Signals: signals, Context: parent, Loops: []Loop{loop}, ShutdownGrace: time.Second, LoopsGrace: time.Second}, dlog.NewTestLogger())
	}()
	got := <-seen
	signals <- syscall.SIGTERM

	// Assert
	if err := <-done; err != nil || got != "parent" {
		t.Fatalf("Serve = %v, loop saw %v; want a clean stop under the parent context", err, got)
	}
}

func TestServeAnswersAStopThatOverranItsBounds(t *testing.T) {
	// Arrange: the drain fails, and a loop outlives its bound.
	boom := errors.New("drain refused")
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM
	srv := newFakeServer()
	srv.shutdownErr = boom
	release := make(chan struct{})
	defer close(release)
	stuck := Loop{Name: "stuck", Run: func(context.Context) error { <-release; return nil }}
	log := dlog.NewTestLogger()

	// Act
	err := testService.Serve(Run{Server: srv, Signals: signals, Loops: []Loop{stuck}, ShutdownGrace: time.Second, LoopsGrace: 20 * time.Millisecond}, log)

	// Assert
	if !errors.Is(err, boom) || !strings.Contains(err.Error(), "the loops did not end in time") {
		t.Fatalf("Serve = %v, want both the drain's failure and the loops' overrun", err)
	}
	for _, message := range []string{"draining in-flight requests failed", "the service's loops did not end within their bound"} {
		if len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "test.service", Message: message})) != 1 {
			t.Fatalf("records = %+v, want %q at ERROR", log.Records(), message)
		}
	}
}

func TestMetricsRecordWritesUnderTheServicesOperation(t *testing.T) {
	// Arrange
	log := dlog.NewTestLogger()

	// Act
	testService.MetricsRecord(log)(dlog.LevelInfo, logsite.Msg("the surface is listening"), map[string]any{"address": "a"})

	// Assert
	if r := records(log, dlog.LevelInfo, "test.service.metrics"); len(r) != 1 || r[0].Context["address"] != "a" {
		t.Fatalf("records = %+v, want the one metrics record with its values", log.Records())
	}
}

func TestWaitSlicedCountsOnlyTheSlicesTheProcessSaw(t *testing.T) {
	closed := make(chan struct{})
	close(closed)
	tests := []struct {
		name  string
		done  chan struct{}
		ticks int
		want  bool
	}{
		{"every slice seen and the group still running", make(chan struct{}), waitSlices, false},
		{"every slice seen and the group finished with the last one", closed, waitSlices, true},
		{"a finished group and no slice at all", closed, 0, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			ticks := make(chan time.Time, waitSlices)
			for range tt.ticks {
				ticks <- time.Time{}
			}

			// Act
			got := waitSliced(tt.done, ticks)

			// Assert
			if got != tt.want {
				t.Fatalf("waitSliced() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestWaitSlicedOutlivesAStallThatDeliveredOneTick(t *testing.T) {
	// Arrange: a stalled process wakes to the one tick a ticker keeps, and
	// its group ends only once that tick is taken.
	done, ticks := make(chan struct{}), make(chan time.Time)
	go func() { ticks <- time.Time{}; close(done) }()

	// Act
	got := waitSliced(done, ticks)

	// Assert
	if !got {
		t.Fatal("waitSliced() = false after one tick, want the stall to cost one slice")
	}
}

// stuckServer drains until its context is cut.
type stuckServer struct{ *fakeServer }

func (s stuckServer) Shutdown(ctx context.Context) error {
	defer close(s.stopped)
	<-ctx.Done()
	return ctx.Err()
}

func TestServeCutsADrainThatOutlivesItsBound(t *testing.T) {
	// Arrange
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM
	log := dlog.NewTestLogger()

	// Act
	err := testService.Serve(Run{Server: stuckServer{newFakeServer()}, Signals: signals, ShutdownGrace: 20 * time.Millisecond, LoopsGrace: time.Second}, log)

	// Assert
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Serve = %v, want the cut drain's failure", err)
	}
	if n := len(dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "test.service", Message: "draining in-flight requests failed"})); n != 1 {
		t.Fatalf("ERROR records = %d, want the one failed drain", n)
	}
}

func TestServeNamesTheLoopsThatOverranTheirBound(t *testing.T) {
	// Arrange: one loop ends with the stop, two outlive it.
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGTERM
	release := make(chan struct{})
	defer close(release)
	stuck := func(context.Context) error { <-release; return nil }
	log := dlog.NewTestLogger()

	// Act
	_ = testService.Serve(Run{Server: newFakeServer(), Signals: signals, ShutdownGrace: time.Second, LoopsGrace: 200 * time.Millisecond,
		Loops: []Loop{{Name: "sweep", Run: stuck}, untilStopped(nil), {Name: "reaper", Run: stuck}}}, log)

	// Assert
	rec, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "test.service", Message: "the service's loops did not end within their bound"})
	if got, _ := rec.Context["loops"].([]string); !ok || !slices.Equal(got, []string{"reaper", "sweep"}) {
		t.Fatalf("record = %+v, want the two loops still running named", rec)
	}
}

func TestEveryBoundIsTwoToThreeTimesItsStepsAtTheWorstMeasured(t *testing.T) {
	tests := []struct {
		name  string
		bound time.Duration
		steps int
	}{
		{"the drain", ShutdownGrace, drainSteps},
		{"the loops' end", LoopsGrace, loopSteps},
		{"the probe of a socket", ProbeTimeout, 1},
		{"a request's headers", ReadHeaderTimeout, headerSteps},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act: the healthy worst, every step held as long as the longest
			// one measured.
			worst := time.Duration(tt.steps) * StepWorst

			// Assert
			if tt.bound < 2*worst || tt.bound > 3*worst {
				t.Fatalf("bound = %s, want 2 to 3 times %d steps of %s", tt.bound, tt.steps, StepWorst)
			}
		})
	}
}
