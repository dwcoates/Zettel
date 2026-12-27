package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"zettel/shim-store/internal/testclose"

	"zettel/logging/repeats/repeatstest"
	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/proto/store/v1/storev1connect"
	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/logging"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"
)

func TestMain(m *testing.M) {
	// Nothing in this package can reach a vendor, and the suite states so
	// rather than relying on that remaining true.
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// ---- test doubles ----

// syncBuffer is a log sink safe to read from the test goroutine while server
// goroutines write to it.
//
// A repeated record is a line of its own in it (repeatstest.Capture), so what
// is recorded twice reads as twice.
type syncBuffer struct {
	repeatstest.Capture
	// mu guards what follows.
	mu sync.Mutex
	// forgotten is how many lines Reset put behind the test: no assertion of it
	// reads them again, and their error records still have to be expected.
	forgotten int
	// expectedErrors are the operations whose error records the test provokes
	// on purpose.
	expectedErrors []string
}

// expectError declares that the test provokes an error record of OPERATION.
// findRecord and oneNormalRecord declare the one they are asked for.
func (b *syncBuffer) expectError(operation string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.expectedErrors = append(b.expectedErrors, operation)
}

// failOnUnexpectedErrors fails the test at its end for every error record it
// did not expect: a server that answers well and still records an error is
// lying in one of the two. Registered before the server is, it runs once the
// server has stopped.
func (b *syncBuffer) failOnUnexpectedErrors(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		for _, rec := range decodeRecords(t, strings.Join(b.Lines(), "")) {
			if rec.Level == "error" && !slices.Contains(b.expectedErrors, rec.Operation) {
				t.Errorf("an error record nothing expected: %+v", rec)
			}
		}
	})
}

// Reset puts everything recorded so far behind the test, so it asserts only
// what its own act wrote.
func (b *syncBuffer) Reset() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.forgotten = len(b.Lines())
}

// String answers the lines written since Reset.
func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Join(b.Lines()[b.forgotten:], "")
}

type logRecord struct {
	Operation string         `json:"operation"`
	Level     string         `json:"level"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id"`
	Context   map[string]any `json:"context"`
}

func records(t *testing.T, sink *syncBuffer) []logRecord {
	t.Helper()
	return decodeRecords(t, sink.String())
}

// decodeRecords decodes the canonical JSONL a logger wrote.
func decodeRecords(t *testing.T, log string) []logRecord {
	t.Helper()
	var out []logRecord
	for _, line := range strings.Split(strings.TrimSpace(log), "\n") {
		if line == "" {
			continue
		}
		var rec logRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("decode log line %q: %v", line, err)
		}
		out = append(out, rec)
	}
	return out
}

func findRecord(t *testing.T, sink *syncBuffer, operation, level string) (logRecord, bool) {
	t.Helper()
	if level == "error" {
		sink.expectError(operation)
	}
	for _, rec := range records(t, sink) {
		if rec.Operation == operation && rec.Level == level {
			return rec, true
		}
	}
	return logRecord{}, false
}

// onlyRecord answers the ONE record of an operation, failing when there is not
// exactly one, or it is at another level.
func onlyRecord(t *testing.T, sink *syncBuffer, operation, level string) logRecord {
	t.Helper()
	var own []logRecord
	for _, rec := range records(t, sink) {
		if rec.Operation == operation {
			own = append(own, rec)
		}
	}
	if len(own) != 1 || own[0].Level != level {
		t.Fatalf("%s records = %+v, want exactly one, at %s", operation, own, level)
	}
	return own[0]
}

// oneNormalRecord answers the ONE record a refusal leaves at a level an
// operator reads (info, warn or error), failing when there is not exactly one:
// a refusal recorded twice, or by two layers, is the defect this guards.
func oneNormalRecord(t *testing.T, sink *syncBuffer) logRecord {
	t.Helper()
	var normal []logRecord
	for _, rec := range records(t, sink) {
		switch rec.Level {
		case "info", "warn", "error":
			normal = append(normal, rec)
		}
	}
	if len(normal) != 1 {
		t.Fatalf("normal-level records = %+v, want exactly one", normal)
	}
	if normal[0].Level == "error" {
		sink.expectError(normal[0].Operation)
	}
	return normal[0]
}

// fakeStore is the storage layer as internal/server needs it: every answer is
// staged by the test, and the two gates make the replay-to-live handoff
// observable without a single sleep.
type fakeStore struct {
	mu sync.Mutex

	// sink is where the server asked every write's lines to go.
	sink DeliverySink

	writeResult WriteResult
	writeErr    error
	writes      []string

	opened  OpenedPage
	openErr error
	// openedWith is every Opening the handler passed to OpenPage, in order.
	openedWith []Opening
	// onOpen, when non-nil, runs inside every OpenPage call.
	onOpen func()

	page    *storev1.ReadAgentPageSuccess
	pageErr error
	// pageReadBy is which page read the handler called ("after" or
	// "through"), and throughAtMs the bound a through read named.
	pageReadBy  string
	throughAtMs int64

	// since is the replay FollowBook answers, openStarts the starts of the
	// blocks open as the watch joined, and sinceErr its failure.
	since      []LineWritten
	openStarts []LineWritten
	sinceErr   error
	// sinceFrom is the write each FollowBook was asked to replay after.
	sinceFrom []uint64
	// sincePanics makes FollowBook panic once it has joined its watch.
	sincePanics bool
	// sinceEntered is closed the first time FollowBook has joined its watch to
	// the fan-out.
	sinceEntered chan struct{}
	// sinceRelease, when non-nil, blocks FollowBook until the test closes it.
	sinceRelease chan struct{}

	// markErr fails WriteMark at every ordinal from markErrFrom on.
	markErr     error
	markErrFrom uint64

	bashRun    BashRunReplay
	bashRunErr error
	// bashRunEntered is closed the first time BashRun is called, which is the
	// signal that the handler has already subscribed to the bash fan-out.
	bashRunEntered chan struct{}
	// bashRunRelease, when non-nil, blocks BashRun until the test closes it.
	bashRunRelease chan struct{}

	live    *storev1.GetLiveWorkSuccess
	liveErr error
	// liveFor is the session the last LiveWork call was scoped to, and
	// liveAsked whether one was made at all.
	liveFor   string
	liveAsked bool

	// the locator lookup's answer, and what the last lookup asked for
	byTaskAgent string
	byTaskFound bool
	byTaskErr   error
	// commission is what AgentCommission answers (nil reads as "no start on
	// record"), commissionErr its failure, and commissionFor the agent asked.
	commission    *conversationv1.AgentSubagentPrompt
	commissionErr error
	commissionFor string
	byTaskSession string
	byTaskID      string
	byTaskAsked   bool
	// byTaskReads, when non-nil, is sent one value per lookup, so a test
	// knows a wait has read the record before it changes it.
	byTaskReads chan struct{}

	// the shell run claims answer, and what the last lookup asked for
	claims      []db.ClaimedRun
	claimsErr   error
	claimsFor   []string
	claimsAsked bool

	// the detached-work lookup's answer, and what the last lookup asked for
	detachedWork      *storev1.GetDetachedWorkSuccess
	detachedWorkErr   error
	detachedWorkFor   string
	detachedWorkAsked bool

	// the peer delivery lookup's answer, and what the last lookup asked for
	peerSender    string
	peerRecipient string
	peerErr       error
	peerFor       string
	peerAsked     bool

	settled    []db.SettledRun
	settledErr error
	// liveShells, liveShellsErr and liveShellsBefore are LiveShellRunsAnnouncedBefore's
	// answer and the instant it was asked with; liveShellsAsked records a read.
	liveShells       []db.LiveShellRun
	liveShellsErr    error
	liveShellsBefore int64
	liveShellsAsked  bool
	settledFor       []string
	settledAsked     bool

	cursors      []*storev1.CursorState
	cursorsErr   error
	cursorsFor   *string
	cursorsScope bool

	// the residue shape catalog, and what the last listing asked for
	shapes         []*storev1.ResidueShapeRow
	shapesErr      error
	shapesKind     *string
	shapesLimit    uint32
	shapesExample  bool
	shapesRequests int
	// shapesWritten is every observation list the server handed WriteBatch.
	shapesWritten [][]*storev1.ShapeObservation
	// classes is every write class the server handed WriteBatch, in order.
	classes []WriteClass
	// batches is every batch the server handed WriteBatch, in order.
	batches []*storev1.EntryBatch
	// requestIDs is the caller's request id each read and write arrived under,
	// in order.
	requestIDs []string

	// named is the name of every numbered batch the server handed
	// WriteNumberedBatch, in order; those answer writeResult and writeErr too.
	named []*storev1.WriterBatch
	// committed answers CommittedBatchAnswer when set, committedErr is its
	// failure, and committedAsked the names it was asked about.
	committed      *WriteResult
	committedErr   error
	committedAsked []*storev1.WriterBatch
	// committedRefusal is why the content would be refused, as last handed over.
	committedRefusal error

	closed bool
}

// scopedLiveWork is a GetLiveWork request naming a session, which every
// request must: the store never answers one unscoped.
func scopedLiveWork() *storev1.GetLiveWorkRequest {
	return &storev1.GetLiveWorkRequest{Session: &conversationv1.AgentId{Value: "main-1"}}
}

func newFakeStore() *fakeStore {
	return &fakeStore{
		opened:         OpenedPage{Page: &storev1.AgentSessionPage{Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}}}},
		page:           &storev1.ReadAgentPageSuccess{Boundary: &storev1.ReadAgentPageSuccess_Floor{Floor: &storev1.ReadAgentPageFloor{}}},
		live:           &storev1.GetLiveWorkSuccess{},
		sinceEntered:   make(chan struct{}),
		bashRunEntered: make(chan struct{}),
	}
}

func (f *fakeStore) OnDelivery(sink DeliverySink) { f.sink = sink }

// handOut gives lines and rows to the sink as a write does.
func (f *fakeStore) handOut(ctx context.Context, delivery Delivery) {
	if report := f.sink(ctx, delivery); report != nil {
		report()
	}
}

func (f *fakeStore) WriteBatch(ctx context.Context, producer string, class WriteClass, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) (WriteResult, error) {
	f.mu.Lock()
	f.writes = append(f.writes, producer)
	f.shapesWritten = append(f.shapesWritten, shapes)
	f.classes = append(f.classes, class)
	f.batches = append(f.batches, batch)
	f.requestIDs = append(f.requestIDs, logging.RequestIDFrom(ctx))
	result, err := f.writeResult, f.writeErr
	f.mu.Unlock()
	f.handOut(ctx, Delivery{Producer: producer, Lines: result.Lines, BashRows: result.BashRows, Committed: true})
	return result, err
}

func (f *fakeStore) WriteNumberedBatch(ctx context.Context, producer string, named *storev1.WriterBatch, batch *storev1.EntryBatch, shapes []*storev1.ShapeObservation) (WriteResult, error) {
	f.mu.Lock()
	f.named = append(f.named, named)
	f.mu.Unlock()
	return f.WriteBatch(ctx, producer, WriteInteractive, batch, shapes)
}

func (f *fakeStore) CommittedBatchAnswer(_ context.Context, named *storev1.WriterBatch, refused error) (WriteResult, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.committedAsked = append(f.committedAsked, named)
	f.committedRefusal = refused
	if f.committedErr != nil || f.committed == nil {
		return WriteResult{}, false, f.committedErr
	}
	return *f.committed, true, nil
}

func (f *fakeStore) OpenPage(ctx context.Context, _ string, opening Opening) (OpenedPage, error) {
	f.mu.Lock()
	f.openedWith = append(f.openedWith, opening)
	onOpen := f.onOpen
	f.requestIDs = append(f.requestIDs, logging.RequestIDFrom(ctx))
	f.mu.Unlock()
	if onOpen != nil {
		onOpen()
	}
	return f.opened, f.openErr
}

func (f *fakeStore) ReadPage(ctx context.Context, _ string, _ *storev1.StoreItemPointer) (*storev1.ReadAgentPageSuccess, error) {
	f.mu.Lock()
	f.pageReadBy = "after"
	f.requestIDs = append(f.requestIDs, logging.RequestIDFrom(ctx))
	f.mu.Unlock()
	return f.page, f.pageErr
}

func (f *fakeStore) ReadPageThrough(_ context.Context, _ string, throughAtMs int64) (*storev1.ReadAgentPageSuccess, error) {
	f.mu.Lock()
	f.pageReadBy = "through"
	f.throughAtMs = throughAtMs
	f.mu.Unlock()
	return f.page, f.pageErr
}

// fakeMark is the mark fakeStore mints: the book and the ordinal in the clear,
// so a test reads back which write a frame states.
func fakeMark(agentID string, seq uint64) string { return fmt.Sprintf("%s@%d", agentID, seq) }

func (f *fakeStore) WriteMark(_ context.Context, agentID string, seq uint64) (*storev1.StoreWriteMark, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.markErr != nil && seq >= f.markErrFrom {
		return nil, f.markErr
	}
	return &storev1.StoreWriteMark{Value: fakeMark(agentID, seq)}, nil
}

func (f *fakeStore) FollowBook(_ context.Context, _ string, pinSeq, replayFrom uint64, join func()) (BookHandoff, error) {
	join()
	f.mu.Lock()
	f.sinceFrom = append(f.sinceFrom, replayFrom)
	select {
	case <-f.sinceEntered:
	default:
		close(f.sinceEntered)
	}
	release := f.sinceRelease
	f.mu.Unlock()
	if release != nil {
		<-release
	}
	if f.sincePanics {
		panic("the fake store's FollowBook")
	}
	if f.sinceErr != nil {
		return BookHandoff{}, f.sinceErr
	}
	return db.NewBookHandoff(pinSeq, f.since, f.openStarts), nil
}

func (f *fakeStore) BashRun(context.Context, string) (BashRunReplay, error) {
	f.mu.Lock()
	select {
	case <-f.bashRunEntered:
	default:
		close(f.bashRunEntered)
	}
	release := f.bashRunRelease
	f.mu.Unlock()
	if release != nil {
		<-release
	}
	return f.bashRun, f.bashRunErr
}

func (f *fakeStore) LiveWork(_ context.Context, session string) (*storev1.GetLiveWorkSuccess, error) {
	f.mu.Lock()
	f.liveAsked = true
	f.liveFor = session
	f.mu.Unlock()
	return f.live, f.liveErr
}

func (f *fakeStore) AgentByVendorTask(_ context.Context, session, vendorTaskID string) (string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.byTaskAsked = true
	f.byTaskSession, f.byTaskID = session, vendorTaskID
	if f.byTaskReads != nil {
		f.byTaskReads <- struct{}{}
	}
	return f.byTaskAgent, f.byTaskFound, f.byTaskErr
}

func (f *fakeStore) AgentCommission(_ context.Context, agentID string) (*conversationv1.AgentSubagentPrompt, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commissionFor = agentID
	return f.commission, f.commission != nil, f.commissionErr
}

func (f *fakeStore) ShellRunClaims(_ context.Context, vendorTaskIDs []string) ([]db.ClaimedRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.claimsAsked = true
	f.claimsFor = vendorTaskIDs
	return f.claims, f.claimsErr
}

func (f *fakeStore) DetachedWorkByUnit(_ context.Context, unit string) (*storev1.GetDetachedWorkSuccess, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.detachedWorkAsked = true
	f.detachedWorkFor = unit
	return f.detachedWork, f.detachedWork != nil, f.detachedWorkErr
}

func (f *fakeStore) PeerDelivery(_ context.Context, deliveryID string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.peerAsked = true
	f.peerFor = deliveryID
	return f.peerSender, f.peerRecipient, f.peerErr
}

func (f *fakeStore) RunSettlements(_ context.Context, runIDs []string) ([]db.SettledRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.settledAsked = true
	f.settledFor = runIDs
	return f.settled, f.settledErr
}

func (f *fakeStore) LiveShellRunsAnnouncedBefore(_ context.Context, beforeMs int64) ([]db.LiveShellRun, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.liveShellsAsked = true
	f.liveShellsBefore = beforeMs
	return f.liveShells, f.liveShellsErr
}

func (f *fakeStore) Cursors(_ context.Context, fileID *string) ([]*storev1.CursorState, error) {
	f.mu.Lock()
	f.cursorsScope = true
	f.cursorsFor = fileID
	f.mu.Unlock()
	return f.cursors, f.cursorsErr
}

func (f *fakeStore) ResidueShapes(_ context.Context, kind *string, limit uint32, includeExample bool) ([]*storev1.ResidueShapeRow, error) {
	f.mu.Lock()
	f.shapesRequests++
	f.shapesKind, f.shapesLimit, f.shapesExample = kind, limit, includeExample
	f.mu.Unlock()
	return f.shapes, f.shapesErr
}

func (f *fakeStore) Close() error {
	f.closed = true
	return nil
}

// ---- harness ----

type harness struct {
	server *Server
	client storev1connect.ShimStoreClient
	// stream is the h2c client the watch tests use, so streaming is exercised
	// on the same cleartext HTTP/2 the store's socket offers.
	stream storev1connect.ShimStoreClient
	url    string
	logs   *syncBuffer
	http   *http.Client
}

// h2cClient dials cleartext HTTP/2 with prior knowledge: no TLS anywhere, which
// is what the store's unix socket offers.
func h2cClient() *http.Client {
	return &http.Client{Transport: &http2.Transport{
		AllowHTTP: true,
		DialTLSContext: func(ctx context.Context, network, addr string, _ *tls.Config) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}}
}

// newHarness mounts the service on an HTTP/1.1 test server, which is the
// transport a Connect stream uses over the store's unix socket too.
func newHarness(t *testing.T, store Store, watchBuffer int) *harness {
	t.Helper()
	sink := &syncBuffer{}
	sink.failOnUnexpectedErrors(t)
	log := logging.New(sink, io.Discard, true)
	srv := New(store, log, watchBuffer)
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	t.Cleanup(func() {
		// 1s: an in-process httptest.Server over a fake Store shuts down in
		// single-digit milliseconds even under -race; see flush_test.go's
		// openBound for the same package-level basis.
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	return &harness{
		server: srv,
		client: storev1connect.NewShimStoreClient(ts.Client(), ts.URL),
		stream: storev1connect.NewShimStoreClient(h2cClient(), ts.URL),
		url:    ts.URL,
		logs:   sink,
		http:   ts.Client(),
	}
}

func agentID(value string) *conversationv1.AgentId {
	return &conversationv1.AgentId{Value: value}
}

func line(agent, pointer string, seq uint64) LineWritten {
	return LineWritten{
		AgentID: agent,
		Line: &storev1.StoreLineAt{
			At:   &storev1.StoreItemPointer{Value: pointer},
			Line: &storev1.StorePageLine{Book: &storev1.StorePageLine_PageAgentId{PageAgentId: agentID(agent)}},
		},
		WriteSeq: seq,
		// A row's place counts from one, so a line at none would read as one
		// every open already held.
		Position: int64(seq),
	}
}

func validEntry(writeID, upsertKey string) *storev1.StoreEntry {
	return &storev1.StoreEntry{
		Plane:     &storev1.Plane{Plane: &storev1.Plane_Stream{Stream: &storev1.PlaneStream{}}},
		WriteId:   writeID,
		UpsertKey: upsertKey,
		Entry: &storev1.StoreEntry_AgentUpdate{AgentUpdate: &storev1.StoreAgentUpdate{
			AgentInfo: &storev1.StoreAgentUpdate_ServeableFrame{ServeableFrame: &storev1.StorePageLine{Book: &storev1.StorePageLine_PageAgentId{PageAgentId: agentID("a1")}}},
		}},
	}
}

func attributedEntry(writeID, upsertKey, topLevel, book string) *storev1.StoreEntry {
	entry := validEntry(writeID, upsertKey)
	entry.GetAgentUpdate().TopLevel = agentID(topLevel)
	entry.GetAgentUpdate().GetServeableFrame().Book = &storev1.StorePageLine_PageAgentId{PageAgentId: agentID(book)}
	return entry
}

func writeOne(t *testing.T, h *harness) {
	t.Helper()
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:test",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))
	if err != nil {
		t.Fatalf("WriteBatch: %v", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("WriteBatch = %v, want the success arm", res.Msg.GetResult())
	}
}

func openSession(t *testing.T, h *harness, agent string) string {
	t.Helper()
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID(agent),
	}))
	if err != nil {
		t.Fatalf("OpenAgentSession: %v", err)
	}
	success := res.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("OpenAgentSession = %v, want the success arm", res.Msg.GetResult())
	}
	return success.GetWatch().GetValue()
}

