package server

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	conversationv1 "zettel/proto/conversation/v1"
	storev1 "zettel/proto/store/v1"
	"zettel/proto/store/v1/storev1connect"
	storereadv1 "zettel/proto/storeread/v1"
	"zettel/shim-store/internal/db"
	"zettel/shim-store/internal/metricstest"
)

// tick is how far tickingClock moves at each reading.
const tick = 30 * time.Millisecond

// tickingClock is a clock that moves by one tick at every reading, so a request
// timed by exactly two readings took exactly one tick, and any further reading
// shows.
func tickingClock() func() time.Time {
	now := time.Unix(0, 0)
	return func() time.Time {
		now = now.Add(tick)
		return now
	}
}

// oneRequest is the one series a single request of rpc leaves, timed at a tick.
func oneRequest(rpc, outcome string) map[string]metricstest.Sample {
	return map[string]metricstest.Sample{
		fmt.Sprintf("%s{outcome=%q,rpc=%q}", rpcSecondsName, outcome, rpc): {Count: 1, Sum: tick.Seconds()},
	}
}

func endedContext() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

var services = map[string]protoreflect.ServiceDescriptor{
	"store.v1":     storev1.File_store_v1_service_proto.Services().ByName("ShimStore"),
	"storeread.v1": storereadv1.File_storeread_v1_service_proto.Services().ByName("StoreRead"),
}

// ---- the closed set of outcomes ----

