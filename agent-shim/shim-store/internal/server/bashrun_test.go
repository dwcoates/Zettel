package server

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/testclose"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"

	"connectrpc.com/connect"
)

// ---- bash-run fixtures ----

func bashRow(run string, terminal bool) BashRowWritten {
	frame := &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Start{Start: &conversationv1.AgentBashStart{}}}
	if terminal {
		frame = &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{}}}
	}
	return BashRowWritten{
		RunID: run,
		Row: &storev1.StoreAgentBash{
			Run:   &conversationv1.AgentActivityId{Value: run},
			Frame: frame,
		},
	}
}

// lostBashRow is a run's LOST terminal: "we stopped seeing it".
func lostBashRow(run string) BashRowWritten {
	row := bashRow(run, true)
	row.Row.GetFrame().GetSuccess().Outcome = &conversationv1.AgentBashSuccess_Interrupted{Interrupted: &conversationv1.AgentBashInterrupted{
		Cause: &conversationv1.AgentBashInterrupted_Lost{Lost: &conversationv1.DetachedLost{}},
	}}
	return row
}

// bashArms reads a watch to its end and names each row it delivered by the arm
// bashRow gave it.
func bashArms(stream *connect.ServerStreamForClient[storev1.WatchBashRunResponse]) []string {
	var arms []string
	for stream.Receive() {
		arm := "start"
		if db.BashRowIsTerminal(stream.Msg().GetRow()) {
			arm = "terminal"
		}
		arms = append(arms, arm)
	}
	return arms
}

// bashWatcher is one WatchBashRun call driven off its own goroutine, because a
// Connect server stream's call does not return until the server writes its
// response headers.
type bashWatcher struct {
	streamc chan *connect.ServerStreamForClient[storev1.WatchBashRunResponse]
	errc    chan error
}

func startBashWatch(h *harness, ctx context.Context, run string) *bashWatcher {
	return startBashWatchRequest(h, ctx, &storev1.WatchBashRunRequest{Run: &conversationv1.AgentActivityId{Value: run}})
}

func startBashWatchRequest(h *harness, ctx context.Context, req *storev1.WatchBashRunRequest) *bashWatcher {
	w := &bashWatcher{
		streamc: make(chan *connect.ServerStreamForClient[storev1.WatchBashRunResponse], 1),
		errc:    make(chan error, 1),
	}
	go func() {
		stream, err := h.stream.WatchBashRun(ctx, connect.NewRequest(req))
		if err != nil {
			w.errc <- err
			return
		}
		w.streamc <- stream
	}()
	return w
}

func (w *bashWatcher) open(t *testing.T) *connect.ServerStreamForClient[storev1.WatchBashRunResponse] {
	t.Helper()
	select {
	case stream := <-w.streamc:
		t.Cleanup(func() { testclose.OrFail(t, stream) })
		return stream
	case err := <-w.errc:
		t.Fatalf("WatchBashRun = %v, want a stream", err)
		return nil
	}
}

func (w *bashWatcher) refusal(t *testing.T) error {
	t.Helper()
	select {
	case err := <-w.errc:
		return err
	case stream := <-w.streamc:
		defer testclose.OrFail(t, stream)
		for stream.Receive() {
		}
		return stream.Err()
	}
}

// ---- subjects ----

func TestWatchBashRunRefusesAnEmptyRunIdentity(t *testing.T) {
	// Arrange. A malformed ADDRESS is not an unknown run: the caller must fix
	// the request rather than conclude the run does not exist.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	w := startBashWatch(h, context.Background(), "")

	// Assert.
	err := w.refusal(t)
	if connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("code = %v, want %v (error: %v)", connect.CodeOf(err), connect.CodeInvalidArgument, err)
	}
}

func TestWatchBashRunRefusesARunTheStoreHoldsNoRowFor(t *testing.T) {
	// Arrange. An unstored run is a refused OPEN at the transport, the store's
	// convention for every watch.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	w := startBashWatch(h, context.Background(), "run-1")

	// Assert.
	err := w.refusal(t)
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("code = %v, want %v (error: %v)", connect.CodeOf(err), connect.CodeNotFound, err)
	}
}