// ---- WriteBatch ----

func TestBatchAttributionUsesSingularKeysForOneAgent(t *testing.T) {
	// Arrange.
	batch := &storev1.EntryBatch{Entries: []*storev1.StoreEntry{
		attributedEntry("w1", "u1", "agent-1", "agent-1"),
	}}

	// Act.
	got := batchAttribution(batch)

	// Assert.
	if got.AgentID != "agent-1" || got.BookAgentID != "agent-1" {
		t.Fatalf("batchAttribution = %+v, want singular agent and book", got)
	}
	if len(got.AgentIDs) != 0 || len(got.BookAgentIDs) != 0 {
		t.Fatalf("batchAttribution = %+v, want no aggregate keys", got)
	}
}

func TestBatchAttributionUsesSortedAggregateKeysForAMixedBatch(t *testing.T) {
	// Arrange.
	batch := &storev1.EntryBatch{Entries: []*storev1.StoreEntry{
		attributedEntry("w1", "u1", "agent-b", "book-b"),
		attributedEntry("w2", "u2", "agent-a", "book-a"),
	}}

	// Act.
	got := batchAttribution(batch)

	// Assert.
	if got.AgentID != "" || got.BookAgentID != "" {
		t.Fatalf("batchAttribution = %+v, want no arbitrary singular identity", got)
	}
	if strings.Join(got.AgentIDs, ",") != "agent-a,agent-b" {
		t.Fatalf("agent ids = %q, want deterministic aggregate attribution", got.AgentIDs)
	}
	if strings.Join(got.BookAgentIDs, ",") != "book-a,book-b" {
		t.Fatalf("book ids = %q, want deterministic aggregate attribution", got.BookAgentIDs)
	}
}

func TestBatchAttributionDoesNotSynthesizeAnAgentFromTheBook(t *testing.T) {
	// Arrange.
	batch := &storev1.EntryBatch{Entries: []*storev1.StoreEntry{
		attributedEntry("w1", "u1", "", "book-1"),
	}}

	// Act.
	got := batchAttribution(batch)

	// Assert.
	if got.AgentID != "" || len(got.AgentIDs) != 0 {
		t.Fatalf("batchAttribution = %+v, want no invented agent identity", got)
	}
	if got.BookAgentID != "book-1" {
		t.Fatalf("book agent id = %q, want book-1", got.BookAgentID)
	}
}

func TestWriteBatchSuccessArmOnACommittedBatch(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.writeResult = WriteResult{Written: 1}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:s1",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want the success arm", res.Msg.GetResult())
	}
}

// TestWriteBatchHandsTheStatedClassToTheStore pins that the class the caller
// stated is the class the writer queues the write in — never inferred.
func TestWriteBatchHandsTheStatedClassToTheStore(t *testing.T) {
	tests := []struct {
		name  string
		class *storev1.WriteClass
		want  WriteClass
	}{
		{name: "interactive", class: interactiveClass(), want: WriteInteractive},
		{name: "bulk", class: bulkClass(), want: WriteBulk},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
				WriteClass: tc.class,
				Producer:   "claude-shim:s1",
				Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
			}))

			// Assert.
			if err != nil || res.Msg.GetSuccess() == nil {
				t.Fatalf("WriteBatch = %v, %v; want the success arm", res, err)
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if len(store.classes) != 1 || store.classes[0] != tc.want {
				t.Fatalf("classes handed to the store = %v, want [%v]", store.classes, tc.want)
			}
		})
	}
}

func TestWriteBatchSuccessArmCarriesLegacyBookConflictSkips(t *testing.T) {
	// Arrange. The batch committed its new entry and skipped one legacy
	// book-conflict; the skip rides the SUCCESS arm, never a failure.
	store := newFakeStore()
	store.writeResult = WriteResult{Written: 1, Skipped: []SkippedEntry{
		{UpsertKey: "u1", FromBook: "agent-1", ToBook: "agent-2"},
	}}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "shim-claude-sidecar",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	success := res.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("result = %v, want the success arm", res.Msg.GetResult())
	}
	if len(success.GetSkipped()) != 1 {
		t.Fatalf("skipped = %d, want 1", len(success.GetSkipped()))
	}
	if got := success.GetSkipped()[0]; got.GetUpsertKey() != "u1" || got.GetFromBook() != "agent-1" || got.GetToBook() != "agent-2" {
		t.Fatalf("skipped[0] = {%s %s %s}, want {u1 agent-1 agent-2}", got.GetUpsertKey(), got.GetFromBook(), got.GetToBook())
	}
}

// AN UNPLACED ENTRY RIDES SUCCESS TOO: the batch was durable for every other
// entry, and the producer records the loss from the store's own account.
func TestWriteBatchSuccessArmCarriesUnplacedEntries(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.writeResult = WriteResult{Written: 1, Unplaced: []UnplacedEntry{
		{UpsertKey: "activity:toolu_nested", Detail: "no stored row holds this upsert_key"},
	}}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:s1",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	unplaced := res.Msg.GetSuccess().GetUnplaced()
	if len(unplaced) != 1 || unplaced[0].GetUpsertKey() != "activity:toolu_nested" || unplaced[0].GetDetail() != "no stored row holds this upsert_key" {
		t.Fatalf("unplaced = %v, want the one entry with the store's account", unplaced)
	}
}

func TestWriteBatchAnswersAnAbsorbedReplayWithTheSameSuccessArm(t *testing.T) {
	// Arrange. Every write_id landed before; nothing new was written.
	store := newFakeStore()
	store.writeResult = WriteResult{Absorbed: 3}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:s1",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want the success arm for an absorbed replay", res.Msg.GetResult())
	}
}

// catchUpPage is a page-only open of a1's book past the pointer p1.
func catchUpPage() *storev1.OpenAgentSessionRequest {
	return &storev1.OpenAgentSessionRequest{
		Agent:    agentID("a1"),
		Opening:  &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: &storev1.StoreItemPointer{Value: "p1"}},
		PageOnly: true,
	}
}

// writeThenOpen writes one valid entry stating THEN as its open, as the batch
// NAMED when its writer numbered it.
func writeThenOpen(t *testing.T, h *harness, named *storev1.WriterBatch, then *storev1.OpenAgentSessionRequest) *storev1.WriteBatchResponse {
	t.Helper()
	req := connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass:  interactiveClass(),
		Producer:    "claude-shim:s1",
		Batch:       &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
		ThenOpen:    then,
		WriterBatch: named,
	})
	req.Header().Set(RequestIDHeader, "req-7")
	res, err := h.client.WriteBatch(context.Background(), req)
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	return res.Msg
}

func TestWriteBatchAnswersTheOpenItStates(t *testing.T) {
	tests := []struct {
		name    string
		named   *storev1.WriterBatch
		written WriteResult
		then    *storev1.OpenAgentSessionRequest
		openErr error
		// wantOpens is every opening the store was asked for.
		wantOpens []string
		want      func(opened *storev1.OpenAgentSessionResponse) bool
	}{
		{
			name: "no open stated answers none and asks the store for none",
			want: func(opened *storev1.OpenAgentSessionResponse) bool { return opened == nil },
		},
		{
			name:      "a page-only open answers its page and mints no token",
			then:      catchUpPage(),
			wantOpens: []string{"known_through"},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return len(opened.GetSuccess().GetPage().GetLines()) == 1 && opened.GetSuccess().GetWatch() == nil
			},
		},
		{
			name:      "a batch sent again after it landed answers the open too",
			written:   WriteResult{Absorbed: 1},
			then:      catchUpPage(),
			wantOpens: []string{"known_through"},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return len(opened.GetSuccess().GetPage().GetLines()) == 1 && opened.GetSuccess().GetWatch() == nil
			},
		},
		{
			name:      "a numbered batch answers the open",
			named:     &storev1.WriterBatch{WriterId: "writer-1", Number: 1},
			written:   WriteResult{Written: 1},
			then:      catchUpPage(),
			wantOpens: []string{"known_through"},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return len(opened.GetSuccess().GetPage().GetLines()) == 1 && opened.GetSuccess().GetWatch() == nil
			},
		},
		{
			name:      "a numbered batch sent again answers the open too, though the answer kept for its number holds no page",
			named:     &storev1.WriterBatch{WriterId: "writer-1", Number: 1},
			written:   WriteResult{Resent: true},
			then:      catchUpPage(),
			wantOpens: []string{"known_through"},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return len(opened.GetSuccess().GetPage().GetLines()) == 1 && opened.GetSuccess().GetWatch() == nil
			},
		},
		{
			name:      "a watched open answers its page and a token",
			then:      &storev1.OpenAgentSessionRequest{Agent: agentID("a1")},
			wantOpens: []string{"repaint"},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return len(opened.GetSuccess().GetPage().GetLines()) == 1 && opened.GetSuccess().GetWatch().GetValue() != ""
			},
		},
		{
			name:      "a refused open is that verb's failure inside the write's success",
			then:      catchUpPage(),
			openErr:   fmt.Errorf("%w: p1", ErrStalePointer),
			wantOpens: []string{"known_through"},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return opened.GetFailure().GetStalePointer() != nil
			},
		},
		{
			name: "a malformed open is invalid_request inside the write's success, and never reaches the store",
			then: &storev1.OpenAgentSessionRequest{PageOnly: true},
			want: func(opened *storev1.OpenAgentSessionResponse) bool {
				return opened.GetFailure().GetInvalidRequest().GetField() == "agent"
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.opened = OpenedPage{Page: &storev1.AgentSessionPage{
				Lines:    []*storev1.StoreLineAt{{At: &storev1.StoreItemPointer{Value: "p2"}}},
				Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
			}, PinSeq: 7}
			store.openErr = test.openErr
			store.writeResult = test.written
			h := newHarness(t, store, 0)

			// Act.
			res := writeThenOpen(t, h, test.named, test.then)

			// Assert.
			if res.GetSuccess() == nil {
				t.Fatalf("result = %v, want the success arm of a durable batch", res.GetResult())
			}
			if opened := res.GetSuccess().GetOpened(); !test.want(opened) {
				t.Errorf("opened = %v", opened)
			}
			var opens []string
			for _, opening := range store.openedWith {
				opens = append(opens, opening.String())
			}
			if strings.Join(opens, ",") != strings.Join(test.wantOpens, ",") {
				t.Errorf("the store was opened with %v, want %v", opens, test.wantOpens)
			}
		})
	}
}

func TestWriteBatchThatFailsPerformsNoOpen(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.writeErr = fmt.Errorf("%w: disk is gone", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res := writeThenOpen(t, h, nil, catchUpPage())

	// Assert.
	if res.GetFailure() == nil || len(store.openedWith) != 0 {
		t.Fatalf("result = %v with %d opens, want the failure arm and no open", res.GetResult(), len(store.openedWith))
	}
}

func TestWriteBatchOpensOnceTheBatchIsWrittenAndHandedOut(t *testing.T) {
	// Arrange. An open that counts the batches written, and the lines a standing
	// watch has been handed, by then.
	store := newFakeStore()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p1", 1)}}
	h := newHarness(t, store, 0)
	sub := h.server.fan.subscribe("a1", "hash")
	defer h.server.fan.unsubscribe(sub)
	var written, handedOut int
	store.onOpen = func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		written, handedOut = len(store.writes), len(sub.items)
	}

	// Act.
	writeThenOpen(t, h, nil, catchUpPage())

	// Assert.
	if written != 1 || handedOut != 1 {
		t.Fatalf("the open ran after %d writes and %d lines handed out, want one of each", written, handedOut)
	}
}

// TestAFragmentsPageIsReadForEachReply: a batch of fragments alone commits
// nothing, so its answer is kept in memory for a resend. The page a reply carries
// is that reply's own, and is never in what is kept.
func TestAFragmentsPageIsReadForEachReply(t *testing.T) {
	// Arrange: an open block with a row, on a real database.
	t.Setenv(db.EnvTestUnsyncedWrites, "1")
	dbLogs := &syncBuffer{}
	dbLogs.failOnUnexpectedErrors(t)
	store, err := db.Open(filepath.Join(t.TempDir(), "store.db"), logging.New(dbLogs, io.Discard, true))
	if err != nil {
		t.Fatalf("db.Open: %v", err)
	}
	t.Cleanup(func() { testclose.OrFail(t, store) })
	h := newHarness(t, store, 0)
	send := func(number uint64, writeID string, response *conversationv1.AgentResponse) *storev1.WriteBatchSuccess {
		t.Helper()
		res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
			WriteClass:  interactiveClass(),
			Producer:    "claude-shim:s1",
			Batch:       &storev1.EntryBatch{Entries: []*storev1.StoreEntry{responseBlockEntry(writeID, response)}},
			WriterBatch: &storev1.WriterBatch{WriterId: "writer-1", Number: number},
			ThenOpen:    &storev1.OpenAgentSessionRequest{Agent: agentID("a1"), PageOnly: true},
		}))
		if err != nil || res.Msg.GetSuccess() == nil {
			t.Fatalf("WriteBatch %d = %v, %v; want success", number, res, err)
		}
		return res.Msg.GetSuccess()
	}
	begins := uint64(0)
	start := &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: &conversationv1.AgentResponseStart{}}}
	fragment := &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{Update: &conversationv1.AgentResponseUpdate{NewMarkdown: "Hello", BeginsAtByte: &begins}}}
	send(1, "w-start", start)

	// Act: the fragment, then the same batch again.
	replies := []*storev1.WriteBatchSuccess{send(2, "w-fragment", fragment), send(2, "w-fragment", fragment)}

	// Assert.
	for i, reply := range replies {
		lines := reply.GetOpened().GetSuccess().GetPage().GetLines()
		if len(lines) != 1 {
			t.Fatalf("reply %d opened %v, want the block's one line", i, reply.GetOpened())
		}
		text := lines[0].GetLine().GetAgentItem().GetAgentFrame().GetUpdate().GetActivity().GetResponse().GetStart().GetMarkdownSoFar()
		if text != "Hello" {
			t.Errorf("reply %d's page holds %q, want the text said once", i, text)
		}
	}
	answer, committed, err := store.CommittedBatchAnswer(context.Background(), &storev1.WriterBatch{WriterId: "writer-1", Number: 2}, errors.New("resent"))
	if err != nil || !committed || answer.Answer().GetOpened() != nil {
		t.Errorf("the answer kept for the batch = %v, %v, %v; want one with no page", answer.Answer(), committed, err)
	}
}

// responseBlockEntry is one stream-plane write of agent a1's one response block.
func responseBlockEntry(writeID string, response *conversationv1.AgentResponse) *storev1.StoreEntry {
	entry := attributedEntry(writeID, "activity:block-1", "a1", "a1")
	entry.GetAgentUpdate().GetServeableFrame().AgentItem = &storev1.StoreAgentItem{Item: &storev1.StoreAgentItem_AgentFrame{AgentFrame: &conversationv1.AgentFrame{
		AgentId: agentID("a1"),
		Result: &conversationv1.AgentFrame_Update{Update: &conversationv1.AgentUpdate{Update: &conversationv1.AgentUpdate_Activity{Activity: &conversationv1.AgentActivity{
			ActivityId: &conversationv1.AgentActivityId{Value: "block-1"},
			Item:       &conversationv1.AgentActivity_Response{Response: response},
		}}}},
	}}}
	return entry
}

func TestWriteBatchsOpenIsRecordedAgainstTheWritesProcedureAndRequest(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act: an open the server itself refuses.
	writeThenOpen(t, h, nil, &storev1.OpenAgentSessionRequest{PageOnly: true})

	// Assert.
	rec, ok := findRecord(t, h.logs, "store.rpc.open-agent-session", "warn")
	if !ok {
		t.Fatalf("records = %+v, want the refused open recorded at warn", records(t, h.logs))
	}
	if rec.Context["rpc"] != storev1connect.ShimStoreWriteBatchProcedure || rec.RequestID != "req-7" {
		t.Errorf("rpc = %v, request = %q, want %q and %q", rec.Context["rpc"], rec.RequestID, storev1connect.ShimStoreWriteBatchProcedure, "req-7")
	}
}

func TestWriteBatchMapsAStorageFailureToTheFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.writeErr = fmt.Errorf("%w: disk is gone", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:s1",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert. A refusal is an HTTP 200 with the typed arm, never a Connect error.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil (a refusal is not a transport error)", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
	// internal/db logged this failure already; the server must not record it a
	// second time, only trace that it answered the failure arm.
	if _, ok := findRecord(t, h.logs, "store.rpc.write-batch", "error"); ok {
		t.Fatalf("records = %+v, want no second error record for a db failure", records(t, h.logs))
	}
	var found bool
	for _, rec := range records(t, h.logs) {
		if rec.Operation == "store.rpc.write-batch" && rec.Level == "debug" && rec.Context["refusal_site"] == SiteDatabaseFailure {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("records = %+v, want a verbose trace at site %q", records(t, h.logs), SiteDatabaseFailure)
	}
}

func TestWriteBatchRefusesARequestNamingNoProducer(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert. The store must not be touched by a refused request.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
	if len(store.writes) != 0 {
		t.Fatalf("store writes = %d, want 0: validation runs before the store is touched", len(store.writes))
	}
}

func TestWriteBatchRefusalIsLoggedAtItsSite(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	if _, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:s1",
		Batch:      &storev1.EntryBatch{},
	})); err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}

	// Assert.
	rec, ok := findRecord(t, h.logs, "store.rpc.write-batch", "warn")
	if !ok || rec.Context["refusal_site"] != SiteBatchEmpty {
		t.Fatalf("records = %+v, want a warn record at site %q", records(t, h.logs), SiteBatchEmpty)
	}
}

// TestAnUnclassifiedWriteIsRefusedAndLogged: a write that states no class is
// answered with invalid_request naming write_class, never reaches the store,
// and leaves one warn record at its site.
func TestAnUnclassifiedWriteIsRefusedAndLogged(t *testing.T) {
	tests := []struct {
		name  string
		class *storev1.WriteClass
	}{
		{name: "no class message", class: nil},
		{name: "a class message with no arm", class: &storev1.WriteClass{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
				WriteClass: tc.class,
				Producer:   "claude-shim:s1",
				Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
			}))

			// Assert.
			if err != nil || res.Msg.GetFailure().GetInvalidRequest().GetField() != "write_class" {
				t.Fatalf("WriteBatch = %v, %v; want invalid_request naming write_class", res, err)
			}
			store.mu.Lock()
			writes := len(store.classes)
			store.mu.Unlock()
			if writes != 0 {
				t.Fatalf("store writes = %d, want 0", writes)
			}
			rec, ok := findRecord(t, h.logs, "store.rpc.write-batch", "warn")
			if !ok || rec.Context["refusal_site"] != SiteWriteClassUnset {
				t.Fatalf("records = %+v, want a warn record at site %q", records(t, h.logs), SiteWriteClassUnset)
			}
		})
	}
}

// ---- a batch its writer numbered ----

// numberedWrite is a write of ENTRY its writer numbered, on CLASS.
func numberedWrite(class *storev1.WriteClass, named *storev1.WriterBatch, entry *storev1.StoreEntry) *storev1.WriteBatchRequest {
	return &storev1.WriteBatchRequest{WriteClass: class, WriterBatch: named, Producer: "claude-shim:s1",
		Batch: &storev1.EntryBatch{Entries: []*storev1.StoreEntry{entry}}}
}