func TestAMethodsOutcomesAreTheRefusalsItCanAnswer(t *testing.T) {
	always := []string{"ok", "canceled", "unavailable", "send_failed"}
	tests := []struct {
		face, method string
		want         []string
	}{
		{face: "store.v1", method: "GetWorkflow", want: append(slices.Clone(always), "not_implemented", "invalid_request", "unknown_run")},
		{face: "storeread.v1", method: "ReadHistoryPage", want: append(slices.Clone(always), "invalid_request", "storage_failure", "unknown_agent", "stale_pointer")},
		{face: "store.v1", method: "WatchBashRun", want: append(slices.Clone(always), "invalid_request", "stale_pointer", "stale_write_mark", "storage_failure", "not_implemented", "unknown_agent", "not_found")},
	}
	for _, tt := range tests {
		t.Run(tt.method, func(t *testing.T) {
			// Act
			got := rpcOutcomes(services[tt.face].Methods().ByName(protoreflect.Name(tt.method)))

			// Assert
			slices.Sort(got)
			slices.Sort(tt.want)
			if !slices.Equal(got, tt.want) {
				t.Fatalf("outcomes = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestUnaryOutcome(t *testing.T) {
	refused := func(kind *storev1.WriteBatchFailure) connect.AnyResponse {
		return connect.NewResponse(&storev1.WriteBatchResponse{Result: &storev1.WriteBatchResponse_Failure{Failure: kind}})
	}
	storage := &storev1.WriteBatchFailure{Kind: &storev1.WriteBatchFailure_StorageFailure{StorageFailure: &storev1.WriteBatchStorageFailure{}}}
	tests := []struct {
		name  string
		timer requestTimer
		ctx   context.Context
		resp  connect.AnyResponse
		err   error
		want  string
	}{
		{name: "a success", ctx: context.Background(), resp: connect.NewResponse(&storev1.WriteBatchResponse{Result: &storev1.WriteBatchResponse_Success{Success: &storev1.WriteBatchSuccess{}}}), want: "ok"},
		{name: "a refusal is its arm", ctx: context.Background(), resp: refused(&storev1.WriteBatchFailure{Kind: &storev1.WriteBatchFailure_InvalidRequest{InvalidRequest: &storev1.WriteBatchInvalidRequest{}}}), want: "invalid_request"},
		{name: "a storage failure", ctx: context.Background(), resp: refused(storage), want: "storage_failure"},
		{name: "a statement its caller's going away cut short", timer: requestTimer{abandoned: true}, ctx: endedContext(), resp: refused(storage), want: "canceled"},
		{name: "a storage failure as the caller left stays a failure", ctx: endedContext(), resp: refused(storage), want: "storage_failure"},
		{name: "an answer beats a caller that left after it", ctx: endedContext(), resp: connect.NewResponse(&storev1.WriteBatchResponse{Result: &storev1.WriteBatchResponse_Success{Success: &storev1.WriteBatchSuccess{}}}), want: "ok"},
		{name: "a wait the shutdown ended", ctx: context.Background(), err: connect.NewError(connect.CodeUnavailable, errStoreStopping), want: "unavailable"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.timer.unaryOutcome(tt.ctx, tt.resp, tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("unaryOutcome = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEndOutcome(t *testing.T) {
	tests := []struct {
		name  string
		timer requestTimer
		ctx   context.Context
		err   error
		want  string
	}{
		{name: "a clean end", ctx: context.Background(), want: "ok"},
		{name: "a refusal is its class", ctx: context.Background(), err: connect.NewError(connect.CodeNotFound, &refusal{class: classUnknownAgent}), want: "unknown_agent"},
		{name: "a storage failure", ctx: context.Background(), err: &refusal{class: classStorage}, want: "storage_failure"},
		{name: "a watch's statement its caller's going away cut short", timer: requestTimer{abandoned: true}, ctx: endedContext(), err: &refusal{class: classStorage}, want: "canceled"},
		{name: "the caller went away", ctx: endedContext(), err: errors.New("write: broken pipe"), want: "canceled"},
		{name: "the store shut down", ctx: context.Background(), err: connect.NewError(connect.CodeUnavailable, errStoreStopping), want: "unavailable"},
		{name: "the stream could not be written", ctx: context.Background(), err: errors.New("write: broken pipe"), want: "send_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.timer.endOutcome(tt.ctx, tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("endOutcome = %q, want %q", got, tt.want)
			}
		})
	}
}

// ---- unary requests ----

// interruptedStatement is the driver's error for a statement whose caller hung
// up as it returned: SQLITE_INTERRUPT.
type interruptedStatement struct{}

func (interruptedStatement) Error() string { return "interrupted (9)" }
func (interruptedStatement) Code() int     { return 9 }

func TestAUnaryRequestIsTimedToItsAnswer(t *testing.T) {
	tests := []struct {
		name string
		// ask makes one request of a fresh server and answers what it recorded.
		ask  func(t *testing.T) map[string]metricstest.Sample
		want map[string]metricstest.Sample
	}{
		{
			name: "the producers' face", want: oneRequest("GetSidecarCursors", "ok"),
			ask: func(t *testing.T) map[string]metricstest.Sample {
				h := newHarness(t, newFakeStore(), 0)
				h.server.rpcs.now = tickingClock()
				if _, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{})); err != nil {
					t.Fatalf("GetSidecarCursors: %v", err)
				}
				return metricstest.Gather(t, h.server.Metrics())
			},
		},
		{
			name: "the producers' face, refusing", want: oneRequest("GetSidecarCursors", "storage_failure"),
			ask: func(t *testing.T) map[string]metricstest.Sample {
				store := newFakeStore()
				store.cursorsErr = fmt.Errorf("%w: disk I/O error", db.ErrStorage)
				h := newHarness(t, store, 0)
				h.server.rpcs.now = tickingClock()
				if _, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{})); err != nil {
					t.Fatalf("GetSidecarCursors: %v", err)
				}
				return metricstest.Gather(t, h.server.Metrics())
			},
		},
		{
			name: "a statement its caller cut short", want: oneRequest("GetSidecarCursors", "canceled"),
			ask: func(t *testing.T) map[string]metricstest.Sample {
				store := newFakeStore()
				store.cursorsErr = fmt.Errorf("%w: reading cursors: %w", db.ErrStorage, context.Canceled)
				h := newHarness(t, store, 0)
				h.server.rpcs.now = tickingClock()
				if _, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{})); err != nil {
					t.Fatalf("GetSidecarCursors: %v", err)
				}
				return metricstest.Gather(t, h.server.Metrics())
			},
		},
		{
			name: "a statement the driver interrupted for its caller", want: oneRequest("GetSidecarCursors", "canceled"),
			ask: func(t *testing.T) map[string]metricstest.Sample {
				store := newFakeStore()
				store.cursorsErr = fmt.Errorf("%w: reading cursors: %w", db.ErrStorage, interruptedStatement{})
				h := newHarness(t, store, 0)
				h.server.rpcs.now = tickingClock()
				if _, err := h.client.GetSidecarCursors(context.Background(), connect.NewRequest(&storev1.GetSidecarCursorsRequest{})); err != nil {
					t.Fatalf("GetSidecarCursors: %v", err)
				}
				return metricstest.Gather(t, h.server.Metrics())
			},
		},
		{
			name: "the read-only face, refusing", want: oneRequest("ReadHistoryPage", "invalid_request"),
			ask: func(t *testing.T) map[string]metricstest.Sample {
				h := newReadHarness(t, &fakeReadStore{})
				h.server.rpcs.now = tickingClock()
				if _, err := h.client.ReadHistoryPage(context.Background(), connect.NewRequest(&storereadv1.ReadHistoryPageRequest{})); err != nil {
					t.Fatalf("ReadHistoryPage: %v", err)
				}
				return metricstest.Gather(t, h.server.Metrics())
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := tt.ask(t)

			// Assert: the one pair that happened, and no other.
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("served = %v, want %v", got, tt.want)
			}
		})
	}
}