func TestWatchBashRunWaitsForAnAnnouncedRunsFirstRow(t *testing.T) {
	// Arrange. The caller vouches the run exists; no row is stored yet.
	store := newFakeStore()
	store.bashRun = BashRunReplay{PinSeq: 4}
	h := newHarness(t, store, 0)
	w := startBashWatchRequest(h, context.Background(), &storev1.WatchBashRunRequest{
		Run: &conversationv1.AgentActivityId{Value: "run-1"}, AwaitFirstRow: true,
	})
	stream := w.open(t)

	// Act. The run's first row, and then its terminal, are written.
	store.handOut(context.Background(), Delivery{Producer: "sidecar", BashRows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 5},
		{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 6},
	}, Committed: true})

	// Assert. Both rows stream, then the watch ends at the terminal.
	for i := 0; i < 2; i++ {
		if !stream.Receive() {
			t.Fatalf("row %d was not delivered: %v", i, stream.Err())
		}
	}
	if stream.Receive() {
		t.Fatal("the stream delivered a row after the terminal; want it ended")
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error = %v, want a clean natural end", err)
	}
	if _, ok := findRecord(t, h.logs, "store.rpc.watch-bash-run", "info"); !ok {
		t.Fatalf("records = %+v, want the wait stated at info", records(t, h.logs))
	}
}

func TestWatchBashRunEndsAfterReplayingAnAlreadyStoredTerminal(t *testing.T) {
	// Arrange. The run is already over, so replaying it is the whole answer and
	// the stream must not stand open on a run that can never speak again.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
		{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 2},
	}, PinSeq: 2}
	h := newHarness(t, store, 0)

	// Act.
	w := startBashWatch(h, context.Background(), "run-1")
	stream := w.open(t)
	rows := bashArms(stream)

	// Assert.
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error = %v, want a clean natural end", err)
	}
	if want := []string{"start", "terminal"}; !slices.Equal(rows, want) {
		t.Fatalf("rows = %v, want %v", rows, want)
	}
}

func TestWatchBashRunEndsAfterALiveTerminalRow(t *testing.T) {
	// Arrange. The run is open at replay time and concludes on the tail.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
	}, PinSeq: 1}
	h := newHarness(t, store, 0)
	w := startBashWatch(h, context.Background(), "run-1")
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("the replay delivered nothing: %v", stream.Err())
	}

	// Act. The terminal arrives live.
	store.handOut(context.Background(), Delivery{Producer: "producer", BashRows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 2},
	}, Committed: true})

	// Assert.
	if !stream.Receive() {
		t.Fatalf("the terminal row was not delivered: %v", stream.Err())
	}
	if stream.Receive() {
		t.Fatal("the stream delivered a row after the terminal; want it ended")
	}
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error = %v, want a clean natural end", err)
	}
}

func TestWatchBashRunStandsPastALostTerminalAndEndsAtTheTrueOne(t *testing.T) {
	// Arrange. LOST is "we stopped seeing it", so the run's true ending may still
	// replace it, and a watcher drawing the run must be sent it.
	tests := []struct {
		name string
		// replay is the run's record as the watch opens.
		replay BashRunReplay
		// live is what is written after it.
		live []BashRowWritten
	}{
		{
			name:   "LOST was already stored",
			replay: BashRunReplay{Rows: []BashRowWritten{{RunID: "run-1", Row: lostBashRow("run-1").Row, WriteSeq: 2}}, PinSeq: 2},
			live:   []BashRowWritten{{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 3}},
		},
		{
			name:   "LOST arrives on the tail",
			replay: BashRunReplay{Rows: []BashRowWritten{{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1}}, PinSeq: 1},
			live: []BashRowWritten{
				{RunID: "run-1", Row: lostBashRow("run-1").Row, WriteSeq: 2},
				{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 3},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.bashRun = tc.replay
			h := newHarness(t, store, 0)
			stream := startBashWatch(h, context.Background(), "run-1").open(t)

			// Act.
			store.handOut(context.Background(), Delivery{Producer: "sidecar", BashRows: tc.live, Committed: true})

			// Assert. Every row is served, LOST among them, and the true terminal
			// is the last of them.
			var last *conversationv1.AgentBash
			rows := 0
			for stream.Receive() {
				rows++
				last = stream.Msg().GetRow().GetFrame()
			}
			if err := stream.Err(); err != nil {
				t.Fatalf("stream error = %v, want a clean natural end", err)
			}
			if want := len(tc.replay.Rows) + len(tc.live); rows != want {
				t.Fatalf("rows = %d, want %d", rows, want)
			}
			if last.GetSuccess() == nil || last.GetSuccess().GetInterrupted().GetLost() != nil {
				t.Fatalf("last row = %v, want the terminal that rests on evidence", last)
			}
		})
	}
}