func TestWriteBatchHandsTheStoreTheNameOfANumberedBatch(t *testing.T) {
	tests := []struct {
		name  string
		named *storev1.WriterBatch
		want  int
	}{
		{name: "a numbered batch is written under its name", named: &storev1.WriterBatch{WriterId: "writer-1", Number: 7}, want: 1},
		{name: "a batch nobody numbered is written under none", named: nil, want: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(numberedWrite(interactiveClass(), tc.named, validEntry("w1", "u1"))))

			// Assert.
			if err != nil || res.Msg.GetSuccess() == nil {
				t.Fatalf("WriteBatch = %v, %v; want the success arm", res, err)
			}
			if len(store.writes) != 1 || len(store.named) != tc.want {
				t.Fatalf("writes = %d named = %v, want 1 write and %d named", len(store.writes), store.named, tc.want)
			}
			if tc.want == 1 && !proto.Equal(store.named[0], tc.named) {
				t.Fatalf("named = %v, want %v", store.named[0], tc.named)
			}
		})
	}
}

// TestABatchThatNamesItselfWrongIsRefusedAndLogged: each way a writer can name
// its batch wrong is refused outright. The store is not asked what the name is
// owed, because a wrong name asks about nothing.
func TestABatchThatNamesItselfWrongIsRefusedAndLogged(t *testing.T) {
	tests := []struct {
		name  string
		class *storev1.WriteClass
		named *storev1.WriterBatch
		field string
		site  string
	}{
		{"no writer id", interactiveClass(), &storev1.WriterBatch{Number: 1}, "writer_batch.writer_id", SiteWriterIDEmpty},
		{"number 0", interactiveClass(), &storev1.WriterBatch{WriterId: "writer-1"}, "writer_batch.number", SiteWriterBatchNumberZero},
		{"a bulk write", &storev1.WriteClass{WriteClass: &storev1.WriteClass_Bulk{Bulk: &storev1.WriteClassBulk{}}},
			&storev1.WriterBatch{WriterId: "writer-1", Number: 1}, "writer_batch", SiteWriterBatchNotInteractive},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.committed = &WriteResult{Resent: true}
			h := newHarness(t, store, 0)
			h.logs.Reset()

			// Act.
			res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(numberedWrite(tc.class, tc.named, validEntry("w1", "u1"))))

			// Assert.
			if err != nil || res.Msg.GetFailure().GetInvalidRequest().GetField() != tc.field {
				t.Fatalf("WriteBatch = %v, %v; want invalid_request naming %s", res, err, tc.field)
			}
			if storeTouched(store) {
				t.Fatal("a batch that names itself wrong reached the store")
			}
			if rec := oneNormalRecord(t, h.logs); rec.Level != "warn" || rec.Context["refusal_site"] != tc.site {
				t.Fatalf("record = %+v, want one warn at site %q", rec, tc.site)
			}
		})
	}
}

// TestACommittedNumberAnswersBeforeItsContentIsRefused: the content of each
// case is one the store refuses. A batch already committed under that number is
// still given the answer it is owed, and any other is refused as ever.
func TestACommittedNumberAnswersBeforeItsContentIsRefused(t *testing.T) {
	refusedContent := func() *storev1.WriteBatchRequest {
		return numberedWrite(interactiveClass(), &storev1.WriterBatch{WriterId: "writer-1", Number: 3}, validEntry("w1", ""))
	}

	t.Run("already committed: the stored answer and the page asked for, and no refusal recorded", func(t *testing.T) {
		// Arrange.
		store := newFakeStore()
		store.committed = &WriteResult{Resent: true, Skipped: []SkippedEntry{{UpsertKey: "u9", FromBook: "a", ToBook: "b"}}}
		store.opened = OpenedPage{Page: &storev1.AgentSessionPage{
			Lines:    []*storev1.StoreLineAt{{At: &storev1.StoreItemPointer{Value: "p2"}}},
			Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
		}}
		h := newHarness(t, store, 0)
		h.logs.Reset()
		req := refusedContent()
		req.ThenOpen = catchUpPage()

		// Act.
		res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(req))

		// Assert.
		if err != nil || len(res.Msg.GetSuccess().GetSkipped()) != 1 {
			t.Fatalf("WriteBatch = %v, %v; want the stored answer with its one skip", res, err)
		}
		if lines := res.Msg.GetSuccess().GetOpened().GetSuccess().GetPage().GetLines(); len(lines) != 1 {
			t.Fatalf("opened = %v, want the page the batch asked for", res.Msg.GetSuccess().GetOpened())
		}
		if len(store.writes) != 0 {
			t.Fatalf("store writes = %d, want 0", len(store.writes))
		}
		if rec, ok := findRecord(t, h.logs, "store.rpc.write-batch", "warn"); ok {
			t.Fatalf("a refusal was recorded for a committed batch: %+v", rec)
		}
		var ref *refusal
		if !errors.As(store.committedRefusal, &ref) || ref.site != SiteEntryUpsertKeyEmpty {
			t.Fatalf("the store was told %v, want the refusal at %q for its record", store.committedRefusal, SiteEntryUpsertKeyEmpty)
		}
	})

	t.Run("a new number: refused and recorded", func(t *testing.T) {
		// Arrange.
		store := newFakeStore()
		h := newHarness(t, store, 0)
		h.logs.Reset()

		// Act.
		res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(refusedContent()))

		// Assert.
		if err != nil || res.Msg.GetFailure().GetInvalidRequest().GetField() != "entries[0].upsert_key" {
			t.Fatalf("WriteBatch = %v, %v; want invalid_request naming the entry", res, err)
		}
		if rec := oneNormalRecord(t, h.logs); rec.Context["refusal_site"] != SiteEntryUpsertKeyEmpty {
			t.Fatalf("record = %+v, want site %q", rec, SiteEntryUpsertKeyEmpty)
		}
	})

	t.Run("the lookup fails: a storage failure, which the writer resends", func(t *testing.T) {
		// Arrange.
		store := newFakeStore()
		store.committedErr = fmt.Errorf("%w: disk is gone", ErrStorage)
		h := newHarness(t, store, 0)

		// Act.
		res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(refusedContent()))

		// Assert.
		if err != nil || res.Msg.GetFailure().GetStorageFailure() == nil {
			t.Fatalf("WriteBatch = %v, %v; want the storage_failure arm", res, err)
		}
	})
}

// ---- OpenAgentSession ----

func TestOpenAgentSessionAnswersAPageAndAToken(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{
		Lines:    []*storev1.StoreLineAt{line("a1", "p1", 7).Line},
		Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
		Heads:    []*storev1.StoreTurnHead{{Line: line("a1", "p-prompt", 1).Line, Between: &storev1.StoreTurnHead_StepsBetween{StepsBetween: &storev1.StoreTurnHeadStepsBetween{}}}},
	}, PinSeq: 7}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("a1"),
	}))

	// Assert.
	if err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}
	success := res.Msg.GetSuccess()
	if !proto.Equal(success.GetPage(), store.opened.Page) || success.GetWatch().GetValue() == "" {
		t.Fatalf("result = %v, want the store's page whole, its turn heads included, and a minted token", res.Msg.GetResult())
	}
}

func TestOpenAgentSessionPassesTheRequestsOpeningToTheStore(t *testing.T) {
	tests := []struct {
		name string
		req  *storev1.OpenAgentSessionRequest
		want string
	}{
		{name: "unset is the repaint", req: &storev1.OpenAgentSessionRequest{Agent: agentID("a1")}, want: "repaint"},
		{
			name: "known_through is the catch-up",
			req: &storev1.OpenAgentSessionRequest{Agent: agentID("a1"),
				Opening: &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: &storev1.StoreItemPointer{Value: "p9"}}},
			want: "known_through",
		},
		{
			name: "tail_only is the tail-only open",
			req: &storev1.OpenAgentSessionRequest{Agent: agentID("a1"),
				Opening: &storev1.OpenAgentSessionRequest_TailOnly{TailOnly: &storev1.AgentSessionTailOnly{}}},
			want: "tail_only",
		},
		{
			name: "vouched rides on the repaint",
			req:  &storev1.OpenAgentSessionRequest{Agent: agentID("a1"), Vouched: true},
			want: "repaint+vouched",
		},
		{
			name: "vouched rides on the tail-only open",
			req: &storev1.OpenAgentSessionRequest{Agent: agentID("a1"), Vouched: true,
				Opening: &storev1.OpenAgentSessionRequest_TailOnly{TailOnly: &storev1.AgentSessionTailOnly{}}},
			want: "tail_only+vouched",
		},
		{
			name: "written_through is the resume",
			req: &storev1.OpenAgentSessionRequest{Agent: agentID("a1"),
				Opening: &storev1.OpenAgentSessionRequest_WrittenThrough{WrittenThrough: &storev1.StoreWriteMark{Value: "m7"}}},
			want: "written_through",
		},
		{
			name: "updated_since rides on the catch-up",
			req: &storev1.OpenAgentSessionRequest{Agent: agentID("a1"), UpdatedSince: &storev1.StoreWriteMark{Value: "m7"},
				Opening: &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: &storev1.StoreItemPointer{Value: "p9"}}},
			want: "known_through+updated_since",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.opened = OpenedPage{Page: &storev1.AgentSessionPage{
				Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
			}, PinSeq: 7}
			h := newHarness(t, store, 0)

			// Act.
			_, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(test.req))

			// Assert.
			if err != nil {
				t.Fatalf("OpenAgentSession = %v, want nil", err)
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if len(store.openedWith) != 1 || store.openedWith[0].String() != test.want {
				t.Fatalf("store opened with %v, want one %q", store.openedWith, test.want)
			}
		})
	}
}

func TestOpenAgentSessionAnswersTheBooksNewestItem(t *testing.T) {
	tests := []struct {
		name     string
		pageOnly bool
	}{
		{name: "a watched open", pageOnly: false},
		{name: "a page-only open", pageOnly: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.opened = OpenedPage{Page: &storev1.AgentSessionPage{
				Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
			}, PinSeq: 7, Newest: &storev1.StoreItemPointer{Value: "p7"}}
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
				Agent: agentID("a1"), PageOnly: test.pageOnly,
			}))

			// Assert.
			if err != nil {
				t.Fatalf("OpenAgentSession = %v, want nil", err)
			}
			if got := res.Msg.GetSuccess().GetNewest().GetValue(); got != "p7" {
				t.Fatalf("newest = %q, want %q", got, "p7")
			}
		})
	}
}

func TestOpenAgentSessionStatesTheMarkItsTailBeginsAt(t *testing.T) {
	tests := []struct {
		name     string
		pageOnly bool
		want     string
	}{
		{name: "a watched open states its pin's mark", want: fakeMark("a1", 7)},
		{name: "a page-only open has no tail and states none", pageOnly: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.opened.PinSeq = 7
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
				Agent: agentID("a1"), PageOnly: test.pageOnly,
			}))

			// Assert.
			if err != nil || res.Msg.GetSuccess() == nil {
				t.Fatalf("OpenAgentSession = %v, %v; want success", res, err)
			}
			if got := res.Msg.GetSuccess().GetWrittenThrough().GetValue(); got != test.want {
				t.Fatalf("written_through = %q, want %q", got, test.want)
			}
		})
	}
}

// openSince is an open by a pointer that states a mark beside it.
func openSince(mark string) *storev1.OpenAgentSessionRequest {
	return &storev1.OpenAgentSessionRequest{
		Agent:        agentID("a1"),
		Opening:      &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: &storev1.StoreItemPointer{Value: "p2"}},
		UpdatedSince: &storev1.StoreWriteMark{Value: mark},
	}
}

func TestOpenAgentSessionAnswersAMarkBesideThePointerVerbatim(t *testing.T) {
	// Arrange. The verbatim answer is how a caller tells this store from one
	// older than the field, which answers its own pin's mark.
	store := newFakeStore()
	store.opened.PinSeq, store.opened.ReplayFrom = 7, 3
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(openSince("m3")))

	// Assert.
	if err != nil || res.Msg.GetSuccess() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want success", res, err)
	}
	if got := res.Msg.GetSuccess().GetWrittenThrough().GetValue(); got != "m3" {
		t.Fatalf("written_through = %q, want the stated mark %q", got, "m3")
	}
}

func TestOpenAgentSessionFailsWhenItsMarkCannotBeMinted(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.markErr = fmt.Errorf("%w: read failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("a1")}))

	// Assert.
	if err != nil || res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want storage_failure", res, err)
	}
}

func TestOpenAgentSessionLeavesNoTokenWhenItsMarkCannotBeMinted(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.markErr = fmt.Errorf("%w: read failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	_, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("a1")}))

	// Assert: the caller was given no token, so none may stay behind.
	if err != nil {
		t.Fatalf("OpenAgentSession: %v", err)
	}
	if got := h.server.tokens.outstanding(); got != 0 {
		t.Fatalf("outstanding tokens = %d, want 0", got)
	}
}

func TestOpenAgentSessionRecordsAStaleWriteMarkAtInfo(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.openErr = fmt.Errorf("%w: another database", ErrStaleWriteMark)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("a1"),
		Opening: &storev1.OpenAgentSessionRequest_WrittenThrough{WrittenThrough: &storev1.StoreWriteMark{Value: "m7"}}}))

	// Assert.
	if err != nil || res.Msg.GetFailure().GetStaleWriteMark() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want stale_write_mark", res, err)
	}
	rec, ok := findRecord(t, h.logs, "store.rpc.open-agent-session", "info")
	if !ok || rec.Context["refusal_site"] != SiteStaleWriteMark || rec.Context["refusal_kind"] != "stale_write_mark" {
		t.Fatalf("records = %+v, want an info record at site %q", records(t, h.logs), SiteStaleWriteMark)
	}
}

func TestOpenAgentSessionRecordsCarryTheAgentAndBook(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{}, PinSeq: 7}
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("agent-1"),
	})); err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}

	// Assert.
	found := false
	for _, rec := range records(t, h.logs) {
		if rec.Operation != "store.rpc.open-agent-session" {
			continue
		}
		found = true
		if rec.Context["agent_id"] != "agent-1" || rec.Context["book_agent_id"] != "agent-1" {
			t.Fatalf("record = %+v, want request-scoped agent and book", rec)
		}
	}
	if !found {
		t.Fatal("no open-agent-session record found")
	}
}

// openPageOnly runs the one-shot open a caller uses when no watch will follow,
// and asserts the answer carries no token.
func openPageOnly(t *testing.T, h *harness, agent string) {
	t.Helper()
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID(agent), PageOnly: true,
	}))
	if err != nil {
		t.Fatalf("OpenAgentSession: %v", err)
	}
	success := res.Msg.GetSuccess()
	if success == nil {
		t.Fatalf("OpenAgentSession = %v, want the success arm", res.Msg.GetResult())
	}
	if success.GetWatch() != nil {
		t.Fatalf("watch = %v, want UNSET for a page-only open", success.GetWatch())
	}
}

// TestOpenAgentSessionMintsNoTokenForAPageOnlyRead: the caller said no watch
// follows, so there is nothing to mint and nothing to answer with.
func TestOpenAgentSessionMintsNoTokenForAPageOnlyRead(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{
		Lines:    []*storev1.StoreLineAt{line("a1", "p1", 7).Line},
		Boundary: &storev1.AgentSessionPage_Floor{Floor: &storev1.ReadAgentPageFloor{}},
	}, PinSeq: 7}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("a1"), PageOnly: true,
	}))

	// Assert. The page is served in full; only the token is withheld.
	if err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}
	success := res.Msg.GetSuccess()
	if success == nil || len(success.GetPage().GetLines()) != 1 {
		t.Fatalf("result = %v, want one page line", res.Msg.GetResult())
	}
	if success.GetWatch() != nil {
		t.Fatalf("watch = %v, want UNSET for a page-only open", success.GetWatch())
	}
}

// TestOpenAgentSessionRetainsTheTokenAnOrdinaryOpenMinted: the ordinary open is
// untouched — a watch is coming, so the registry holds the token for it.
func TestOpenAgentSessionRetainsTheTokenAnOrdinaryOpenMinted(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	token := openSession(t, h, "a1")

	// Assert.
	if token == "" {
		t.Fatalf("watch token = %q, want a minted token", token)
	}
	if got := h.server.tokens.outstanding(); got != 1 {
		t.Fatalf("outstanding = %d, want 1", got)
	}
}

// TestWatchRefusesTheBookOfAPageOnlyOpen: a page-only open leaves the caller
// with no token, so the watch it cannot address meets the ordinary refusal
// rather than any arm of its own.
func TestWatchRefusesTheBookOfAPageOnlyOpen(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)
	openPageOnly(t, h, "a1")

	// Act.
	err := startWatch(h, context.Background(), "").refusal(t)

	// Assert.
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeNotFound)
	}
	rec, ok := findRecord(t, h.logs, "store.rpc.watch-agent-session", "warn")
	if !ok || rec.Context["refusal_site"] != SiteTokenEmpty {
		t.Fatalf("records = %+v, want a warn record at site %q", records(t, h.logs), SiteTokenEmpty)
	}
}

// TestOutstandingTokensIsZeroAfterAOneTurnSessionsPageOnlyOpens: the two
// one-shot reads a single turn performs — the opening page and the teardown's
// book head — leave the registry exactly as they found it.
func TestOutstandingTokensIsZeroAfterAOneTurnSessionsPageOnlyOpens(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	openPageOnly(t, h, "a1")
	openPageOnly(t, h, "a1")

	// Assert.
	if got := h.server.tokens.outstanding(); got != 0 {
		t.Fatalf("outstanding = %d, want 0", got)
	}
}

func TestShutdownStatesTheOutstandingTokens(t *testing.T) {
	// Arrange: two opens mint a token nothing spends, and one page-only open
	// mints none.
	sink := &syncBuffer{}
	sink.failOnUnexpectedErrors(t)
	srv := New(newFakeStore(), logging.New(sink, io.Discard, true), 0)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := storev1connect.NewShimStoreClient(ts.Client(), ts.URL)
	for _, pageOnly := range []bool{false, false, true} {
		if _, err := client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
			Agent: agentID("a1"), PageOnly: pageOnly,
		})); err != nil {
			t.Fatalf("OpenAgentSession: %v", err)
		}
	}

	// Act.
	ctx, cancel := context.WithTimeout(context.Background(), openBound)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}

	// Assert.
	rec, ok := findRecord(t, sink, "store.shutdown", "info")
	if !ok || !strings.Contains(rec.Message, "outstanding_tokens=2") {
		t.Fatalf("store.shutdown record = %+v (%v), want it to state outstanding_tokens=2", rec, ok)
	}
}

func TestAWatchStreamServesOverHTTP11(t *testing.T) {
	// Arrange: the harness's plain client speaks HTTP/1.1, and a watch with a
	// line to replay answers its first frame at once.
	store := newFakeStore()
	store.since = []LineWritten{line("a1", "p1", 1)}
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithTimeout(context.Background(), openBound)
	defer cancel()

	// Act.
	stream, err := h.client.WatchAgentSession(ctx, connect.NewRequest(&storev1.WatchAgentSessionRequest{
		Watch: &storev1.AgentSessionToken{Value: token},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WatchAgentSession over HTTP/1.1 = %v", err)
	}
	// THE CANCEL GOES FIRST: closing an HTTP/1.1 stream drains its body, which
	// a standing watch never ends on its own.
	defer func() {
		cancel()
		stream.Close() //nolint:errcheck // test teardown
	}()
	if !stream.Receive() {
		t.Fatalf("Receive over HTTP/1.1 = false: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p1" {
		t.Fatalf("first pointer = %q, want p1", got)
	}
}

func TestOpenAgentSessionRefusesAnAgentIdWithNoValue(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID(""),
	}))

	// Assert.
	if err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
}

// TestWriteBatchRecordsAStorageRefusalAgainstItsProcedure: a request the
// storage layer refuses is a refusal of THIS call, and the only record that can
// name the procedure is written here.
func TestWriteBatchRecordsAStorageRefusalAgainstItsProcedure(t *testing.T) {
	// Arrange. The malformed part is inside the envelope this layer keeps
	// opaque, so the storage layer is what refuses it.
	store := newFakeStore()
	store.writeErr = fmt.Errorf("%w: entries[0].agent_update sets no `agent_info` arm", ErrInvalid)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:test",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
	rec, ok := findRecord(t, h.logs, "store.rpc.write-batch", "warn")
	if !ok {
		t.Fatalf("records = %+v, want the refusal recorded at warn", records(t, h.logs))
	}
	if rec.Context["rpc"] != storev1connect.ShimStoreWriteBatchProcedure {
		t.Errorf("rpc = %v, want %q", rec.Context["rpc"], storev1connect.ShimStoreWriteBatchProcedure)
	}
	if rec.Context["refusal_site"] != SiteStoreRefusedRequest {
		t.Errorf("refusal_site = %v, want %q", rec.Context["refusal_site"], SiteStoreRefusedRequest)
	}
}

func TestOpenAgentSessionMapsAStalePointerToTheFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.openErr = fmt.Errorf("%w: known_through names no position in this book", ErrStalePointer)
	h := newHarness(t, store, 0)
	h.logs.Reset()

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("a1"), Opening: &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: &storev1.StoreItemPointer{Value: "p9"}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStalePointer() == nil {
		t.Fatalf("result = %v, want the stale_pointer arm", res.Msg.GetResult())
	}
	// A REFUSED REQUEST IS THIS LAYER'S RECORD TO WRITE, at warn: the storage
	// layer's own trace names a statement and a table and ties the refusal to
	// nothing, while only this layer knows the rpc, the request id and the
	// producer it belongs to. It is a `warn` and never an `error`, because a
	// pointer that has moved is an ordinary race whose recovery is a repaint.
	rec := oneNormalRecord(t, h.logs)
	if rec.Operation != "store.rpc.open-agent-session" || rec.Level != "warn" || rec.Context["refusal_site"] != SiteStalePointer {
		t.Fatalf("record = %+v, want a warn record of store.rpc.open-agent-session at site %q", rec, SiteStalePointer)
	}
}