// ---- watches ----

// fakeWatchConn is a watch's connection whose request decodes, or fails to with
// undecodable.
type fakeWatchConn struct {
	connect.StreamingHandlerConn
	undecodable error
}

func (c fakeWatchConn) Receive(any) error { return c.undecodable }

func (fakeWatchConn) Spec() connect.Spec {
	return connect.Spec{Procedure: storev1connect.ShimStoreWatchAgentSessionProcedure}
}

func TestAWatchIsTimedToTheEndOfItsReplay(t *testing.T) {
	sendFailed := errors.New("write: broken pipe")
	tests := []struct {
		name string
		ctx  context.Context
		// replayed says the watch reached its tail before it returned err.
		replayed bool
		err      error
		want     string
	}{
		{name: "a replay served, then a tail that ends cleanly", ctx: context.Background(), replayed: true, want: "ok"},
		{name: "a replay served, then a tail that fails", ctx: context.Background(), replayed: true, err: sendFailed, want: "ok"},
		{name: "a replay whose caller left before its end", ctx: endedContext(), replayed: true, want: "canceled"},
		{name: "a run whose replay was all of it", ctx: context.Background(), want: "ok"},
		{name: "a refused open", ctx: context.Background(), err: &refusal{class: classStalePointer}, want: "stale_pointer"},
		{name: "a replay that could not be sent", ctx: context.Background(), err: sendFailed, want: "send_failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			m := newRPCMetrics(services["store.v1"])
			m.now = tickingClock()
			handler := m.WrapStreamingHandler(func(ctx context.Context, conn connect.StreamingHandlerConn) error {
				if err := conn.Receive(nil); err != nil {
					return err
				}
				if tt.replayed {
					replayServed(ctx)
				}
				return tt.err
			})

			// Act
			err := handler(tt.ctx, fakeWatchConn{})

			// Assert
			if !errors.Is(err, tt.err) {
				t.Fatalf("err = %v, want the handler's own %v", err, tt.err)
			}
			if got, want := metricstest.Gather(t, m), oneRequest("WatchAgentSession", tt.want); !reflect.DeepEqual(got, want) {
				t.Fatalf("served = %v, want %v", got, want)
			}
		})
	}
}

func TestAWatchThatCannotBeDecodedIsNotCounted(t *testing.T) {
	// Arrange
	undecodable := connect.NewError(connect.CodeInvalidArgument, errors.New("unmarshal message"))
	m := newRPCMetrics(services["store.v1"])
	handler := m.WrapStreamingHandler(func(_ context.Context, conn connect.StreamingHandlerConn) error { return conn.Receive(nil) })

	// Act
	err := handler(context.Background(), fakeWatchConn{undecodable: undecodable})

	// Assert
	if !errors.Is(err, undecodable) {
		t.Fatalf("err = %v, want the decoding's own failure", err)
	}
	if served := metricstest.Gather(t, m); len(served) != 0 {
		t.Fatalf("served = %v, want nothing, as for a unary request that cannot be decoded", served)
	}
}