func TestWatchBashRunEndsUnavailableWhenTheStoreShutsDownBeforeTheTerminal(t *testing.T) {
	tests := []struct {
		name     string
		replay   BashRunReplay
		await    bool
		wantRows int
	}{
		{name: "a watch waiting for its first row", replay: BashRunReplay{PinSeq: 4}, await: true, wantRows: 0},
		{name: "a watch that served rows but no terminal", replay: BashRunReplay{Rows: []BashRowWritten{
			{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
		}, PinSeq: 1}, wantRows: 1},
		{name: "a watch that served a LOST terminal", replay: BashRunReplay{Rows: []BashRowWritten{
			{RunID: "run-1", Row: lostBashRow("run-1").Row, WriteSeq: 1},
		}, PinSeq: 1}, wantRows: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange. A clean close means the terminal was sent, so a shutdown
			// mid-run must not close cleanly: the caller re-opens to replay it.
			store := newFakeStore()
			store.bashRun = tc.replay
			h := newHarness(t, store, 0)
			stream := startBashWatchRequest(h, context.Background(), &storev1.WatchBashRunRequest{
				Run: &conversationv1.AgentActivityId{Value: "run-1"}, AwaitFirstRow: tc.await,
			}).open(t)
			for i := 0; i < tc.wantRows; i++ {
				if !stream.Receive() {
					t.Fatalf("row %d was not delivered: %v", i, stream.Err())
				}
			}

			// Act. 1s: same in-process fake-Store basis as the package's other
			// shutdown bounds.
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
			defer cancel()
			if err := h.server.Shutdown(shutdownCtx); err != nil {
				t.Fatalf("Shutdown = %v, want nil", err)
			}

			// Assert.
			if stream.Receive() {
				t.Fatalf("the stream delivered a row after shutdown: %v", stream.Msg())
			}
			if code := connect.CodeOf(stream.Err()); code != connect.CodeUnavailable {
				t.Fatalf("code = %v, want %v (error: %v)", code, connect.CodeUnavailable, stream.Err())
			}
		})
	}
}

func TestWatchBashRunDropsARowAtOrBelowItsPin(t *testing.T) {
	// Arrange. The replay already carried it; publishing it again must not
	// double it on the wire.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 5},
	}, PinSeq: 5}
	h := newHarness(t, store, 0)
	w := startBashWatch(h, context.Background(), "run-1")
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("the replay delivered nothing: %v", stream.Err())
	}

	// Act. A stale republish, then a real terminal that ends the stream.
	store.handOut(context.Background(), Delivery{Producer: "producer", BashRows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 3},
		{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 6},
	}, Committed: true})

	// Assert. The very next row is the terminal, so nothing came between.
	if !stream.Receive() {
		t.Fatalf("the terminal row was not delivered: %v", stream.Err())
	}
	if stream.Msg().GetRow().GetFrame().GetSuccess() == nil {
		t.Fatalf("next row = %v, want the terminal", stream.Msg().GetRow().GetFrame())
	}
}

func TestWatchBashRunIgnoresAnotherRunsRows(t *testing.T) {
	// Arrange. A run watcher must never be handed another run's row.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
	}, PinSeq: 1}
	h := newHarness(t, store, 0)
	w := startBashWatch(h, context.Background(), "run-1")
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("the replay delivered nothing: %v", stream.Err())
	}

	// Act.
	store.handOut(context.Background(), Delivery{Producer: "producer", BashRows: []BashRowWritten{
		{RunID: "run-2", Row: bashRow("run-2", true).Row, WriteSeq: 2},
		{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 3},
	}, Committed: true})

	// Assert. The next row is run-1's own terminal.
	if !stream.Receive() {
		t.Fatalf("run-1's terminal was not delivered: %v", stream.Err())
	}
	if got := stream.Msg().GetRow().GetRun().GetValue(); got != "run-1" {
		t.Fatalf("delivered row run = %q, want run-1", got)
	}
}

func TestWatchBashRunSubscribesBeforeItReplays(t *testing.T) {
	// Arrange. The gapless handoff depends on the subscription existing before
	// the replay query runs, so a row committed during the replay is either
	// replayed, delivered live, or both — never lost.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
	}, PinSeq: 1}
	store.bashRunRelease = make(chan struct{})
	h := newHarness(t, store, 0)

	// Act.
	startBashWatch(h, context.Background(), "run-1")
	<-store.bashRunEntered

	// Assert. BashRun has been entered, so the handler is already subscribed.
	if got := h.server.bashFan.subscribers(); got != 1 {
		t.Fatalf("bash subscribers at replay time = %d, want 1", got)
	}
	close(store.bashRunRelease)
}