// TestOpenAgentSessionMapsAnUnknownAgentToItsOwnArm: the storage layer's
// ErrUnknownAgent becomes unknown_agent on the wire and never invalid_request,
// because the request was well formed and respelling it cannot help.
func TestOpenAgentSessionMapsAnUnknownAgentToItsOwnArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.openErr = fmt.Errorf("%w: agent \"ghost\" names no book of this store", ErrUnknownAgent)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("ghost"),
	}))

	// Assert.
	if err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetUnknownAgent() == nil {
		t.Fatalf("failure kind = %v, want unknown_agent", res.Msg.GetFailure().GetKind())
	}
}

// TestOpenAgentSessionRecordsAnUnknownAgentAtInfoWithBothRefusalKeys: a refused
// request belongs to the CALL, so this layer writes the one normal-level record
// — and for this class it is an `info`, because "no such book" is the verb's
// ordinary answer rather than a report that something is wrong. The record is
// still a normal-level one carrying both refusal keys, so an operator counting
// refusals loses nothing.
func TestOpenAgentSessionRecordsAnUnknownAgentAtInfoWithBothRefusalKeys(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.openErr = fmt.Errorf("%w: agent \"ghost\" names no book of this store", ErrUnknownAgent)
	h := newHarness(t, store, 0)
	h.logs.Reset()

	// Act.
	if _, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("ghost"),
	})); err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}

	// Assert.
	rec := oneNormalRecord(t, h.logs)
	if rec.Operation != "store.rpc.open-agent-session" || rec.Level != "info" || rec.Context["refusal_site"] != SiteUnknownAgent || rec.Context["refusal_kind"] != "unknown_agent" {
		t.Fatalf("record = %+v, want one info record of store.rpc.open-agent-session at site %q and kind %q", rec, SiteUnknownAgent, "unknown_agent")
	}
}

// TestOpenAgentSessionDoesNotRecordAnUnknownAgentAtWarnOrError: the whole point
// of the class carrying its own level. An open against an agent whose first row
// has not landed yet is a request the consumer makes on every cold bring-up, and
// a store that wrote a warning for it made every healthy run look degraded.
func TestOpenAgentSessionDoesNotRecordAnUnknownAgentAtWarnOrError(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.openErr = fmt.Errorf("%w: agent \"ghost\" names no book of this store", ErrUnknownAgent)
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("ghost"),
	})); err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}

	// Assert.
	for _, level := range []string{"warn", "error"} {
		if _, loud := findRecord(t, h.logs, "store.rpc.open-agent-session", level); loud {
			t.Fatalf("an unknown agent produced a %s record: %+v", level, records(t, h.logs))
		}
	}
}

func TestOpenAgentSessionServesAnEmptyBookAsALegalPage(t *testing.T) {
	// Arrange. An agent the store knows but that has no rows is an empty book,
	// not an unknown agent; the fake answers the empty page the db would.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{
		Agent: agentID("fresh"),
	}))

	// Assert.
	if err != nil {
		t.Fatalf("OpenAgentSession = %v, want nil", err)
	}
	success := res.Msg.GetSuccess()
	if success == nil || len(success.GetPage().GetLines()) != 0 || success.GetWatch().GetValue() == "" {
		t.Fatalf("result = %v, want an empty page with a valid token", res.Msg.GetResult())
	}
}

// ---- WatchAgentSession ----

// watcher runs one WatchAgentSession call off the test goroutine.
//
// THE CALL ITSELF BLOCKS UNTIL THE SERVER WRITES RESPONSE HEADERS, which a
// Connect server stream does on its first frame. A test that must observe a
// STANDING watch — one that has subscribed but has nothing to deliver yet —
// therefore cannot wait on the call; it waits on the fake store's FollowBook
// gate instead, which is entered strictly after the subscription.
type watcher struct {
	streamc chan *connect.ServerStreamForClient[storev1.WatchAgentSessionResponse]
	errc    chan error
}

func startWatch(h *harness, ctx context.Context, token string) *watcher {
	return startWatchOf(h, ctx, &storev1.AgentSessionToken{Value: token})
}

// startStandingWatch is startWatch, returned once the watch stands: entered is
// the fake store's gate, which its replay query closes. A watch that ended
// before it is the test's failure.
func startStandingWatch(t *testing.T, h *harness, ctx context.Context, token string, entered <-chan struct{}) *watcher {
	t.Helper()
	w := startWatch(h, ctx, token)
	var ended error
	select {
	case <-entered:
		return w
	case ended = <-w.errc:
	case stream := <-w.streamc:
		select {
		case <-entered:
			w.streamc <- stream
			return w
		default:
			defer testclose.OrFail(t, stream)
			for stream.Receive() {
			}
			ended = stream.Err()
		}
	}
	t.Fatalf("the watch ended before its replay was read: %v", ended)
	return nil
}

// startWatchOf is startWatch with the token message itself, which a request
// may also leave out.
func startWatchOf(h *harness, ctx context.Context, token *storev1.AgentSessionToken) *watcher {
	w := &watcher{
		streamc: make(chan *connect.ServerStreamForClient[storev1.WatchAgentSessionResponse], 1),
		errc:    make(chan error, 1),
	}
	go func() {
		stream, err := h.stream.WatchAgentSession(ctx, connect.NewRequest(&storev1.WatchAgentSessionRequest{
			Watch: token,
		}))
		if err != nil {
			w.errc <- err
			return
		}
		w.streamc <- stream
	}()
	return w
}

// open blocks until the stream is readable and fails if it was refused.
func (w *watcher) open(t *testing.T) *connect.ServerStreamForClient[storev1.WatchAgentSessionResponse] {
	t.Helper()
	select {
	case stream := <-w.streamc:
		t.Cleanup(func() { testclose.OrFail(t, stream) })
		return stream
	case err := <-w.errc:
		t.Fatalf("WatchAgentSession = %v, want a stream", err)
		return nil
	}
}

// refusal blocks until the watch ends and returns why.
func (w *watcher) refusal(t *testing.T) error {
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

// refusalUnserved is refusal for a watch that may be sent nothing: a frame fails
// the test, where refusal would read on for as long as the watch stood.
func (w *watcher) refusalUnserved(t *testing.T) error {
	t.Helper()
	select {
	case err := <-w.errc:
		return err
	case stream := <-w.streamc:
		// A standing stream is ended by the test's own cancel: closing it here
		// would wait for an end the server never sends.
		if stream.Receive() {
			t.Fatalf("the watch was served %v, want it refused", stream.Msg())
		}
		defer testclose.OrFail(t, stream)
		return stream.Err()
	}
}

// TestWatchDeliversTheLinesABulkBatchCommittedBeforeItFailed pins the one
// moment a split bulk batch's leading lines can reach a live watcher. Its
// leading transactions made them durable; the retry will absorb them by
// write_id and publish nothing, so the failed call must publish them itself.
func TestWatchDeliversTheLinesABulkBatchCommittedBeforeItFailed(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p7", 7)}}
	store.writeErr = fmt.Errorf("%w: disk is gone", ErrStorage)
	store.mu.Unlock()

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: bulkClass(),
		Producer:   "shim-claude-sidecar",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}},
	}))

	// Assert.
	if err != nil || res.Msg.GetFailure() == nil {
		t.Fatalf("WriteBatch = %v, %v; want the failure arm", res, err)
	}
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the committed line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p7" {
		t.Fatalf("pointer = %q, want %q", got, "p7")
	}
}

func TestWatchDeliversALineWrittenAfterThePin(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act. The write lands after the subscription, so it can only arrive live.
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p5", 5)}}
	store.mu.Unlock()
	writeOne(t, h)

	// Assert.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want a line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p5" {
		t.Fatalf("pointer = %q, want %q", got, "p5")
	}
}

func TestWatchDeliversARetirementOnTheRetiredArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act. The file plane's re-derivation retires a line the watcher drew.
	retired := line("a1", "p3", 6)
	retired.Retired = true
	store.mu.Lock()
	store.writeResult = WriteResult{Retired: 1, Lines: []LineWritten{retired}}
	store.mu.Unlock()
	writeOne(t, h)

	// Assert.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want a retirement: %v", stream.Err())
	}
	if got := stream.Msg().GetRetired().GetAt().GetValue(); got != "p3" {
		t.Fatalf("retired pointer = %q (frame %v), want %q", got, stream.Msg().GetFrame(), "p3")
	}
}

func TestWatchNeverDeliversALineAtOrBelowThePin(t *testing.T) {
	// Arrange. The page was read at write ordinal 5.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{}, PinSeq: 5}
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act. Ordinal 5 is already in the page; ordinal 6 is not.
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 2, Lines: []LineWritten{line("a1", "p5", 5), line("a1", "p6", 6)}}
	store.mu.Unlock()
	writeOne(t, h)

	// Assert. The first frame delivered is the one above the pin.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want a line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p6" {
		t.Fatalf("first delivered pointer = %q, want %q", got, "p6")
	}
}

func TestWatchNeverDeliversALineOfAnotherBook(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act. One batch carrying another agent's line and then this agent's.
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 2, Lines: []LineWritten{line("other", "px", 1), line("a1", "p2", 2)}}
	store.mu.Unlock()
	writeOne(t, h)

	// Assert.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want a line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p2" {
		t.Fatalf("first delivered pointer = %q, want %q", got, "p2")
	}
}

func TestWatchDeliversALineWrittenBetweenOpenAndWatchExactlyOnce(t *testing.T) {
	// Arrange. The watch is held inside FollowBook — i.e. after it subscribed —
	// while the very line the replay is about to return is also published live.
	// That overlap is what the handoff must collapse.
	store := newFakeStore()
	store.since = []LineWritten{line("a1", "p1", 1)}
	store.sinceRelease = make(chan struct{})
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p1", 1)}}
	store.mu.Unlock()
	writeOne(t, h)
	close(store.sinceRelease)

	// Act. A later, distinct line proves nothing sat between the two.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the replayed line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p1" {
		t.Fatalf("first pointer = %q, want %q", got, "p1")
	}
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p2", 2)}}
	store.mu.Unlock()
	writeOne(t, h)

	// Assert.
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the second line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p2" {
		t.Fatalf("second pointer = %q, want %q (p1 was delivered twice)", got, "p2")
	}
}

func TestWatchStatesAMarkOnlyWhereEveryEarlierWriteWasSent(t *testing.T) {
	// Arrange. The replay runs in first-insert order, so its first line was
	// written after its second: a mark on the first would claim the second.
	store := newFakeStore()
	retired := line("a1", "p2", 6)
	retired.Retired = true
	store.since = []LineWritten{line("a1", "p1", 8), retired}
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := startWatch(h, ctx, token).open(t)
	liveRetired := line("a1", "p1", 10)
	liveRetired.Retired = true

	// Act.
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 2, Lines: []LineWritten{line("a1", "p3", 9), liveRetired}}
	store.mu.Unlock()
	writeOne(t, h)
	var got []string
	for range 4 {
		if !stream.Receive() {
			t.Fatalf("Receive = false after %v: %v", got, stream.Err())
		}
		got = append(got, stream.Msg().GetWrittenThrough().GetValue())
	}

	// Assert. None on the replay's first line, the replay's newest write on its
	// last, and each live frame's own.
	want := []string{"", fakeMark("a1", 8), fakeMark("a1", 9), fakeMark("a1", 10)}
	if !slices.Equal(got, want) {
		t.Fatalf("marks = %q, want %q", got, want)
	}
}

// placed is LINE at a row, for the watches that tell a restated line from a new one.
func placed(line LineWritten, position int64) LineWritten {
	line.Position = position
	return line
}

func TestWatchTellsWhatTheBookHeldAtTheOpenFromWhatWasWrittenAfter(t *testing.T) {
	// Arrange. The open read the page at write 7 and row 3, and its mark was at
	// write 4. The replay carries a line updated, one retired and one newly
	// written before the open, then one written after it.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{}, PinSeq: 7, ReplayFrom: 4, RestatedThrough: 3}
	retired := placed(line("a1", "p2", 6), 2)
	retired.Retired = true
	store.since = []LineWritten{placed(line("a1", "p1", 5), 1), retired, placed(line("a1", "p3", 7), 3), placed(line("a1", "p4", 8), 4)}
	h := newHarness(t, store, 0)
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(openSince("m4")))
	if err != nil || res.Msg.GetSuccess() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want success", res, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stream := startWatch(h, ctx, res.Msg.GetSuccess().GetWatch().GetValue()).open(t)

	// Act. An old line updated while the watch stands is live, wherever it sits.
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{placed(line("a1", "p1", 9), 1)}}
	store.mu.Unlock()
	writeOne(t, h)
	var got []string
	for range 5 {
		if !stream.Receive() {
			t.Fatalf("Receive = false after %v: %v", got, stream.Err())
		}
		switch frame := stream.Msg().GetFrame().(type) {
		case *storev1.WatchAgentSessionResponse_Line:
			got = append(got, "line "+frame.Line.GetAt().GetValue())
		case *storev1.WatchAgentSessionResponse_Retired:
			got = append(got, "retired "+frame.Retired.GetAt().GetValue())
		case *storev1.WatchAgentSessionResponse_Restated:
			got = append(got, "restated "+frame.Restated.GetAt().GetValue())
		}
	}

	// Assert.
	want := []string{"restated p1", "retired p2", "restated p3", "line p4", "line p1"}
	if !slices.Equal(got, want) {
		t.Fatalf("frames = %q, want %q", got, want)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if !slices.Equal(store.sinceFrom, []uint64{4}) {
		t.Fatalf("replayed after %v, want the mark's own write 4", store.sinceFrom)
	}
}

func TestWatchThatReachesBackStatesNoMarkBeforeItsPage(t *testing.T) {
	// Arrange. The page was read at write 7, other books having written since
	// this one's newest: the replay of write 5 comes through all of it.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{}, PinSeq: 7, ReplayFrom: 4, RestatedThrough: 3}
	store.since = []LineWritten{placed(line("a1", "p1", 5), 1)}
	h := newHarness(t, store, 0)
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(openSince("m4")))
	if err != nil || res.Msg.GetSuccess() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want success", res, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act.
	stream := startWatch(h, ctx, res.Msg.GetSuccess().GetWatch().GetValue()).open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the replayed line: %v", stream.Err())
	}

	// Assert.
	if got := stream.Msg().GetWrittenThrough().GetValue(); got != fakeMark("a1", 7) {
		t.Fatalf("written_through = %q, want the page's own %q", got, fakeMark("a1", 7))
	}
}

func TestWatchEndsWhenAFramesMarkCannotBeMinted(t *testing.T) {
	tests := []struct {
		name   string
		replay []LineWritten
		live   bool
	}{
		{name: "on the replay", replay: []LineWritten{line("a1", "p1", 8)}},
		{name: "on a live line", live: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange. The open's own mark is minted; every later one fails.
			store := newFakeStore()
			store.since = test.replay
			store.markErr, store.markErrFrom = fmt.Errorf("%w: read failed", ErrStorage), 1
			h := newHarness(t, store, 0)
			w := startStandingWatch(t, h, context.Background(), openSession(t, h, "a1"), store.sinceEntered)

			// Act.
			if test.live {
				store.mu.Lock()
				store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p9", 9)}}
				store.mu.Unlock()
				writeOne(t, h)
			}
			err := w.refusal(t)

			// Assert.
			if connect.CodeOf(err) != connect.CodeInternal {
				t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeInternal)
			}
		})
	}
}

func TestWatchDropsEveryWriteTheCoalescedReplaySuperseded(t *testing.T) {
	// Arrange. A line written three times between open and watch replays ONCE,
	// at its latest write ordinal, while its three writes also reach the live
	// channel. The two earlier writes are stale, and re-sending them after the
	// replay would draw the line's latest state and then each older one.
	store := newFakeStore()
	store.since = []LineWritten{line("a1", "p1", 3)}
	store.sinceRelease = make(chan struct{})
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)
	for seq := uint64(1); seq <= 3; seq++ {
		store.mu.Lock()
		store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p1", seq)}}
		store.mu.Unlock()
		writeOne(t, h)
	}
	close(store.sinceRelease)

	// Act. A later, distinct line proves nothing sat between the two.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the replayed line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p1" {
		t.Fatalf("first pointer = %q, want %q", got, "p1")
	}
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p2", 4)}}
	store.mu.Unlock()
	writeOne(t, h)

	// Assert.
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the next line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p2" {
		t.Fatalf("second pointer = %q, want %q (a stale write of p1 was re-sent)", got, "p2")
	}
}

func TestWatchServesTheOpenBlocksAfterTheReplayAndBeforeTheLiveLines(t *testing.T) {
	// Arrange. A line written since the page, a block open as the watch joins,
	// and a fragment handed out while the watch is still being answered.
	store := newFakeStore()
	store.since = []LineWritten{line("a1", "p2", 2)}
	open := line("a1", "p1", 1)
	open.Unstored = true
	store.openStarts = []LineWritten{open}
	store.sinceRelease = make(chan struct{})
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startWatch(h, ctx, token)
	<-store.sinceEntered
	fragment := line("a1", "p1-fragment", 1)
	fragment.Unstored = true
	store.handOut(ctx, Delivery{Lines: []LineWritten{fragment}})

	// Act.
	close(store.sinceRelease)

	// Assert.
	stream := w.open(t)
	for i, want := range []string{"p2", "p1", "p1-fragment"} {
		if !stream.Receive() {
			t.Fatalf("Receive %d = false, want %q: %v", i, want, stream.Err())
		}
		if got := stream.Msg().GetLine().GetAt().GetValue(); got != want {
			t.Fatalf("frame %d is at %q, want %q", i, got, want)
		}
	}
}