func TestAnOpenedWatchIsTimedOnceThroughTheServer(t *testing.T) {
	// Arrange
	h := newHarness(t, newFakeStore(), 0)
	h.server.rpcs.now = tickingClock()
	stream := startBashWatchRequest(h, context.Background(), &storev1.WatchBashRunRequest{
		Run: &conversationv1.AgentActivityId{Value: "run-1"}, AwaitFirstRow: true,
	}).open(t)

	// Act: the store ends the tail, so the handler has returned once the stream
	// ends. 1s: the package's other shutdown bounds' basis.
	ctx, cancel := context.WithTimeout(context.Background(), 1*time.Second)
	defer cancel()
	if err := h.server.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	if stream.Receive() {
		t.Fatalf("the watch delivered %v, want it ended", stream.Msg())
	}

	// Assert
	if got, want := metricstest.Gather(t, h.server.Metrics()), oneRequest("WatchBashRun", "ok"); !reflect.DeepEqual(got, want) {
		t.Fatalf("served = %v, want %v: the open and its replay, not the tail", got, want)
	}
}

// ---- what is served, and what is a bug ----

func TestAPairThatNeverHappenedIsNotServed(t *testing.T) {
	// Arrange
	m := newRPCMetrics(services["store.v1"])

	// Act
	served := metricstest.Gather(t, m)

	// Assert
	if len(served) != 0 {
		t.Fatalf("served = %v, want nothing before the first request", served)
	}
}

func TestTheStoresClientCallsPassThrough(t *testing.T) {
	// Arrange
	called := false
	next := func(context.Context, connect.Spec) connect.StreamingClientConn { called = true; return nil }

	// Act
	newRPCMetrics(services["store.v1"]).WrapStreamingClient(next)(context.Background(), connect.Spec{})

	// Assert
	if !called {
		t.Fatal("the wrapped client never called the next one")
	}
}

// bareMethod is a unary method whose response declares nothing.
func bareMethod(t *testing.T) protoreflect.MethodDescriptor {
	t.Helper()
	file, err := protodesc.NewFile(&descriptorpb.FileDescriptorProto{
		Name: proto.String("bare.proto"), Package: proto.String("bare"),
		MessageType: []*descriptorpb.DescriptorProto{{Name: proto.String("Empty")}},
		Service: []*descriptorpb.ServiceDescriptorProto{{Name: proto.String("Bare"), Method: []*descriptorpb.MethodDescriptorProto{
			{Name: proto.String("Ask"), InputType: proto.String(".bare.Empty"), OutputType: proto.String(".bare.Empty")},
		}}},
	}, nil)
	if err != nil {
		t.Fatalf("protodesc.NewFile: %v", err)
	}
	return file.Services().Get(0).Methods().Get(0)
}

func TestATimingBugPanics(t *testing.T) {
	tests := []struct {
		name string
		act  func()
		want string
	}{
		{name: "an outcome nobody declared", want: `no metric series is declared for /store.v1.ShimStore/WriteBatch ending "shrug"`, act: func() {
			newRPCMetrics(services["store.v1"]).observe(storev1connect.ShimStoreWriteBatchProcedure, "shrug", 0)
		}},
		{name: "a watch outside its face's timing", want: "a request is being served outside its face's rpc timing", act: func() { replayServed(context.Background()) }},
		{name: "an answer that holds no arm", want: "store.v1.WriteBatchResponse answers with no result arm", act: func() {
			(&requestTimer{}).unaryOutcome(context.Background(), connect.NewResponse(&storev1.WriteBatchResponse{}), nil)
		}},
		{name: "a method whose answer declares no failure", want: "bare.Bare.Ask answers no failure with a kind oneof", act: func() { rpcOutcomes(bareMethod(t)) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			defer func() {
				// Assert
				if got := fmt.Sprint(recover()); !strings.Contains(got, tt.want) {
					t.Fatalf("panic = %q, want %q", got, tt.want)
				}
			}()

			// Act
			tt.act()
		})
	}
}