func TestWatchBashRunEndsAnOverflowedSubscriberWithAnError(t *testing.T) {
	// Arrange. A watcher that fell behind recovers by re-opening, never by
	// being silently thinned.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
	}, PinSeq: 1}
	h := newHarness(t, store, 1)
	w := startBashWatch(h, context.Background(), "run-1")
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("the replay delivered nothing: %v", stream.Err())
	}

	// Act. Far more rows than the buffer of one can hold.
	rows := make([]BashRowWritten, 0, 8)
	for i := 0; i < 8; i++ {
		rows = append(rows, BashRowWritten{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: uint64(10 + i)})
	}
	store.handOut(context.Background(), Delivery{Producer: "producer", BashRows: rows, Committed: true})

	// Assert.
	for stream.Receive() {
	}
	if code := connect.CodeOf(stream.Err()); code != connect.CodeResourceExhausted {
		t.Fatalf("code = %v, want %v (error: %v)", code, connect.CodeResourceExhausted, stream.Err())
	}
}

func TestWatchBashRunReplaysARowStoredAfterTheTerminal(t *testing.T) {
	// Arrange. A delta the sidecar reached only once the spool was already
	// closed is first inserted AFTER the terminal row. Ending at the terminal
	// dropped it, and the consumer concatenated a run that produced less output
	// than it did with no way to tell.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 1},
		{RunID: "run-1", Row: bashRow("run-1", true).Row, WriteSeq: 2},
		{RunID: "run-1", Row: bashRow("run-1", false).Row, WriteSeq: 3},
	}, PinSeq: 3}
	h := newHarness(t, store, 0)

	// Act.
	w := startBashWatch(h, context.Background(), "run-1")
	stream := w.open(t)
	rows := bashArms(stream)

	// Assert.
	if err := stream.Err(); err != nil {
		t.Fatalf("stream error = %v, want a clean natural end", err)
	}
	if want := []string{"start", "terminal", "start"}; !slices.Equal(rows, want) {
		t.Fatalf("rows = %v, want %v: every stored row in its order, the one after the terminal included", rows, want)
	}
}

func TestAnOverflowedBashWatcherIsRecordedOnceNamingItsRunAndTheLoss(t *testing.T) {
	// Arrange: a watcher whose buffer of one is far outrun.
	store := newFakeStore()
	store.bashRun = BashRunReplay{Rows: []BashRowWritten{
		{RunID: "run-slow", Row: bashRow("run-slow", false).Row, WriteSeq: 1},
	}, PinSeq: 1}
	h := newHarness(t, store, 1)
	stream := startBashWatch(h, context.Background(), "run-slow").open(t)
	if !stream.Receive() {
		t.Fatalf("the replay delivered nothing: %v", stream.Err())
	}
	rows := make([]BashRowWritten, 0, 8)
	for i := 0; i < 8; i++ {
		rows = append(rows, BashRowWritten{RunID: "run-slow", Row: bashRow("run-slow", false).Row, WriteSeq: uint64(10 + i)})
	}

	// Act.
	store.handOut(context.Background(), Delivery{Producer: "producer", BashRows: rows, Committed: true})
	for stream.Receive() {
	}

	// Assert.
	rec := onlyRecord(t, h.logs, "store.fanout.overflow", "warn")
	if rec.Context["task_id"] != "run-slow" || !strings.Contains(rec.Message, "dropped=") {
		t.Fatalf("overflow record = %+v, want a warn naming run-slow and how much was dropped", rec)
	}
}

func TestARefusedBashRunOpenIsRecordedOnceAtItsLevel(t *testing.T) {
	tests := []struct {
		name      string
		run       string
		wantSite  string
		wantKind  string
		wantLevel string
	}{
		{name: "a run the store holds no row for", run: "never-ran-at-all", wantSite: "unknown_bash_run", wantKind: "not_found", wantLevel: "info"},
		{name: "a run named by nothing", run: "", wantSite: "run_empty", wantKind: "invalid_request", wantLevel: "warn"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, newFakeStore(), 0)
			h.logs.Reset()

			// Act.
			_ = startBashWatch(h, context.Background(), tc.run).refusal(t)

			// Assert.
			rec := oneNormalRecord(t, h.logs)
			if rec.Level != tc.wantLevel || rec.Context["refusal_site"] != tc.wantSite || rec.Context["refusal_kind"] != tc.wantKind || rec.Context["rpc"] == nil {
				t.Fatalf("refusal record = %+v, want %s at site %s kind %s naming its rpc", rec, tc.wantLevel, tc.wantSite, tc.wantKind)
			}
		})
	}
}