// TestAFrameThatIsNoWriteStatesTheMarkAlreadyReached: an open block's start said
// again, and a streamed fragment. So an unmarked frame means one thing to a
// reader, that more of the replay follows.
func TestAFrameThatIsNoWriteStatesTheMarkAlreadyReached(t *testing.T) {
	unstored := func(pointer string) LineWritten {
		l := line("a1", pointer, 1)
		l.Unstored = true
		return l
	}
	tests := []struct {
		name   string
		replay []LineWritten
		live   []LineWritten
		want   []string
	}{
		{
			name: "with nothing to replay, the start states the mark the watch opened at",
			want: []string{fakeMark("a1", 7)},
		},
		{
			name:   "after a replay, the start states the replay's newest write, as its last line does",
			replay: []LineWritten{line("a1", "p1", 9), line("a1", "p2", 8)},
			want:   []string{"", fakeMark("a1", 9), fakeMark("a1", 9)},
		},
		{
			name: "a fragment states the last line's own write",
			live: []LineWritten{unstored("p0"), line("a1", "p1", 8), unstored("p0"), unstored("p0"), line("a1", "p2", 9), unstored("p0")},
			want: []string{fakeMark("a1", 7), fakeMark("a1", 7), fakeMark("a1", 8), fakeMark("a1", 8), fakeMark("a1", 8), fakeMark("a1", 9), fakeMark("a1", 9)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.opened = OpenedPage{Page: &storev1.AgentSessionPage{}, PinSeq: 7}
			store.since, store.openStarts = tt.replay, []LineWritten{unstored("p0")}
			h := newHarness(t, store, 0)
			token := openSession(t, h, "a1")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream := startWatch(h, ctx, token).open(t)

			// Act.
			store.handOut(ctx, Delivery{Lines: tt.live, Committed: true})
			var got []string
			for range tt.want {
				if !stream.Receive() {
					t.Fatalf("Receive = false after %q: %v", got, stream.Err())
				}
				got = append(got, stream.Msg().GetWrittenThrough().GetValue())
			}

			// Assert.
			if !slices.Equal(got, tt.want) {
				t.Fatalf("marks = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAnOpenBlocksStartIsALineThoughItsRowIsOld: it says where the block stands
// now, so it is never told as history.
func TestAnOpenBlocksStartIsALineThoughItsRowIsOld(t *testing.T) {
	// Arrange. The book held rows 1 to 3 at the open, the block's among them.
	store := newFakeStore()
	store.opened = OpenedPage{Page: &storev1.AgentSessionPage{}, PinSeq: 7, ReplayFrom: 4, RestatedThrough: 3}
	open := placed(line("a1", "p1", 5), 1)
	open.Unstored = true
	store.openStarts = []LineWritten{open}
	h := newHarness(t, store, 0)
	res, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(openSince("m4")))
	if err != nil || res.Msg.GetSuccess() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want success", res, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act.
	stream := startWatch(h, ctx, res.Msg.GetSuccess().GetWatch().GetValue()).open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the block's start: %v", stream.Err())
	}

	// Assert.
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p1" {
		t.Fatalf("frame = %v, want the block's start as a line", stream.Msg().GetFrame())
	}
}

func TestAWatchThatPanicsAsItJoinsLeavesTheFanOut(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.sincePanics = true
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// Act.
	err := startWatch(h, ctx, token).refusal(t)

	// Assert. The call fails only after the handler has unwound.
	if err == nil {
		t.Fatal("the watch ended without an error")
	}
	if got := h.server.fan.subscribers(); got != 0 {
		t.Fatalf("subscribers = %d, want the watch gone", got)
	}
}

func TestOnlyACommitWakesWhoeverWaitsForOne(t *testing.T) {
	tests := []struct {
		name      string
		committed bool
	}{
		{name: "a committed transaction", committed: true},
		{name: "a batch of fragments alone", committed: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)
			next := h.server.commits.next()

			// Act.
			store.handOut(context.Background(), Delivery{Committed: tt.committed})

			// Assert. The signal fires inside the hand-out, so it has or has not.
			woken := false
			select {
			case <-next:
				woken = true
			default:
			}
			if woken != tt.committed {
				t.Fatalf("woken = %v, want %v", woken, tt.committed)
			}
		})
	}
}

func TestWatchTokenIsSingleUse(t *testing.T) {
	// Arrange. The book holds a line, so a watch the token opened is sent it.
	store := newFakeStore()
	store.since = []LineWritten{line("a1", "p1", 1)}
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act. The same token, a second time.
	err := startWatch(h, ctx, token).refusalUnserved(t)

	// Assert.
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeNotFound)
	}
}

func TestWatchRefusesATokenThisStoreNeverMinted(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	err := startWatch(h, context.Background(), "0123456789abcdef").refusal(t)

	// Assert. There is no failure arm on this rpc by design: the refusal is the
	// transport's CodeNotFound and the caller re-opens.
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeNotFound)
	}
	rec, ok := findRecord(t, h.logs, "store.rpc.watch-agent-session", "warn")
	if !ok || rec.Context["refusal_site"] != SiteUnknownWatchToken {
		t.Fatalf("records = %+v, want a warn record at site %q", records(t, h.logs), SiteUnknownWatchToken)
	}
}

func TestWatchRefusesAPreviousLifesTokenAtInfo(t *testing.T) {
	// Arrange. A token another life of the store minted: the store restarted
	// between a caller's open and its watch.
	h := newHarness(t, newFakeStore(), 0)
	token, err := newTokenRegistry().mint(tokenEntry{agentID: "a1", pinSeq: 1})
	if err != nil {
		t.Fatalf("mint = %v, want nil", err)
	}
	h.logs.Reset()

	// Act.
	err = startWatch(h, context.Background(), token).refusal(t)

	// Assert. The wire answer is the refused-open convention's, unchanged; the
	// record is the store's own restart's aftermath, at INFO.
	if connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeNotFound)
	}
	rec := oneNormalRecord(t, h.logs)
	if rec.Level != "info" || rec.Operation != "store.rpc.watch-agent-session" || rec.Context["refusal_site"] != SiteWatchTokenPreviousLife {
		t.Fatalf("record = %+v, want an info record of store.rpc.watch-agent-session at site %q", rec, SiteWatchTokenPreviousLife)
	}
	if rec.Context["refusal_kind"] != "invalid_request" {
		t.Fatalf("refusal_kind = %v, want invalid_request", rec.Context["refusal_kind"])
	}
	if hash, ok := rec.Context["watch_token_hash"].(string); !ok || hash == "" {
		t.Fatalf("the refusal record carries no watch_token_hash: %v", rec.Context)
	}
}

func TestWatchRefusesATokenWithNoValue(t *testing.T) {
	tests := []struct {
		name  string
		token *storev1.AgentSessionToken
	}{
		{name: "no token message", token: nil},
		{name: "a token message with no value", token: &storev1.AgentSessionToken{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, newFakeStore(), 0)
			h.logs.Reset()

			// Act.
			err := startWatchOf(h, context.Background(), tc.token).refusal(t)

			// Assert.
			if connect.CodeOf(err) != connect.CodeNotFound {
				t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeNotFound)
			}
			rec := oneNormalRecord(t, h.logs)
			if rec.Operation != "store.rpc.watch-agent-session" || rec.Level != "warn" || rec.Context["refusal_site"] != SiteTokenEmpty {
				t.Fatalf("record = %+v, want a warn record of store.rpc.watch-agent-session at site %q", rec, SiteTokenEmpty)
			}
		})
	}
}

func TestWatchOverflowEndsTheStreamAndLogsAWarning(t *testing.T) {
	// Arrange. A one-frame buffer, and the watch held inside FollowBook so it
	// cannot drain while the writer publishes.
	store := newFakeStore()
	store.sinceRelease = make(chan struct{})
	h := newHarness(t, store, 1)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act.
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 3, Lines: []LineWritten{
		line("a1", "p1", 1), line("a1", "p2", 2), line("a1", "p3", 3),
	}}
	store.mu.Unlock()
	writeOne(t, h)
	close(store.sinceRelease)

	// Assert.
	err := w.refusal(t)
	if connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeResourceExhausted)
	}
	rec := onlyRecord(t, h.logs, "store.fanout.overflow", "warn")
	if rec.Context["book_agent_id"] != "a1" {
		t.Errorf("book_agent_id = %v, want the watched book a1", rec.Context["book_agent_id"])
	}
	if rec.Context["watch_token_hash"] != tokenHash(token) {
		t.Errorf("watch_token_hash = %v, want the ended watch's %q", rec.Context["watch_token_hash"], tokenHash(token))
	}
	if rec.Context["rpc"] != storev1connect.ShimStoreWriteBatchProcedure || rec.Context["write_class"] != "interactive" {
		t.Errorf("rpc = %v and write_class = %v, want the write whose lines overflowed it", rec.Context["rpc"], rec.Context["write_class"])
	}
	if !strings.Contains(rec.Message, "dropped=2") {
		t.Errorf("message = %q, want the two of the three lines the one-frame buffer had no room for", rec.Message)
	}
}

func TestABookIsWatchableAgainAfterAnOverflowEndedItsWatch(t *testing.T) {
	// Arrange: a watch of the book ended by an overflow.
	store := newFakeStore()
	store.sinceRelease = make(chan struct{})
	h := newHarness(t, store, 1)
	overrun := startStandingWatch(t, h, context.Background(), openSession(t, h, "a1"), store.sinceEntered)
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 3, Lines: []LineWritten{
		line("a1", "p1", 1), line("a1", "p2", 2), line("a1", "p3", 3),
	}}
	store.mu.Unlock()
	writeOne(t, h)
	close(store.sinceRelease)
	if err := overrun.refusal(t); connect.CodeOf(err) != connect.CodeResourceExhausted {
		t.Fatalf("the first watch ended with %v, want it exhausted", err)
	}
	store.mu.Lock()
	store.opened.PinSeq = 3
	store.sinceEntered, store.sinceRelease = make(chan struct{}), nil
	reentered := store.sinceEntered
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{line("a1", "p4", 4)}}
	store.mu.Unlock()

	// Act: the store's own recovery, a fresh open and its watch.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, openSession(t, h, "a1"), reentered)
	writeOne(t, h)

	// Assert.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want the line written after the re-open: %v", stream.Err())
	}
	if got := stream.Msg().GetLine().GetAt().GetValue(); got != "p4" {
		t.Fatalf("pointer = %q, want p4", got)
	}
}

func TestWatchMapsAReplayFailureToATransportError(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.sinceErr = fmt.Errorf("%w: read failed", ErrStorage)
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")

	// Act.
	err := startWatch(h, context.Background(), token).refusal(t)

	// Assert.
	if connect.CodeOf(err) != connect.CodeInternal {
		t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeInternal)
	}
}

func TestShutdownEndsAStandingWatchCleanly(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	token := openSession(t, h, "a1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, token, store.sinceEntered)

	// Act. 1s: same in-process fake-Store basis as the package's other
	// shutdown bounds.
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer shutdownCancel()
	if err := h.server.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown = %v, want nil", err)
	}

	// Assert. The stream ends without an error: the store concluded nothing, it
	// simply stopped.
	if err := w.refusal(t); err != nil {
		t.Fatalf("stream error = %v, want a clean end", err)
	}
}

// ---- ReadAgentPage ----

func TestReadAgentPageServesAPage(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.page = &storev1.ReadAgentPageSuccess{
		Lines: []*storev1.StoreLineAt{{
			At:   &storev1.StoreItemPointer{Value: "sip1-8"},
			Line: &storev1.StorePageLine{Book: &storev1.StorePageLine_PageAgentId{PageAgentId: agentID("a1")}},
		}},
		Boundary: &storev1.ReadAgentPageSuccess_Floor{Floor: &storev1.ReadAgentPageFloor{}},
		Heads:    []*storev1.StoreTurnHead{{Line: line("a1", "p-prompt", 1).Line, Between: &storev1.StoreTurnHead_StepsBetween{StepsBetween: &storev1.StoreTurnHeadStepsBetween{}}}},
	}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book: agentID("a1"), Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p9"}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}
	success := res.Msg.GetSuccess()
	if !proto.Equal(success, store.page) {
		t.Fatalf("result = %v, want the store's page whole, its turn heads included", res.Msg.GetResult())
	}
	// A CONTINUATION LINE CARRIES ITS OWN POINTER, so a reader never mints a
	// placeholder mark for a page it walked to.
	if got := success.GetLines()[0].GetAt().GetValue(); got != "sip1-8" {
		t.Fatalf("line pointer = %q, want the position the store served", got)
	}
}

func TestReadAgentPageRecordsCarryTheAgentAndBook(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	if _, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book: agentID("agent-1"), Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p9"}},
	})); err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}

	// Assert.
	found := false
	for _, rec := range records(t, h.logs) {
		if rec.Operation != "store.rpc.read-agent-page" {
			continue
		}
		found = true
		if rec.Context["agent_id"] != "agent-1" || rec.Context["book_agent_id"] != "agent-1" {
			t.Fatalf("record = %+v, want request-scoped agent and book", rec)
		}
	}
	if !found {
		t.Fatal("no read-agent-page record found")
	}
}

func TestReadAgentPageRefusesAnUnsetPosition(t *testing.T) {
	// Arrange. This verb has no newest-page arm; that page is the open's answer.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book: agentID("a1"),
	}))

	// Assert.
	if err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
}

func TestReadAgentPageMapsAStalePointerToTheFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.pageErr = fmt.Errorf("%w: p9 is not in this book", ErrStalePointer)
	h := newHarness(t, store, 0)
	h.logs.Reset()

	// Act.
	res, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book: agentID("a1"), Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p9"}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStalePointer() == nil {
		t.Fatalf("result = %v, want the stale_pointer arm", res.Msg.GetResult())
	}
	rec := oneNormalRecord(t, h.logs)
	if rec.Operation != "store.rpc.read-agent-page" || rec.Level != "warn" || rec.Context["refusal_site"] != SiteStalePointer {
		t.Fatalf("record = %+v, want a warn record of store.rpc.read-agent-page at site %q", rec, SiteStalePointer)
	}
}

func TestReadAgentPageWithAnAfterPointerWalksBeforeIt(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book: agentID("a1"), Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p9"}},
	})); err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.pageReadBy != "after" {
		t.Fatalf("page read by %q, want the after read", store.pageReadBy)
	}
}

func TestReadAgentPageWithAThroughBoundReadsTheBookAsItStoodThen(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book:     agentID("a1"),
		Position: &storev1.ReadAgentPageRequest_Through{Through: &conversationv1.ConversationThrough{AtMs: 1234}},
	})); err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.pageReadBy != "through" || store.throughAtMs != 1234 {
		t.Fatalf("page read by %q through %d, want the through read at 1234", store.pageReadBy, store.throughAtMs)
	}
}

func TestReadAgentPageMapsAnUnknownAgentToItsOwnArm(t *testing.T) {
	// Arrange. A through read of a book the store never heard of is refused,
	// never served empty.
	store := newFakeStore()
	store.pageErr = fmt.Errorf("%w: a1 names no book", ErrUnknownAgent)
	h := newHarness(t, store, 0)
	h.logs.Reset()

	// Act.
	res, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book:     agentID("a1"),
		Position: &storev1.ReadAgentPageRequest_Through{Through: &conversationv1.ConversationThrough{AtMs: 1234}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("ReadAgentPage = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetUnknownAgent() == nil {
		t.Fatalf("result = %v, want the unknown_agent arm", res.Msg.GetResult())
	}
	rec := oneNormalRecord(t, h.logs)
	if rec.Operation != "store.rpc.read-agent-page" || rec.Level != "info" || rec.Context["refusal_site"] != SiteUnknownAgent || rec.Context["refusal_kind"] != "unknown_agent" {
		t.Fatalf("record = %+v, want one info record of store.rpc.read-agent-page at site %q and kind %q", rec, SiteUnknownAgent, "unknown_agent")
	}
}

// ---- GetAgentByVendorTask ----

// scopedAgentByVendorTask is a lookup naming a session and a locator.
func scopedAgentByVendorTask() *storev1.GetAgentByVendorTaskRequest {
	return &storev1.GetAgentByVendorTaskRequest{Session: &conversationv1.AgentId{Value: "main-1"}, VendorTaskId: "a1b2"}
}

func TestGetAgentByVendorTaskServesTheFoundAgent(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.byTaskAgent, store.byTaskFound = "toolu_spawn", true
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask()))

	// Assert.
	if err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}
	if got := res.Msg.GetSuccess().GetAgent().GetValue(); got != "toolu_spawn" {
		t.Fatalf("result = %v, want the success arm naming toolu_spawn", res.Msg.GetResult())
	}
}

func TestGetAgentByVendorTaskCarriesTheRecordedCommission(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.byTaskAgent, store.byTaskFound = "toolu_spawn", true
	description := "fix the shim"
	store.commission = &conversationv1.AgentSubagentPrompt{Text: "go", Description: &description}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask()))

	// Assert.
	if err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}
	if got := res.Msg.GetSuccess().GetCommission().GetDescription(); got != description || store.commissionFor != "toolu_spawn" {
		t.Fatalf("commission = %v (read for %q), want the found agent's recorded commission", res.Msg.GetSuccess().GetCommission(), store.commissionFor)
	}
}

func TestGetAgentByVendorTaskLeavesTheCommissionUnsetWhenNoStartIsRecorded(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.byTaskAgent, store.byTaskFound = "toolu_spawn", true
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask()))

	// Assert.
	if err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}
	if success := res.Msg.GetSuccess(); success.GetAgent().GetValue() != "toolu_spawn" || success.Commission != nil {
		t.Fatalf("success = %v, want the agent with the commission unset", success)
	}
}

func TestGetAgentByVendorTaskMapsACommissionReadFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.byTaskAgent, store.byTaskFound = "toolu_spawn", true
	store.commissionErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask()))

	// Assert.
	if err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
}

func TestGetAgentByVendorTaskAnswersNotFoundWhenNoAgentIsPaired(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask()))

	// Assert.
	if err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}
	if res.Msg.GetNotFound() == nil {
		t.Fatalf("result = %v, want the not_found arm", res.Msg.GetResult())
	}
}

func TestGetAgentByVendorTaskScopesTheStoreReadToTheRequestedSessionAndLocator(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask())); err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.byTaskSession != "main-1" || store.byTaskID != "a1b2" {
		t.Fatalf("store read (%q, %q), want (main-1, a1b2)", store.byTaskSession, store.byTaskID)
	}
}

func TestGetAgentByVendorTaskMapsAStorageFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.byTaskErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(scopedAgentByVendorTask()))

	// Assert.
	if err != nil {
		t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
}

func TestGetAgentByVendorTaskRefusesAnIncompleteRequest(t *testing.T) {
	tests := []struct {
		name    string
		request *storev1.GetAgentByVendorTaskRequest
		field   string
	}{
		{name: "session unset", request: &storev1.GetAgentByVendorTaskRequest{VendorTaskId: "a1b2"}, field: "session"},
		{name: "session with an empty value", request: &storev1.GetAgentByVendorTaskRequest{Session: &conversationv1.AgentId{}, VendorTaskId: "a1b2"}, field: "session"},
		{name: "locator empty", request: &storev1.GetAgentByVendorTaskRequest{Session: &conversationv1.AgentId{Value: "main-1"}}, field: "vendor_task_id"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetAgentByVendorTask(context.Background(), connect.NewRequest(test.request))

			// Assert.
			if err != nil {
				t.Fatalf("GetAgentByVendorTask = %v, want nil", err)
			}
			invalid := res.Msg.GetFailure().GetInvalidRequest()
			if invalid == nil || invalid.GetField() != test.field {
				t.Fatalf("result = %v, want invalid_request naming %s", res.Msg.GetResult(), test.field)
			}
			store.mu.Lock()
			asked := store.byTaskAsked
			store.mu.Unlock()
			if asked {
				t.Fatalf("the store was read for a request the server refuses")
			}
		})
	}
}

// ---- GetShellRunClaims ----

// claimsFor is a lookup naming two spools' task ids.
func claimsRequest() *storev1.GetShellRunClaimsRequest {
	return &storev1.GetShellRunClaimsRequest{VendorTaskIds: []string{"b1", "b2"}}
}

func TestGetShellRunClaimsServesEachClaimWithItsOwnerWhenOnRecord(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.claims = []db.ClaimedRun{
		{VendorTaskID: "b1", Run: "toolu_1", Owner: "agent-sub"},
		{VendorTaskID: "b2", Run: "toolu_2"},
	}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetShellRunClaims(context.Background(), connect.NewRequest(claimsRequest()))

	// Assert.
	if err != nil {
		t.Fatalf("GetShellRunClaims = %v, want nil", err)
	}
	claims := res.Msg.GetSuccess().GetClaims()
	if len(claims) != 2 {
		t.Fatalf("claims = %v, want two", claims)
	}
	if claims[0].GetClaim().GetVendorTaskId() != "b1" || claims[0].GetClaim().GetRun().GetValue() != "toolu_1" || claims[0].GetOwner().GetValue() != "agent-sub" {
		t.Fatalf("claims[0] = %v, want b1 -> toolu_1 owned by agent-sub", claims[0])
	}
	if claims[1].Owner != nil {
		t.Fatalf("claims[1].owner = %v, want unset while no owner is on record", claims[1].Owner)
	}
}

func TestGetShellRunClaimsAsksTheStoreForExactlyTheRequestedIDs(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.GetShellRunClaims(context.Background(), connect.NewRequest(claimsRequest())); err != nil {
		t.Fatalf("GetShellRunClaims = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if strings.Join(store.claimsFor, ",") != "b1,b2" {
		t.Fatalf("store read %v, want [b1 b2]", store.claimsFor)
	}
}

func TestGetShellRunClaimsMapsAStorageFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.claimsErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetShellRunClaims(context.Background(), connect.NewRequest(claimsRequest()))

	// Assert.
	if err != nil {
		t.Fatalf("GetShellRunClaims = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
	// internal/db logged this failure already; the server only traces that it
	// answered the failure arm, at the database-failure site.
	if _, ok := findRecord(t, h.logs, "store.rpc.get-shell-run-claims", "error"); ok {
		t.Fatalf("records = %+v, want no second error record for a db failure", records(t, h.logs))
	}
	traced := false
	for _, rec := range records(t, h.logs) {
		if rec.Operation == "store.rpc.get-shell-run-claims" && rec.Context["refusal_site"] == SiteDatabaseFailure {
			traced = true
		}
	}
	if !traced {
		t.Fatalf("records = %+v, want a trace at site %q", records(t, h.logs), SiteDatabaseFailure)
	}
}

func TestGetShellRunClaimsRefusesAnIncompleteRequest(t *testing.T) {
	tests := []struct {
		name    string
		request *storev1.GetShellRunClaimsRequest
		field   string
	}{
		{name: "no ids", request: &storev1.GetShellRunClaimsRequest{}, field: "vendor_task_ids"},
		{name: "an empty id", request: &storev1.GetShellRunClaimsRequest{VendorTaskIds: []string{"b1", ""}}, field: "vendor_task_ids[1]"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetShellRunClaims(context.Background(), connect.NewRequest(test.request))

			// Assert.
			if err != nil {
				t.Fatalf("GetShellRunClaims = %v, want nil", err)
			}
			invalid := res.Msg.GetFailure().GetInvalidRequest()
			if invalid == nil || invalid.GetField() != test.field {
				t.Fatalf("result = %v, want invalid_request naming %s", res.Msg.GetResult(), test.field)
			}
			store.mu.Lock()
			asked := store.claimsAsked
			store.mu.Unlock()
			if asked {
				t.Fatalf("the store was read for a request the server refuses")
			}
		})
	}
}

// ---- GetRunSettlements ----

// settlementsRequest is a lookup naming two runs.
func settlementsRequest() *storev1.GetRunSettlementsRequest {
	return &storev1.GetRunSettlementsRequest{RunIds: []string{"toolu_1", "toolu_2"}}
}

func TestGetRunSettlementsServesEachSettledRunWithItsEndInstant(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.settled = []db.SettledRun{{RunID: "toolu_1", EndedAtMs: 42}}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetRunSettlements(context.Background(), connect.NewRequest(settlementsRequest()))

	// Assert.
	if err != nil {
		t.Fatalf("GetRunSettlements = %v, want nil", err)
	}
	settled := res.Msg.GetSuccess().GetSettled()
	if len(settled) != 1 || settled[0].GetRunId() != "toolu_1" || settled[0].GetEndedAtMs() != 42 {
		t.Fatalf("settled = %v, want toolu_1 ended at 42 and toolu_2 absent", settled)
	}
}

func TestGetRunSettlementsSaysWhatEachEndingRestsOn(t *testing.T) {
	tests := []struct {
		name         string
		ending       db.RunEnding
		wantEvidence bool
		wantLost     bool
	}{
		{name: "on evidence", ending: db.RunEndingOnEvidence, wantEvidence: true},
		{name: "lost", ending: db.RunEndingLost, wantLost: true},
		{name: "a terminal the store could not read states neither", ending: db.RunEndingUnread},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.settled = []db.SettledRun{{RunID: "toolu_1", EndedAtMs: 42, Ending: test.ending}}
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetRunSettlements(context.Background(), connect.NewRequest(settlementsRequest()))

			// Assert.
			if err != nil {
				t.Fatalf("GetRunSettlements = %v, want nil", err)
			}
			settled := res.Msg.GetSuccess().GetSettled()
			if len(settled) != 1 {
				t.Fatalf("settled = %v, want one run", settled)
			}
			if evidence, lost := settled[0].GetOnEvidence() != nil, settled[0].GetLost() != nil; evidence != test.wantEvidence || lost != test.wantLost {
				t.Errorf("ending = %v, want on_evidence %v and lost %v", settled[0].GetEnding(), test.wantEvidence, test.wantLost)
			}
		})
	}
}

func TestGetRunSettlementsServesAnEmptySuccessWhenNothingSettled(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetRunSettlements(context.Background(), connect.NewRequest(settlementsRequest()))

	// Assert.
	if err != nil {
		t.Fatalf("GetRunSettlements = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil || len(res.Msg.GetSuccess().GetSettled()) != 0 {
		t.Fatalf("result = %v, want the success arm with nothing settled", res.Msg.GetResult())
	}
}

func TestGetRunSettlementsAsksTheStoreForExactlyTheRequestedIDs(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.GetRunSettlements(context.Background(), connect.NewRequest(settlementsRequest())); err != nil {
		t.Fatalf("GetRunSettlements = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if strings.Join(store.settledFor, ",") != "toolu_1,toolu_2" {
		t.Fatalf("store read %v, want [toolu_1 toolu_2]", store.settledFor)
	}
}

func TestGetRunSettlementsMapsAStorageFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.settledErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetRunSettlements(context.Background(), connect.NewRequest(settlementsRequest()))

	// Assert.
	if err != nil {
		t.Fatalf("GetRunSettlements = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
	if _, ok := findRecord(t, h.logs, "store.rpc.get-run-settlements", "error"); ok {
		t.Fatalf("records = %+v, want no second error record for a db failure", records(t, h.logs))
	}
	traced := false
	for _, rec := range records(t, h.logs) {
		if rec.Operation == "store.rpc.get-run-settlements" && rec.Context["refusal_site"] == SiteDatabaseFailure {
			traced = true
		}
	}
	if !traced {
		t.Fatalf("records = %+v, want a trace at site %q", records(t, h.logs), SiteDatabaseFailure)
	}
}

func TestGetRunSettlementsRefusesAnIncompleteRequest(t *testing.T) {
	tests := []struct {
		name    string
		request *storev1.GetRunSettlementsRequest
		field   string
	}{
		{name: "no ids", request: &storev1.GetRunSettlementsRequest{}, field: "run_ids"},
		{name: "an empty id", request: &storev1.GetRunSettlementsRequest{RunIds: []string{"toolu_1", ""}}, field: "run_ids[1]"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetRunSettlements(context.Background(), connect.NewRequest(test.request))

			// Assert.
			if err != nil {
				t.Fatalf("GetRunSettlements = %v, want nil", err)
			}
			invalid := res.Msg.GetFailure().GetInvalidRequest()
			if invalid == nil || invalid.GetField() != test.field {
				t.Fatalf("result = %v, want invalid_request naming %s", res.Msg.GetResult(), test.field)
			}
			rec, ok := findRecord(t, h.logs, "store.rpc.get-run-settlements", "warn")
			if !ok || rec.Context["refusal_site"] != SiteRunIDEmpty {
				t.Fatalf("records = %+v, want one warn refusal at site %q", records(t, h.logs), SiteRunIDEmpty)
			}
			store.mu.Lock()
			asked := store.settledAsked
			store.mu.Unlock()
			if asked {
				t.Fatalf("the store was read for a request the server refuses")
			}
		})
	}
}

// ---- GetLiveShellRunsAnnouncedBefore ----

func liveShellsRequest() *storev1.GetLiveShellRunsAnnouncedBeforeRequest {
	return &storev1.GetLiveShellRunsAnnouncedBeforeRequest{AnnouncedBeforeMs: 1000}
}

func TestGetLiveShellRunsAnnouncedBeforeServesEachRunWithItsOwner(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.liveShells = []db.LiveShellRun{{WorkID: "toolu_1", Run: "toolu_1", Owner: "agent-a", AnnouncedAtMs: 500}}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetLiveShellRunsAnnouncedBefore(context.Background(), connect.NewRequest(liveShellsRequest()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveShellRunsAnnouncedBefore = %v, want nil", err)
	}
	runs := res.Msg.GetSuccess().GetRuns()
	if len(runs) != 1 || runs[0].GetDetached().GetWork().GetValue() != "toolu_1" || runs[0].GetDetached().GetOwner().GetValue() != "agent-a" ||
		runs[0].GetRun().GetValue() != "toolu_1" || runs[0].GetAnnouncedAtMs() != 500 {
		t.Fatalf("runs = %v, want toolu_1 owned by agent-a, announced at 500", runs)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.liveShellsBefore != 1000 {
		t.Fatalf("the store was asked for runs before %d, want 1000", store.liveShellsBefore)
	}
}

func TestGetLiveShellRunsAnnouncedBeforeServesAnEmptySuccess(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.client.GetLiveShellRunsAnnouncedBefore(context.Background(), connect.NewRequest(liveShellsRequest()))

	// Assert.
	if err != nil || res.Msg.GetSuccess() == nil || len(res.Msg.GetSuccess().GetRuns()) != 0 {
		t.Fatalf("result = %v, %v; want the success arm with no runs", res.Msg.GetResult(), err)
	}
}

func TestGetLiveShellRunsAnnouncedBeforeMapsAStorageFailure(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.liveShellsErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetLiveShellRunsAnnouncedBefore(context.Background(), connect.NewRequest(liveShellsRequest()))

	// Assert.
	if err != nil || res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, %v; want the storage_failure arm", res.Msg.GetResult(), err)
	}
	traced := false
	for _, rec := range records(t, h.logs) {
		if rec.Operation == "store.rpc.get-live-shell-runs" && rec.Context["refusal_site"] == SiteDatabaseFailure {
			traced = true
		}
	}
	if !traced {
		t.Fatalf("records = %+v, want a trace at site %q", records(t, h.logs), SiteDatabaseFailure)
	}
}

func TestGetLiveShellRunsAnnouncedBeforeRefusesANonPositiveInstant(t *testing.T) {
	for _, before := range []int64{0, -1} {
		t.Run(fmt.Sprint(before), func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetLiveShellRunsAnnouncedBefore(context.Background(),
				connect.NewRequest(&storev1.GetLiveShellRunsAnnouncedBeforeRequest{AnnouncedBeforeMs: before}))

			// Assert.
			if err != nil || res.Msg.GetFailure().GetInvalidRequest().GetField() != "announced_before_ms" {
				t.Fatalf("result = %v, %v; want invalid_request naming announced_before_ms", res.Msg.GetResult(), err)
			}
			rec, ok := findRecord(t, h.logs, "store.rpc.get-live-shell-runs", "warn")
			if !ok || rec.Context["refusal_site"] != SiteAnnouncedBeforeInvalid {
				t.Fatalf("records = %+v, want one warn refusal at site %q", records(t, h.logs), SiteAnnouncedBeforeInvalid)
			}
			store.mu.Lock()
			defer store.mu.Unlock()
			if store.liveShellsAsked {
				t.Fatal("the store was read for a request the server refuses")
			}
		})
	}
}

// ---- GetDetachedWork ----

// detachedWorkOf is a lookup naming one unit.
func peerDeliveryOf(delivery string) *storev1.GetPeerDeliveryRequest {
	return &storev1.GetPeerDeliveryRequest{DeliveryId: &conversationv1.PeerDeliveryId{Value: delivery}}
}

func TestGetPeerDeliveryServesBothEndsTheStoreNames(t *testing.T) {
	tests := []struct {
		name string
		end  func(*storev1.GetPeerDeliverySuccess) *storev1.GetPeerDeliveryEnd
		want string
	}{
		{name: "the sender", end: (*storev1.GetPeerDeliverySuccess).GetSender, want: "session-a"},
		{name: "the recipient", end: (*storev1.GetPeerDeliverySuccess).GetRecipient, want: "session-b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			store.peerSender, store.peerRecipient = "session-a", "session-b"
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetPeerDelivery(context.Background(), connect.NewRequest(peerDeliveryOf("m-1")))

			// Assert.
			if err != nil {
				t.Fatalf("GetPeerDelivery = %v, want nil", err)
			}
			if got := tt.end(res.Msg.GetSuccess()).GetSession().GetValue(); got != tt.want {
				t.Fatalf("session = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestGetPeerDeliveryAnswersAnEndNoSessionHoldsAsNotRecorded(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.peerSender = "session-a"
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetPeerDelivery(context.Background(), connect.NewRequest(peerDeliveryOf("m-1")))

	// Assert.
	if err != nil {
		t.Fatalf("GetPeerDelivery = %v, want nil", err)
	}
	if res.Msg.GetSuccess().GetRecipient().GetNotRecorded() == nil {
		t.Fatalf("recipient = %v, want not_recorded", res.Msg.GetSuccess().GetRecipient())
	}
}

func TestGetPeerDeliveryAsksTheStoreForTheDeliveryVerbatim(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.GetPeerDelivery(context.Background(), connect.NewRequest(peerDeliveryOf("m-1"))); err != nil {
		t.Fatalf("GetPeerDelivery = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.peerFor != "m-1" {
		t.Fatalf("store read %q, want m-1", store.peerFor)
	}
}

func TestGetPeerDeliveryMapsAStorageFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.peerErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetPeerDelivery(context.Background(), connect.NewRequest(peerDeliveryOf("m-1")))

	// Assert.
	if err != nil {
		t.Fatalf("GetPeerDelivery = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
}

func TestGetPeerDeliveryRefusesAnIncompleteRequest(t *testing.T) {
	tests := []struct {
		name    string
		request *storev1.GetPeerDeliveryRequest
	}{
		{name: "delivery unset", request: &storev1.GetPeerDeliveryRequest{}},
		{name: "delivery with an empty value", request: peerDeliveryOf("")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetPeerDelivery(context.Background(), connect.NewRequest(test.request))

			// Assert.
			if err != nil {
				t.Fatalf("GetPeerDelivery = %v, want nil", err)
			}
			invalid := res.Msg.GetFailure().GetInvalidRequest()
			if invalid == nil || invalid.GetField() != "delivery_id" {
				t.Fatalf("result = %v, want invalid_request naming delivery_id", res.Msg.GetResult())
			}
			rec, ok := findRecord(t, h.logs, "store.rpc.get-peer-delivery", "warn")
			if !ok || rec.Context["refusal_site"] != SiteDeliveryEmpty {
				t.Fatalf("records = %+v, want one warn refusal at site %q", records(t, h.logs), SiteDeliveryEmpty)
			}
			store.mu.Lock()
			asked := store.peerAsked
			store.mu.Unlock()
			if asked {
				t.Fatalf("the store was read for a request the server refuses")
			}
		})
	}
}

func detachedWorkOf(unit string) *storev1.GetDetachedWorkRequest {
	return &storev1.GetDetachedWorkRequest{Unit: &conversationv1.AgentActivityId{Value: unit}}
}

func TestGetDetachedWorkServesTheRecordedWork(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.detachedWork = &storev1.GetDetachedWorkSuccess{
		Kind:  &storev1.GetDetachedWorkKind{Kind: &storev1.GetDetachedWorkKind_Bash{Bash: &storev1.GetDetachedWorkKindBash{}}},
		State: &storev1.GetDetachedWorkSuccess_Ended{Ended: &storev1.GetDetachedWorkEnded{EndedAtMs: 42}},
	}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetDetachedWork(context.Background(), connect.NewRequest(detachedWorkOf("toolu_1")))

	// Assert.
	if err != nil {
		t.Fatalf("GetDetachedWork = %v, want nil", err)
	}
	success := res.Msg.GetSuccess()
	if success.GetKind().GetBash() == nil || success.GetEnded().GetEndedAtMs() != 42 {
		t.Fatalf("result = %v, want the success arm with a bash run ended at 42", res.Msg.GetResult())
	}
}

func TestGetDetachedWorkReadsTheStoreForTheAskedUnit(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.GetDetachedWork(context.Background(), connect.NewRequest(detachedWorkOf("toolu_1"))); err != nil {
		t.Fatalf("GetDetachedWork = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.detachedWorkFor != "toolu_1" {
		t.Fatalf("store read %q, want toolu_1", store.detachedWorkFor)
	}
}

func TestGetDetachedWorkAnswersNotFoundWhenNoRowIsLocated(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetDetachedWork(context.Background(), connect.NewRequest(detachedWorkOf("toolu_1")))

	// Assert.
	if err != nil {
		t.Fatalf("GetDetachedWork = %v, want nil", err)
	}
	if res.Msg.GetNotFound() == nil {
		t.Fatalf("result = %v, want the not_found arm", res.Msg.GetResult())
	}
}

func TestGetDetachedWorkMapsAStorageFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.detachedWorkErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetDetachedWork(context.Background(), connect.NewRequest(detachedWorkOf("toolu_1")))

	// Assert.
	if err != nil {
		t.Fatalf("GetDetachedWork = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
}

func TestGetDetachedWorkRefusesAnIncompleteRequest(t *testing.T) {
	tests := []struct {
		name    string
		request *storev1.GetDetachedWorkRequest
	}{
		{name: "unit unset", request: &storev1.GetDetachedWorkRequest{}},
		{name: "unit with an empty value", request: detachedWorkOf("")},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetDetachedWork(context.Background(), connect.NewRequest(test.request))

			// Assert.
			if err != nil {
				t.Fatalf("GetDetachedWork = %v, want nil", err)
			}
			invalid := res.Msg.GetFailure().GetInvalidRequest()
			if invalid == nil || invalid.GetField() != "unit" {
				t.Fatalf("result = %v, want invalid_request naming unit", res.Msg.GetResult())
			}
			rec, ok := findRecord(t, h.logs, "store.rpc.get-detached-work", "warn")
			if !ok || rec.Context["refusal_site"] != SiteUnitEmpty {
				t.Fatalf("records = %+v, want one warn refusal at site %q", records(t, h.logs), SiteUnitEmpty)
			}
			store.mu.Lock()
			asked := store.detachedWorkAsked
			store.mu.Unlock()
			if asked {
				t.Fatalf("the store was read for a request the server refuses")
			}
		})
	}
}

// ---- GetLiveWork ----

func TestGetLiveWorkServesTheOpenObligations(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.live = &storev1.GetLiveWorkSuccess{LiveAgents: []*conversationv1.AgentId{agentID("a1")}}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(scopedLiveWork()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveWork = %v, want nil", err)
	}
	if success := res.Msg.GetSuccess(); success == nil || len(success.GetLiveAgents()) != 1 {
		t.Fatalf("result = %v, want one live agent", res.Msg.GetResult())
	}
}

func TestGetLiveWorkMapsAStorageFailureToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.liveErr = fmt.Errorf("%w: scan failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(scopedLiveWork()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveWork = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
}

func TestGetLiveWorkMapsANilAnswerToTheStorageFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.live = nil
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(scopedLiveWork()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveWork = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
	if _, ok := findRecord(t, h.logs, "store.rpc.get-live-work", "error"); !ok {
		t.Fatalf("records = %+v, want the error record this layer owns", records(t, h.logs))
	}
}

func TestGetLiveWorkScopesTheStoreReadToTheRequestedSession(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(scopedLiveWork())); err != nil {
		t.Fatalf("GetLiveWork = %v, want nil", err)
	}

	// Assert.
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.liveFor != "main-1" {
		t.Fatalf("store read scoped to %q, want main-1", store.liveFor)
	}
}

func TestGetLiveWorkRefusesARequestNamingNoSession(t *testing.T) {
	tests := []struct {
		name    string
		request *storev1.GetLiveWorkRequest
	}{
		{name: "session unset", request: &storev1.GetLiveWorkRequest{}},
		{name: "session with an empty value", request: &storev1.GetLiveWorkRequest{Session: &conversationv1.AgentId{}}},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// Arrange. The store is shared by every session on the host, so an
			// unscoped answer would hand this caller everyone's obligations.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			res, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(test.request))

			// Assert.
			if err != nil {
				t.Fatalf("GetLiveWork = %v, want nil", err)
			}
			invalid := res.Msg.GetFailure().GetInvalidRequest()
			if invalid == nil || invalid.GetField() != "session" {
				t.Fatalf("result = %v, want invalid_request naming session", res.Msg.GetResult())
			}
			store.mu.Lock()
			asked := store.liveAsked
			store.mu.Unlock()
			if asked {
				t.Fatal("the store was queried for a refused request")
			}
			rec, ok := findRecord(t, h.logs, "store.rpc.get-live-work", "warn")
			if !ok {
				t.Fatalf("records = %+v, want one warn refusal record", records(t, h.logs))
			}
			if rec.Context["refusal_site"] != SiteSessionEmpty || rec.Context["refusal_kind"] != "invalid_request" {
				t.Fatalf("refusal context = %v, want site %q kind invalid_request", rec.Context, SiteSessionEmpty)
			}
		})
	}
}

// ---- ListResidueShapes ----

func TestListResidueShapesServesAnEmptyCatalogAsSuccess(t *testing.T) {
	// Arrange. A store that has observed no unstored residue has no shapes.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.client.ListResidueShapes(context.Background(), connect.NewRequest(&storev1.ListResidueShapesRequest{}))

	// Assert.
	if err != nil {
		t.Fatalf("ListResidueShapes = %v, want nil", err)
	}
	if success := res.Msg.GetSuccess(); success == nil || len(success.GetShapes()) != 0 {
		t.Fatalf("result = %v, want an empty success", res.Msg.GetResult())
	}
}

func TestListResidueShapesPassesTheKindFilterThrough(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	kind := "unparsed"

	// Act.
	if _, err := h.client.ListResidueShapes(context.Background(),
		connect.NewRequest(&storev1.ListResidueShapesRequest{Kind: &kind})); err != nil {
		t.Fatalf("ListResidueShapes = %v, want nil", err)
	}

	// Assert.
	if store.shapesKind == nil || *store.shapesKind != kind {
		t.Fatalf("store filtered on %v, want %q", store.shapesKind, kind)
	}
}

func TestListResidueShapesPassesTheExampleOptInThrough(t *testing.T) {
	// Arrange. The example is the one field carrying raw vendor bytes.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	if _, err := h.client.ListResidueShapes(context.Background(),
		connect.NewRequest(&storev1.ListResidueShapesRequest{IncludeExample: true})); err != nil {
		t.Fatalf("ListResidueShapes = %v, want nil", err)
	}

	// Assert.
	if !store.shapesExample {
		t.Fatal("the store was asked to withhold the example, want the opt-in passed through")
	}
}

func TestListResidueShapesRefusesAPresentButEmptyKind(t *testing.T) {
	// Arrange. Absence is spelled by omitting the field, never by "".
	store := newFakeStore()
	h := newHarness(t, store, 0)
	empty := ""

	// Act.
	res, err := h.client.ListResidueShapes(context.Background(),
		connect.NewRequest(&storev1.ListResidueShapesRequest{Kind: &empty}))

	// Assert.
	if err != nil {
		t.Fatalf("ListResidueShapes = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
	if store.shapesRequests != 0 {
		t.Fatal("the store was queried for a refused request")
	}
}

func TestListResidueShapesMapsAStorageFailureToTheFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.shapesErr = fmt.Errorf("%w: select failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.ListResidueShapes(context.Background(), connect.NewRequest(&storev1.ListResidueShapesRequest{}))

	// Assert.
	if err != nil {
		t.Fatalf("ListResidueShapes = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetStorageFailure() == nil {
		t.Fatalf("result = %v, want the storage_failure arm", res.Msg.GetResult())
	}
}

func TestWriteBatchHandsTheShapeObservationsToTheStore(t *testing.T) {
	// Arrange. The catalog rides the write so it commits in its transaction.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	shape := &storev1.ShapeObservation{
		ShapeHash: "h1", Kind: "unparsed", KeyStructure: "{a:string}", SeenMs: 1000,
	}

	// Act.
	if _, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "sidecar",
		Batch:      &storev1.EntryBatch{},
		Shapes:     []*storev1.ShapeObservation{shape},
	})); err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}

	// Assert.
	if len(store.shapesWritten) != 1 || len(store.shapesWritten[0]) != 1 ||
		store.shapesWritten[0][0].GetShapeHash() != "h1" {
		t.Fatalf("shapes handed to the store = %v, want the one observation", store.shapesWritten)
	}
}

func TestWriteBatchRefusesAShapeObservationWithNoHash(t *testing.T) {
	// Arrange. shape_hash is the catalog's primary key.
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "sidecar",
		Batch:      &storev1.EntryBatch{},
		Shapes:     []*storev1.ShapeObservation{{Kind: "unparsed", KeyStructure: "{a:string}", SeenMs: 1000}},
	}))

	// Assert.
	if err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}
	if res.Msg.GetFailure().GetInvalidRequest() == nil {
		t.Fatalf("result = %v, want the invalid_request arm", res.Msg.GetResult())
	}
	if len(store.writes) != 0 {
		t.Fatal("the store was written to for a refused request")
	}
}

// ---- GetSidecarCursors ----

func TestGetSidecarCursorsServesAnEmptySetAsSuccess(t *testing.T) {
	// Arrange. A fresh store has no cursors and every file starts from zero.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{}))

	// Assert.
	if err != nil {
		t.Fatalf("GetSidecarCursors = %v, want nil", err)
	}
	if success := res.Msg.GetSuccess(); success == nil || len(success.GetCursors()) != 0 {
		t.Fatalf("result = %v, want an empty success", res.Msg.GetResult())
	}
}

func TestGetSidecarCursorsScopesToOneFileWhenAsked(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.cursors = []*storev1.CursorState{{FileId: "1:2", Path: "/t.jsonl", Offset: 12}}
	h := newHarness(t, store, 0)
	fileID := "1:2"

	// Act.
	res, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{FileId: &fileID}))

	// Assert.
	if err != nil {
		t.Fatalf("GetSidecarCursors = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want the success arm", res.Msg.GetResult())
	}
	if store.cursorsFor == nil || *store.cursorsFor != fileID {
		t.Fatalf("store scoped to %v, want %q", store.cursorsFor, fileID)
	}
}

func TestGetSidecarCursorsRefusesAPresentButEmptyFileId(t *testing.T) {
	// Arrange. Absence is spelled by omitting the field, never by "".
	store := newFakeStore()
	h := newHarness(t, store, 0)
	empty := ""

	// Act.
	res, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{FileId: &empty}))

	// Assert.
	if err != nil {
		t.Fatalf("GetSidecarCursors = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
	if store.cursorsScope {
		t.Fatal("the store was queried for a refused request")
	}
}

func TestGetSidecarCursorsMapsAStorageFailureToTheFailureArm(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.cursorsErr = fmt.Errorf("%w: select failed", ErrStorage)
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{}))

	// Assert.
	if err != nil {
		t.Fatalf("GetSidecarCursors = %v, want nil", err)
	}
	if res.Msg.GetFailure() == nil {
		t.Fatalf("result = %v, want the failure arm", res.Msg.GetResult())
	}
}

// ---- GetWorkflow ----

func TestGetWorkflowAnswersTheNotImplementedFailure(t *testing.T) {
	tests := []struct {
		name string
		work *conversationv1.DetachedWorkId
	}{
		{name: "a run's handle", work: &conversationv1.DetachedWorkId{Value: "wf1"}},
		{name: "no handle", work: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, newFakeStore(), 0)
			h.logs.Reset()

			// Act.
			res, err := h.client.GetWorkflow(context.Background(), connect.NewRequest(&storev1.GetWorkflowRequest{Work: tc.work}))

			// Assert.
			if err != nil {
				t.Fatalf("GetWorkflow = %v, want nil", err)
			}
			failure := res.Msg.GetFailure()
			if failure.GetNotImplemented() == nil || !strings.Contains(failure.GetDetail(), "not implemented") {
				t.Fatalf("result = %v, want the not_implemented arm saying so", res.Msg.GetResult())
			}
			rec := oneNormalRecord(t, h.logs)
			if rec.Operation != "store.rpc.get-workflow" || rec.Level != "warn" || rec.Context["refusal_site"] != SiteWorkflowNotImplemented {
				t.Fatalf("record = %+v, want one warn record of store.rpc.get-workflow at site %q", rec, SiteWorkflowNotImplemented)
			}
		})
	}
}

// ---- transport ----

func TestServesOverHTTP11(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(scopedLiveWork()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveWork over HTTP/1.1 = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want the success arm", res.Msg.GetResult())
	}
}

func TestServesOverH2CWithPriorKnowledge(t *testing.T) {
	// Arrange. No TLS anywhere: the h2c wrapper is what makes an HTTP/2
	// prior-knowledge client work on the same cleartext socket.
	sink := &syncBuffer{}
	sink.failOnUnexpectedErrors(t)
	srv := New(newFakeStore(), logging.New(sink, io.Discard, true), 0)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()
	client := h2cClient()

	// Act.
	res, err := storev1connect.NewShimStoreClient(client, ts.URL).GetLiveWork(
		context.Background(), connect.NewRequest(scopedLiveWork()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveWork over h2c = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want the success arm", res.Msg.GetResult())
	}
}

func TestServesTheJSONCodec(t *testing.T) {
	// Arrange. A plain POST with a JSON body is the shape a curl probe uses,
	// and it reads the answer's own names: Connect's client would accept them
	// spelled either way.
	store := newFakeStore()
	store.live = &storev1.GetLiveWorkSuccess{LiveAgents: []*conversationv1.AgentId{agentID("sub-json")}}
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.http.Post(h.url+storev1connect.ShimStoreGetLiveWorkProcedure, "application/json", strings.NewReader(`{"session":{"value":"main-1"}}`))
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer testclose.OrFail(t, res.Body)
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	// Assert.
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d body = %s, want 200", res.StatusCode, body)
	}
	var decoded map[string]any
	if err := json.Unmarshal(body, &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	success, _ := decoded["success"].(map[string]any)
	agents, _ := success["liveAgents"].([]any)
	if len(agents) != 1 {
		t.Fatalf("body = %s, want success.liveAgents to hold one agent", body)
	}
	if agent, _ := agents[0].(map[string]any); agent["value"] != "sub-json" {
		t.Fatalf("body = %s, want success.liveAgents[0].value to be sub-json", body)
	}
}

// jsonClient is a client of the harness's server speaking the JSON codec.
func (h *harness) jsonClient() storev1connect.ShimStoreClient {
	return storev1connect.NewShimStoreClient(h.http, h.url, connect.WithProtoJSON())
}

func TestAJSONClientsBatchReachesTheStoreWhole(t *testing.T) {
	// Arrange: the values JSON spells its own way, which a codec that mangled
	// one would lose in silence: a cursor's carry (bytes), residue's raw record
	// (a Struct) and an unparsed record's 64-bit offset.
	raw, err := structpb.NewStruct(map[string]any{"type": "hook", "nested": map[string]any{"n": 1.5, "list": []any{"a", nil, true}}})
	if err != nil {
		t.Fatalf("building the raw record: %v", err)
	}
	unserved := func(writeID string, item *storev1.StoreUnservedItem) *storev1.StoreEntry {
		entry := validEntry(writeID, "u-"+writeID)
		entry.GetAgentUpdate().AgentInfo = &storev1.StoreAgentUpdate_UnservedItem{UnservedItem: item}
		return entry
	}
	batch := &storev1.EntryBatch{
		Entries: []*storev1.StoreEntry{
			validEntry("w-page", "u-page"),
			unserved("w-struct", &storev1.StoreUnservedItem{UnservedItem: &storev1.StoreUnservedItem_VendorSpecific{VendorSpecific: &storev1.StoreVendorSpecific{Kind: "hook", Raw: raw}}}),
			unserved("w-unparsed", &storev1.StoreUnservedItem{UnservedItem: &storev1.StoreUnservedItem_Unparsed{Unparsed: &storev1.StoreUnparsed{Source: "/t/a.jsonl", Offset: 1<<60 + 1, ParseError: "unexpected EOF", Raw: "{\"broken\":"}}}),
		},
		CursorAdvance: &storev1.CursorState{FileId: "12:34", Path: "/t/a.jsonl", Offset: 1<<60 + 3, Carry: []byte{0x00, 0x01, 0xfe, 0xff, '{', '"'}},
	}
	store := newFakeStore()
	h := newHarness(t, store, 0)

	// Act.
	res, err := h.jsonClient().WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(), Producer: "claude-shim:s1", Batch: batch,
	}))

	// Assert.
	if err != nil || res.Msg.GetSuccess() == nil {
		t.Fatalf("WriteBatch over JSON = %v, %v; want the success arm", res, err)
	}
	if len(store.batches) != 1 || !proto.Equal(store.batches[0], batch) {
		t.Fatalf("the store was handed %v, want exactly the client's batch %v", store.batches, batch)
	}
}

func TestAJSONClientReadsBackExactlyWhatTheStoreAnswered(t *testing.T) {
	// Arrange.
	store := newFakeStore()
	store.opened.Page = &storev1.AgentSessionPage{
		Lines:    []*storev1.StoreLineAt{line("a1", "p9", 9).Line},
		Boundary: &storev1.AgentSessionPage_More{More: &storev1.ReadAgentPageMore{LastItem: &storev1.StoreItemPointer{Value: "p9"}}},
	}
	store.page.Lines = []*storev1.StoreLineAt{line("a1", "p8", 8).Line}
	store.cursors = []*storev1.CursorState{{FileId: "12:34", Path: "/t/a.jsonl", Offset: 1<<60 + 3, Carry: []byte{0x00, 0xff, '{'}}}
	client := newHarness(t, store, 0).jsonClient()

	// Act.
	opened, openErr := client.OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("a1")}))
	next, nextErr := client.ReadAgentPage(context.Background(), connect.NewRequest(&storev1.ReadAgentPageRequest{
		Book: agentID("a1"), Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p9"}},
	}))
	cursors, cursorsErr := client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{}))

	// Assert.
	if err := errors.Join(openErr, nextErr, cursorsErr); err != nil {
		t.Fatalf("a read over JSON failed: %v", err)
	}
	if !proto.Equal(opened.Msg.GetSuccess().GetPage(), store.opened.Page) {
		t.Errorf("the opened page = %v, want %v", opened.Msg.GetResult(), store.opened.Page)
	}
	if !proto.Equal(next.Msg.GetSuccess(), store.page) {
		t.Errorf("the continuation = %v, want %v", next.Msg.GetResult(), store.page)
	}
	if got := cursors.Msg.GetSuccess().GetCursors(); len(got) != 1 || !proto.Equal(got[0], store.cursors[0]) {
		t.Errorf("the cursors = %v, want %v", got, store.cursors)
	}
}

func TestAJSONClientsWatchDeliversAPublishedLine(t *testing.T) {
	// Arrange: a server stream, which JSON frames differently from the binary
	// codec.
	store := newFakeStore()
	h := newHarness(t, store, 0)
	h.stream = storev1connect.NewShimStoreClient(h2cClient(), h.url, connect.WithProtoJSON())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	w := startStandingWatch(t, h, ctx, openSession(t, h, "a1"), store.sinceEntered)
	published := line("a1", "p5", 5)
	store.mu.Lock()
	store.writeResult = WriteResult{Written: 1, Lines: []LineWritten{published}}
	store.mu.Unlock()

	// Act.
	writeOne(t, h)

	// Assert.
	stream := w.open(t)
	if !stream.Receive() {
		t.Fatalf("Receive = false, want a line: %v", stream.Err())
	}
	if got := stream.Msg().GetLine(); !proto.Equal(got, published.Line) {
		t.Fatalf("line = %v, want %v", got, published.Line)
	}
}

func TestAJSONClientIsRefusedOnTheTypedArmWithItsField(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)

	// Act.
	res, err := h.jsonClient().OpenAgentSession(context.Background(), connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("")}))

	// Assert.
	if err != nil {
		t.Fatalf("OpenAgentSession over JSON = %v, want nil", err)
	}
	if got := res.Msg.GetFailure().GetInvalidRequest().GetField(); got != "agent" {
		t.Fatalf("result = %v, want invalid_request naming the field agent", res.Msg.GetResult())
	}
}

func TestServesOverAUnixSocket(t *testing.T) {
	// Arrange. macOS caps sun_path at ~104 bytes, so the path is short by
	// construction rather than under t.TempDir().
	sink := &syncBuffer{}
	sink.failOnUnexpectedErrors(t)
	log := logging.New(sink, io.Discard, true)
	path := shortSocketPath(t)
	ln, err := Listen(path, log)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	srv := New(newFakeStore(), log, 0)
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() {
		// 1s: an in-process httptest.Server over a fake Store shuts down in
		// single-digit milliseconds even under -race; see flush_test.go's
		// openBound for the same package-level basis.
		ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
		defer cancel()
		if err := srv.Shutdown(ctx); err != nil {
			t.Errorf("shutdown: %v", err)
		}
	})
	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		},
	}}

	// Act.
	res, err := storev1connect.NewShimStoreClient(client, "http://store").GetLiveWork(
		context.Background(), connect.NewRequest(scopedLiveWork()))

	// Assert.
	if err != nil {
		t.Fatalf("GetLiveWork over the unix socket = %v, want nil", err)
	}
	if res.Msg.GetSuccess() == nil {
		t.Fatalf("result = %v, want the success arm", res.Msg.GetResult())
	}
}

func TestRequestIdHeaderIsCarriedIntoTheLog(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)
	req := connect.NewRequest(&storev1.GetWorkflowRequest{Work: &conversationv1.DetachedWorkId{Value: "wf1"}})
	req.Header().Set(RequestIDHeader, "req-42")

	// Act.
	if _, err := h.client.GetWorkflow(context.Background(), req); err != nil {
		t.Fatalf("GetWorkflow = %v, want nil", err)
	}

	// Assert.
	rec, ok := findRecord(t, h.logs, "store.rpc.get-workflow", "warn")
	if !ok || rec.RequestID != "req-42" {
		t.Fatalf("record = %+v, want request_id %q", rec, "req-42")
	}
}

func TestAnAcceptedCallsRequestIdReachesTheStore(t *testing.T) {
	// Arrange: the storage layer's own records name the call through it.
	const requestID = "req-43"
	tests := []struct {
		name string
		call func(h *harness) error
	}{
		{name: "WriteBatch", call: func(h *harness) error {
			req := connect.NewRequest(&storev1.WriteBatchRequest{WriteClass: interactiveClass(), Producer: "claude-shim:s1",
				Batch: &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w1", "u1")}}})
			req.Header().Set(RequestIDHeader, requestID)
			_, err := h.client.WriteBatch(context.Background(), req)
			return err
		}},
		{name: "OpenAgentSession", call: func(h *harness) error {
			req := connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("a1")})
			req.Header().Set(RequestIDHeader, requestID)
			_, err := h.client.OpenAgentSession(context.Background(), req)
			return err
		}},
		{name: "ReadAgentPage", call: func(h *harness) error {
			req := connect.NewRequest(&storev1.ReadAgentPageRequest{Book: agentID("a1"),
				Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p9"}}})
			req.Header().Set(RequestIDHeader, requestID)
			_, err := h.client.ReadAgentPage(context.Background(), req)
			return err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)

			// Act.
			err := tc.call(h)

			// Assert.
			if err != nil {
				t.Fatalf("%s = %v, want nil", tc.name, err)
			}
			if len(store.requestIDs) != 1 || store.requestIDs[0] != requestID {
				t.Fatalf("the store was reached under request ids %q, want exactly %q", store.requestIDs, requestID)
			}
		})
	}
}

func TestNewPanicsWithoutAStore(t *testing.T) {
	// Arrange.
	defer func() {
		// Assert.
		if recover() == nil {
			t.Fatal("New with a nil store returned, want a panic")
		}
	}()

	// Act.
	New(nil, logging.New(&syncBuffer{}, io.Discard, false), 0)
}

func TestARefusalRecordNamesBothTheSiteAndTheWireArm(t *testing.T) {
	// Arrange. THE SITE IS NOT THE ARM: several sites map to one arm, so a
	// reader triaging refusals needs the site to find the check that said no
	// and the kind to know whether the caller could ever have retried.
	tests := []struct {
		name      string
		operation string
		call      func(*harness)
		wantSite  string
		wantKind  string
	}{
		{
			name:      "an empty batch is invalid_request",
			operation: "store.rpc.write-batch",
			wantSite:  SiteBatchEmpty,
			wantKind:  "invalid_request",
			call: func(h *harness) {
				h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{ //nolint:errcheck // the refusal is the subject
					WriteClass: interactiveClass(),
					Producer:   "claude-shim:s1",
					Batch:      &storev1.EntryBatch{},
				}))
			},
		},
		{
			name:      "workflow is not_implemented",
			operation: "store.rpc.get-workflow",
			wantSite:  SiteWorkflowNotImplemented,
			wantKind:  "not_implemented",
			call: func(h *harness) {
				h.client.GetWorkflow(context.Background(), connect.NewRequest(&storev1.GetWorkflowRequest{ //nolint:errcheck // the refusal is the subject
					Work: &conversationv1.DetachedWorkId{Value: "work-1"},
				}))
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			h := newHarness(t, newFakeStore(), 0)

			// Act.
			tc.call(h)

			// Assert.
			rec, ok := findRecord(t, h.logs, tc.operation, "warn")
			if !ok {
				t.Fatalf("records = %+v, want a warn record at %q", records(t, h.logs), tc.operation)
			}
			if rec.Context["refusal_site"] != tc.wantSite {
				t.Errorf("refusal_site = %v, want %q", rec.Context["refusal_site"], tc.wantSite)
			}
			if rec.Context["refusal_kind"] != tc.wantKind {
				t.Errorf("refusal_kind = %v, want %q", rec.Context["refusal_kind"], tc.wantKind)
			}
		})
	}
}

func interactiveClass() *storev1.WriteClass {
	return &storev1.WriteClass{WriteClass: &storev1.WriteClass_Interactive{Interactive: &storev1.WriteClassInteractive{}}}
}

func bulkClass() *storev1.WriteClass {
	return &storev1.WriteClass{WriteClass: &storev1.WriteClass_Bulk{Bulk: &storev1.WriteClassBulk{}}}
}

func TestARefusedWriteLeavesOneWarnRecordNamingItsCall(t *testing.T) {
	// Arrange: an entry with no upsert_key is refused by the server itself.
	h := newHarness(t, newFakeStore(), 0)
	h.logs.Reset()

	// Act.
	if _, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
		WriteClass: interactiveClass(),
		Producer:   "claude-shim:s1",
		Batch:      &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w-1", "")}},
	})); err != nil {
		t.Fatalf("WriteBatch = %v, want nil", err)
	}

	// Assert.
	rec := oneNormalRecord(t, h.logs)
	if rec.Level != "warn" {
		t.Fatalf("the refusal record is level %q, want warn", rec.Level)
	}
	for _, key := range []string{"rpc", "refusal_site", "producer"} {
		if _, ok := rec.Context[key]; !ok {
			t.Fatalf("the refusal record carries no %q: %v", key, rec.Context)
		}
	}
}

func TestAStorageLayersRefusalKeepsItsSiteAndFieldAndLeavesOneRecord(t *testing.T) {
	// Arrange. The refusals are the real storage layer's, because only it
	// builds one that names its site and its field.
	filePlane := func(entry *storev1.StoreEntry) *storev1.StoreEntry {
		version := uint32(1)
		entry.Plane = &storev1.Plane{Plane: &storev1.Plane_File{File: &storev1.PlaneFile{}}}
		entry.ConversionVersion = &version
		return entry
	}
	bash := func(writeID, key string, frame *conversationv1.AgentBash) *storev1.StoreEntry {
		entry := validEntry(writeID, key)
		entry.GetAgentUpdate().AgentInfo = &storev1.StoreAgentUpdate_Bash{Bash: &storev1.StoreAgentBash{
			Run: &conversationv1.AgentActivityId{Value: "r"}, Frame: frame,
		}}
		return entry
	}
	ended := bash("w-ended", "bash:r:terminal", &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{}}})
	lost := filePlane(bash("w-lost", "bash:r:terminal", &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Success{Success: &conversationv1.AgentBashSuccess{
		Outcome: &conversationv1.AgentBashSuccess_Interrupted{Interrupted: &conversationv1.AgentBashInterrupted{
			Cause: &conversationv1.AgentBashInterrupted_Lost{Lost: &conversationv1.DetachedLost{
				How: &conversationv1.DetachedLost_WentSilent{WentSilent: &conversationv1.DetachedLostWentSilent{}},
			}},
		}},
	}}}))
	tail := filePlane(bash("w-tail", "bash:r:tail", &conversationv1.AgentBash{Result: &conversationv1.AgentBash_Tail{Tail: &conversationv1.AgentBashTail{
		Text: strings.Repeat("y", int(conversationv1.AgentBashTailCap_AGENT_BASH_TAIL_CAP_BYTES)+1),
	}}}))
	keepalive := validEntry("w-keepalive", "u-keepalive")
	retired := &storev1.StoreUnservedItem{}
	retired.ProtoReflect().SetUnknown(protowire.AppendBytes(protowire.AppendTag(nil, 1, protowire.BytesType), nil))
	keepalive.GetAgentUpdate().AgentInfo = &storev1.StoreAgentUpdate_UnservedItem{UnservedItem: retired}

	tests := []struct {
		name      string
		seed      *storev1.StoreEntry
		entry     *storev1.StoreEntry
		wantSite  string
		wantField string
		wantLevel string
	}{
		{name: "a tail over the cap", entry: tail, wantSite: db.SiteBashTailOverCap, wantField: "entries[0].agent_update.bash.frame.tail.text", wantLevel: "warn"},
		{name: "a retired keep-alive", entry: keepalive, wantSite: db.SiteKeepaliveRetired, wantField: "entries[0].agent_update.unserved_item.keepalive", wantLevel: "warn"},
		{name: "a lost terminal over an ended run", seed: ended, entry: lost, wantSite: db.SiteLostOverSettled, wantField: "entries[0]", wantLevel: "error"},
	}
	t.Setenv(db.EnvTestUnsyncedWrites, "1")
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			dbLogs := &syncBuffer{}
			dbLogs.failOnUnexpectedErrors(t)
			store, err := db.Open(filepath.Join(t.TempDir(), "store.db"), logging.New(dbLogs, io.Discard, true))
			if err != nil {
				t.Fatalf("db.Open: %v", err)
			}
			t.Cleanup(func() { testclose.OrFail(t, store) })
			if tc.seed != nil {
				if _, err := store.WriteBatch(context.Background(), "claude-shim:s1", WriteInteractive, &storev1.EntryBatch{Entries: []*storev1.StoreEntry{tc.seed}}, nil); err != nil {
					t.Fatalf("seeding: %v", err)
				}
			}
			dbLogs.Reset()
			h := newHarness(t, store, 0)
			h.logs.Reset()

			// Act.
			res, err := h.client.WriteBatch(context.Background(), connect.NewRequest(&storev1.WriteBatchRequest{
				WriteClass: interactiveClass(), Producer: "claude-shim:s1", Batch: &storev1.EntryBatch{Entries: []*storev1.StoreEntry{tc.entry}},
			}))

			// Assert.
			if err != nil {
				t.Fatalf("WriteBatch = %v, want nil", err)
			}
			if got := res.Msg.GetFailure().GetInvalidRequest().GetField(); got != tc.wantField {
				t.Fatalf("result = %v, want invalid_request naming %q", res.Msg.GetResult(), tc.wantField)
			}
			rec := oneNormalRecord(t, h.logs)
			if rec.Level != tc.wantLevel || rec.Context["refusal_site"] != tc.wantSite || rec.Context["refusal_kind"] != "invalid_request" {
				t.Fatalf("record = %+v, want one %s record at site %q and kind invalid_request", rec, tc.wantLevel, tc.wantSite)
			}
			for _, rec := range records(t, dbLogs) {
				if rec.Level != "debug" {
					t.Fatalf("the storage layer recorded the refusal too, at %s: %+v", rec.Level, rec)
				}
			}
		})
	}
}

func TestARefusedCallsRequestIdReachesItsOneRecord(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)
	h.logs.Reset()
	const requestID = "req-unit-refused-01"
	req := connect.NewRequest(&storev1.OpenAgentSessionRequest{Agent: agentID("")})
	req.Header().Set("X-Zettel-Request-Id", requestID)

	// Act.
	resp, err := h.client.OpenAgentSession(context.Background(), req)

	// Assert.
	if err != nil || resp.Msg.GetFailure() == nil {
		t.Fatalf("OpenAgentSession = %v, %v; want the refusal", resp, err)
	}
	if rec := oneNormalRecord(t, h.logs); rec.RequestID != requestID {
		t.Fatalf("the refusal record's request_id = %q, want %q", rec.RequestID, requestID)
	}
}

func TestAnUnusableWatchTokenIsRefusedInOneRecordCarryingItsHash(t *testing.T) {
	tests := []struct {
		name  string
		token func(t *testing.T, h *harness, store *fakeStore) string
	}{
		{name: "a token this store never minted", token: func(*testing.T, *harness, *fakeStore) string {
			return "0123456789abcdef0123456789abcdef"
		}},
		{name: "a token already consumed", token: func(t *testing.T, h *harness, store *fakeStore) string {
			token := openSession(t, h, "a1")
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			startStandingWatch(t, h, ctx, token, store.sinceEntered)
			return token
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)
			token := tc.token(t, h, store)
			h.logs.Reset()

			// Act.
			err := startWatch(h, context.Background(), token).refusal(t)

			// Assert.
			if connect.CodeOf(err) != connect.CodeNotFound {
				t.Fatalf("code = %v (err %v), want %v", connect.CodeOf(err), err, connect.CodeNotFound)
			}
			rec := oneNormalRecord(t, h.logs)
			if rec.Context["refusal_site"] != SiteUnknownWatchToken || rec.Context["refusal_kind"] != "invalid_request" {
				t.Fatalf("refusal context = %v, want site %q kind invalid_request", rec.Context, SiteUnknownWatchToken)
			}
			if hash, ok := rec.Context["watch_token_hash"].(string); !ok || hash == "" {
				t.Fatalf("the refusal record carries no watch_token_hash: %v", rec.Context)
			}
		})
	}
}

// storeTouched reports whether any read or write reached the fake store.
func storeTouched(f *fakeStore) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.writes) != 0 || len(f.committedAsked) != 0 || len(f.openedWith) != 0 || f.pageReadBy != "" || f.cursorsScope || f.liveAsked
}

func TestAServerOriginRefusalNeverReachesTheStore(t *testing.T) {
	writeReq := func(req *storev1.WriteBatchRequest) func(h *harness) (string, bool, error) {
		return func(h *harness) (string, bool, error) {
			resp, err := h.client.WriteBatch(context.Background(), connect.NewRequest(req))
			if err != nil {
				return "", false, err
			}
			return resp.Msg.GetFailure().GetInvalidRequest().GetField(), resp.Msg.GetFailure() != nil, nil
		}
	}
	entries := func(e *storev1.StoreEntry) *storev1.WriteBatchRequest {
		return &storev1.WriteBatchRequest{WriteClass: interactiveClass(), Producer: "claude-shim:s1",
			Batch: &storev1.EntryBatch{Entries: []*storev1.StoreEntry{e}}}
	}
	withPlane := func(plane *storev1.Plane) *storev1.StoreEntry {
		e := validEntry("w-1", "u-1")
		e.Plane = plane
		return e
	}
	openReq := func(req *storev1.OpenAgentSessionRequest) func(h *harness) (string, bool, error) {
		return func(h *harness) (string, bool, error) {
			resp, err := h.client.OpenAgentSession(context.Background(), connect.NewRequest(req))
			if err != nil {
				return "", false, err
			}
			return resp.Msg.GetFailure().GetInvalidRequest().GetField(), resp.Msg.GetFailure() != nil, nil
		}
	}
	readReq := func(req *storev1.ReadAgentPageRequest) func(h *harness) (string, bool, error) {
		return func(h *harness) (string, bool, error) {
			resp, err := h.client.ReadAgentPage(context.Background(), connect.NewRequest(req))
			if err != nil {
				return "", false, err
			}
			return resp.Msg.GetFailure().GetInvalidRequest().GetField(), resp.Msg.GetFailure() != nil, nil
		}
	}
	after := &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{Value: "p"}}
	empty := ""
	tests := []struct {
		name      string
		wantField string
		call      func(h *harness) (string, bool, error)
	}{
		{name: "WriteBatch: missing write_id", wantField: "entries[0].write_id", call: writeReq(entries(validEntry("", "u-1")))},
		{name: "WriteBatch: missing upsert_key", wantField: "entries[0].upsert_key", call: writeReq(entries(validEntry("w-1", "")))},
		{name: "WriteBatch: missing plane arm", wantField: "entries[0].plane", call: writeReq(entries(withPlane(&storev1.Plane{})))},
		{name: "WriteBatch: missing plane message", wantField: "entries[0].plane", call: writeReq(entries(withPlane(nil)))},
		{name: "WriteBatch: missing entry arm", wantField: "entries[0].entry", call: writeReq(entries(&storev1.StoreEntry{Plane: validEntry("w", "u").Plane, WriteId: "w-1", UpsertKey: "u-1"}))},
		{name: "WriteBatch: empty producer", wantField: "producer", call: writeReq(&storev1.WriteBatchRequest{WriteClass: interactiveClass(),
			Batch: &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w-1", "u-1")}}})},
		{name: "WriteBatch: no write class", wantField: "write_class", call: writeReq(&storev1.WriteBatchRequest{Producer: "claude-shim:s1",
			Batch: &storev1.EntryBatch{Entries: []*storev1.StoreEntry{validEntry("w-1", "u-1")}}})},
		{name: "WriteBatch: missing batch", wantField: "batch", call: writeReq(&storev1.WriteBatchRequest{WriteClass: interactiveClass(), Producer: "claude-shim:s1"})},
		{name: "WriteBatch: empty batch", wantField: "batch", call: writeReq(&storev1.WriteBatchRequest{WriteClass: interactiveClass(), Producer: "claude-shim:s1", Batch: &storev1.EntryBatch{}})},
		{name: "WriteBatch: cursor advance naming no file", wantField: "cursor_advance.file_id", call: writeReq(&storev1.WriteBatchRequest{WriteClass: interactiveClass(), Producer: "claude-sidecar",
			Batch: &storev1.EntryBatch{CursorAdvance: &storev1.CursorState{Path: "/t/a.jsonl", Offset: 4096}}})},
		{name: "OpenAgentSession: missing agent", wantField: "agent", call: openReq(&storev1.OpenAgentSessionRequest{})},
		{name: "OpenAgentSession: empty agent value", wantField: "agent", call: openReq(&storev1.OpenAgentSessionRequest{Agent: agentID("")})},
		{name: "OpenAgentSession: empty known_through", wantField: "known_through", call: openReq(&storev1.OpenAgentSessionRequest{Agent: agentID("main"),
			Opening: &storev1.OpenAgentSessionRequest_KnownThrough{KnownThrough: &storev1.StoreItemPointer{}}})},
		{name: "ReadAgentPage: missing book", wantField: "book", call: readReq(&storev1.ReadAgentPageRequest{Position: after})},
		{name: "ReadAgentPage: empty book value", wantField: "book", call: readReq(&storev1.ReadAgentPageRequest{Book: agentID(""), Position: after})},
		{name: "ReadAgentPage: unset position", wantField: "position", call: readReq(&storev1.ReadAgentPageRequest{Book: agentID("main")})},
		{name: "ReadAgentPage: non-positive through", wantField: "through.at_ms", call: readReq(&storev1.ReadAgentPageRequest{Book: agentID("main"),
			Position: &storev1.ReadAgentPageRequest_Through{Through: &conversationv1.ConversationThrough{AtMs: 0}}})},
		{name: "ReadAgentPage: empty after pointer", wantField: "after", call: readReq(&storev1.ReadAgentPageRequest{Book: agentID("main"),
			Position: &storev1.ReadAgentPageRequest_After{After: &storev1.StoreItemPointer{}}})},
		{name: "GetSidecarCursors: empty file_id", wantField: "file_id", call: func(h *harness) (string, bool, error) {
			resp, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{FileId: &empty}))
			if err != nil {
				return "", false, err
			}
			return resp.Msg.GetFailure().GetInvalidRequest().GetField(), resp.Msg.GetFailure() != nil, nil
		}},
		{name: "GetLiveWork: no session", wantField: "session", call: func(h *harness) (string, bool, error) {
			resp, err := h.client.GetLiveWork(context.Background(), connect.NewRequest(&storev1.GetLiveWorkRequest{}))
			if err != nil {
				return "", false, err
			}
			return resp.Msg.GetFailure().GetInvalidRequest().GetField(), resp.Msg.GetFailure() != nil, nil
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			store := newFakeStore()
			h := newHarness(t, store, 0)
			h.logs.Reset()

			// Act.
			field, failed, err := tc.call(h)

			// Assert.
			if err != nil || !failed {
				t.Fatalf("answer = (failed=%v, %v), want a typed failure", failed, err)
			}
			if field != tc.wantField {
				t.Fatalf("invalid_request.field = %q, want %q", field, tc.wantField)
			}
			if storeTouched(store) {
				t.Fatal("a request refused by the server reached the store")
			}
			if rec := oneNormalRecord(t, h.logs); rec.Context["refusal_site"] == nil {
				t.Fatalf("the refusal record names no site: %+v", rec)
			}
		})
	}
}

func TestAnUnknownProcedureIsUnimplementedRatherThanAHang(t *testing.T) {
	// Arrange.
	h := newHarness(t, newFakeStore(), 0)
	wrong := connect.NewClient[storev1.GetLiveWorkRequest, storev1.GetLiveWorkResponse](
		h.http, h.url+"/store.v1.ShimStore/NoSuchProcedure")

	// Act.
	_, err := wrong.CallUnary(context.Background(), connect.NewRequest(&storev1.GetLiveWorkRequest{Session: agentID("main")}))

	// Assert.
	if code := connect.CodeOf(err); code != connect.CodeUnimplemented {
		t.Fatalf("code = %v (err %v), want %v", code, err, connect.CodeUnimplemented)
	}
}

func TestASendThatFailsIsAWarningUnlessTheWatcherLeft(t *testing.T) {
	cases := []struct {
		name      string
		cancelled bool
		wantErr   bool
		wantWarn  bool
	}{
		{name: "the watcher's context ended: the caller went away", cancelled: true},
		{name: "the watcher is still there: a failed delivery", wantErr: true, wantWarn: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			sink := &syncBuffer{}
			sink.failOnUnexpectedErrors(t)
			log := logging.New(sink, io.Discard, true)
			srv := New(newFakeStore(), log, 0)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancelled {
				cancel()
			}
			deliver := func(*storev1.WatchAgentSessionResponse) error {
				return connect.NewError(connect.CodeCanceled, fmt.Errorf("write: broken pipe"))
			}
			line := LineWritten{AgentID: "a1", WriteSeq: 7, Line: &storev1.StoreLineAt{}}

			// Act
			err := srv.send(ctx, log, deliver, line, false, nil)

			// Assert
			if (err != nil) != tc.wantErr {
				t.Fatalf("send = %v, want an error %v", err, tc.wantErr)
			}
			if _, warned := findRecord(t, sink, "store.rpc.watch-agent-session", "warn"); warned != tc.wantWarn {
				t.Fatalf("warn record = %v, want %v: %s", warned, tc.wantWarn, sink.String())
			}
		})
	}
}
