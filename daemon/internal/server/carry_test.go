package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	zettelv1 "zettel/proto/zettel/v1"
	"zettel/proto/zettel/v1/zettelv1connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/h2cclient"
)

type (
	statusRequest  = connect.Request[zettelv1.GetWorkspaceStatusRequest]
	statusResponse = connect.Response[zettelv1.GetWorkspaceStatusResponse]
	statusClient   = connect.Client[zettelv1.GetWorkspaceStatusRequest, zettelv1.GetWorkspaceStatusResponse]
	watchRequest   = connect.Request[zettelv1.WatchHostWorkspaceRequest]
	watchStream    = connect.ServerStream[zettelv1.WatchHostWorkspaceResponse]
	watchClient    = connect.Client[zettelv1.WatchHostWorkspaceRequest, zettelv1.WatchHostWorkspaceResponse]
)

const (
	statusProcedure = zettelv1connect.ZettelGetWorkspaceStatusProcedure
	watchProcedure  = zettelv1connect.ZettelWatchHostWorkspaceProcedure
)

// serving stands a server up that answers PROCEDURE with HANDLER, and answers
// its host:port.
func serving(tb testing.TB, procedure string, handler http.Handler) string {
	tb.Helper()
	mux := http.NewServeMux()
	mux.Handle(procedure, handler)
	srv := httptest.NewServer(h2c.NewHandler(mux, &http2.Server{}))
	tb.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		tb.Fatal(err)
	}
	return u.Host
}

func forwardingServer() *server {
	return &server{log: dlog.Nowhere(), life: context.Background(), deps: Deps{Forward: h2cclient.Client()}}
}

// unaryPair answers two clients of one rpc that THERE answers: one calling it
// directly, and one calling a daemon that forwards the call to it.
func unaryPair(tb testing.TB, there func(context.Context, *statusRequest) (*statusResponse, error)) (direct, forwarded *statusClient) {
	tb.Helper()
	target := serving(tb, statusProcedure, connect.NewUnaryHandler(statusProcedure, there))
	s := forwardingServer()
	here := serving(tb, statusProcedure, connect.NewUnaryHandler(statusProcedure, func(ctx context.Context, req *statusRequest) (*statusResponse, error) {
		return forwardUnary[zettelv1.GetWorkspaceStatusRequest, zettelv1.GetWorkspaceStatusResponse](ctx, s, "GetWorkspaceStatus", target, statusProcedure, req)
	}))
	client := func(host string) *statusClient {
		return connect.NewClient[zettelv1.GetWorkspaceStatusRequest, zettelv1.GetWorkspaceStatusResponse](h2cclient.Client(), "http://"+host+statusProcedure)
	}
	return client(target), client(here)
}

// streamPair is unaryPair for a server-streaming rpc, forwarded by S.
func streamPair(tb testing.TB, s *server, there func(context.Context, *watchRequest, *watchStream) error) (direct, forwarded *watchClient) {
	tb.Helper()
	target := serving(tb, watchProcedure, connect.NewServerStreamHandler(watchProcedure, there))
	here := serving(tb, watchProcedure, connect.NewServerStreamHandler(watchProcedure, func(ctx context.Context, req *watchRequest, stream *watchStream) error {
		return forwardStream[zettelv1.WatchHostWorkspaceRequest, zettelv1.WatchHostWorkspaceResponse](ctx, s, "WatchHostWorkspace", target, req, stream)
	}))
	client := func(host string) *watchClient {
		return connect.NewClient[zettelv1.WatchHostWorkspaceRequest, zettelv1.WatchHostWorkspaceResponse](h2cclient.Client(), "http://"+host+watchProcedure)
	}
	return client(target), client(here)
}

// withUnknown gives M a field its schema lacks, as a daemon of a newer build
// sends one.
func withUnknown[M proto.Message](m M, value string) M {
	raw := protowire.AppendTag(nil, 50001, protowire.BytesType)
	m.ProtoReflect().SetUnknown(protowire.AppendString(raw, value))
	return m
}

// failure is an rpc error with everything of one a forwarding carries: its
// code, its message and its details. connect's handler drops the metadata of an
// error that came over the wire, so a forwarded error arrives without any.
func failure(tb testing.TB) *connect.Error {
	tb.Helper()
	err := connect.NewError(connect.CodeFailedPrecondition, errors.New("the workspace is parked"))
	detail, detailErr := connect.NewErrorDetail(ref())
	if detailErr != nil {
		tb.Fatal(detailErr)
	}
	err.AddDetail(detail)
	return err
}

// spokenError is what failure carries, of an rpc error a caller read.
func spokenError(tb testing.TB, err error) string {
	tb.Helper()
	if err == nil {
		return "no error"
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) {
		return "not an rpc error: " + err.Error()
	}
	out := fmt.Sprintf("%v %q", cerr.Code(), cerr.Message())
	for _, d := range cerr.Details() {
		value, valueErr := d.Value()
		if valueErr != nil {
			tb.Fatal(valueErr)
		}
		out += fmt.Sprintf(" detail %s %v", d.Type(), proto.Equal(value, ref()))
	}
	return out
}

func TestAForwardedCallReachesTheTargetAsItWasSent(t *testing.T) {
	// Arrange
	type seen struct {
		msg    proto.Message
		header http.Header
	}
	arrived := make(chan seen, 1)
	_, forwarded := unaryPair(t, func(_ context.Context, req *statusRequest) (*statusResponse, error) {
		arrived <- seen{proto.Clone(req.Msg), req.Header().Clone()}
		return connect.NewResponse(&zettelv1.GetWorkspaceStatusResponse{}), nil
	})
	sent := withUnknown(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}, "a field this build does not know")
	req := connect.NewRequest(sent)
	req.Header().Add("X-Asked", "one")
	req.Header().Add("X-Asked", "two")

	// Act
	_, err := forwarded.CallUnary(context.Background(), req)

	// Assert
	if err != nil {
		t.Fatalf("CallUnary: %v", err)
	}
	got := <-arrived
	if !proto.Equal(got.msg, sent) {
		t.Errorf("the target read %v, want %v with its unknown field", got.msg, sent)
	}
	if values := got.header.Values("X-Asked"); !slices.Equal(values, []string{"one", "two"}) {
		t.Errorf("the target read X-Asked %q, want both values", values)
	}
	if got.header.Get(ForwardedHeader) != "1" {
		t.Errorf("the target read no forwarded mark")
	}
}

func TestAForwardedCallAnswersAsTheTargetDoes(t *testing.T) {
	refusal := failure(t)
	tests := []struct {
		name   string
		answer func() (*statusResponse, error)
	}{
		{"an answer with a field this build does not know, headers and trailers", func() (*statusResponse, error) {
			resp := connect.NewResponse(withUnknown(&zettelv1.GetWorkspaceStatusResponse{
				Result: &zettelv1.GetWorkspaceStatusResponse_Success{Success: &zettelv1.GetWorkspaceStatusSuccess{Status: &zettelv1.WorkspaceStatus{Name: "there"}}},
			}, "new"))
			resp.Header().Add("X-Answer", "one")
			resp.Header().Add("X-Answer", "two")
			resp.Trailer().Set("X-End", "last")
			return resp, nil
		}},
		{"an empty answer", func() (*statusResponse, error) {
			return connect.NewResponse(&zettelv1.GetWorkspaceStatusResponse{}), nil
		}},
		{"an error with its code, message and details", func() (*statusResponse, error) { return nil, refusal }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			direct, forwarded := unaryPair(t, func(context.Context, *statusRequest) (*statusResponse, error) { return tt.answer() })
			call := func(c *statusClient) (*statusResponse, string) {
				resp, err := c.CallUnary(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}))
				return resp, spokenError(t, err)
			}
			want, wantErr := call(direct)

			// Act
			got, gotErr := call(forwarded)

			// Assert
			if gotErr != wantErr {
				t.Fatalf("forwarded error %s, want the target's %s", gotErr, wantErr)
			}
			if (got == nil) != (want == nil) {
				t.Fatalf("forwarded answer %v, want %v", got, want)
			}
			if want == nil {
				return
			}
			if !proto.Equal(got.Msg, want.Msg) {
				t.Errorf("forwarded %v, want %v", got.Msg, want.Msg)
			}
			if !slices.Equal(got.Header().Values("X-Answer"), want.Header().Values("X-Answer")) {
				t.Errorf("header X-Answer %q, want %q", got.Header().Values("X-Answer"), want.Header().Values("X-Answer"))
			}
			if !slices.Equal(got.Trailer().Values("X-End"), want.Trailer().Values("X-End")) {
				t.Errorf("trailer X-End %q, want %q", got.Trailer().Values("X-End"), want.Trailer().Values("X-End"))
			}
		})
	}
}

func TestAForwardedCallCarriesItsCallersEndToTheTarget(t *testing.T) {
	t.Run("a cancellation", func(t *testing.T) {
		// Arrange: the target answers only once its call has ended.
		arrived, ended := make(chan struct{}), make(chan struct{})
		_, forwarded := unaryPair(t, func(ctx context.Context, _ *statusRequest) (*statusResponse, error) {
			close(arrived)
			<-ctx.Done()
			close(ended)
			return nil, ctx.Err()
		})
		ctx, cancel := context.WithCancel(context.Background())
		result := make(chan error, 1)
		go func() {
			_, err := forwarded.CallUnary(ctx, connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}))
			result <- err
		}()
		<-arrived

		// Act
		cancel()

		// Assert
		if err := <-result; connect.CodeOf(err) != connect.CodeCanceled {
			t.Fatalf("CallUnary = %v, want it canceled", err)
		}
		<-ended
	})
	t.Run("a deadline", func(t *testing.T) {
		// Arrange
		left := make(chan time.Duration, 1)
		_, forwarded := unaryPair(t, func(ctx context.Context, _ *statusRequest) (*statusResponse, error) {
			deadline, has := ctx.Deadline()
			if !has {
				left <- 0
			} else {
				left <- time.Until(deadline)
			}
			return connect.NewResponse(&zettelv1.GetWorkspaceStatusResponse{}), nil
		})
		ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()

		// Act
		_, err := forwarded.CallUnary(ctx, connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()}))

		// Assert
		if err != nil {
			t.Fatalf("CallUnary: %v", err)
		}
		if got := <-left; got <= 0 || got > time.Hour {
			t.Fatalf("the target had %v left, want the caller's hour or less", got)
		}
	})
}

func TestAForwardedStreamSaysAndEndsAsTheTargetsDoes(t *testing.T) {
	refusal := failure(t)
	frames := []*zettelv1.WatchHostWorkspaceResponse{
		withUnknown(&zettelv1.WatchHostWorkspaceResponse{}, "first"),
		{},
		withUnknown(&zettelv1.WatchHostWorkspaceResponse{}, "third"),
	}
	tests := []struct {
		name string
		end  func() error
	}{
		{"a clean end", func() error { return nil }},
		{"an error midway, with its code, message and details", func() error { return refusal }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			direct, forwarded := streamPair(t, forwardingServer(), func(_ context.Context, _ *watchRequest, stream *watchStream) error {
				for _, f := range frames {
					if err := stream.Send(f); err != nil {
						return err
					}
				}
				return tt.end()
			})
			read := func(c *watchClient) ([]*zettelv1.WatchHostWorkspaceResponse, string) {
				stream, err := c.CallServerStream(context.Background(), connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
				if err != nil {
					t.Fatalf("CallServerStream: %v", err)
				}
				defer stream.Close()
				var got []*zettelv1.WatchHostWorkspaceResponse
				for stream.Receive() {
					got = append(got, stream.Msg())
				}
				return got, spokenError(t, stream.Err())
			}
			_, wantEnd := read(direct)

			// Act
			got, gotEnd := read(forwarded)

			// Assert
			if !slices.EqualFunc(got, frames, func(a, b *zettelv1.WatchHostWorkspaceResponse) bool { return proto.Equal(a, b) }) {
				t.Errorf("relayed %v, want every message %v as a message of its own", got, frames)
			}
			if gotEnd != wantEnd {
				t.Errorf("the relayed stream ended with %s, want the target's %s", gotEnd, wantEnd)
			}
		})
	}
}

func TestTheCarriedCodecRefusesWhatHoldsNoMessage(t *testing.T) {
	c := carriedCodec{}
	acts := map[string]func(any) error{
		"Marshal":       func(m any) error { _, err := c.Marshal(m); return err },
		"MarshalAppend": func(m any) error { _, err := c.MarshalAppend(nil, m); return err },
		"Unmarshal":     func(m any) error { return c.Unmarshal(nil, m) },
	}
	tests := []struct {
		name    string
		message any
		want    string
	}{
		{"a message that is not carried", &zettelv1.GetWorkspaceStatusRequest{}, "not a carried message"},
		{"a carried message with nothing in it", &carriedMsg{}, "nothing in it"},
	}
	for _, tt := range tests {
		for act, do := range acts {
			t.Run(act+" "+tt.name, func(t *testing.T) {
				// Act
				err := do(tt.message)

				// Assert
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("%s = %v, want a refusal saying %q", act, err, tt.want)
				}
			})
		}
	}
}

func TestTheCarriedCodecNamesTheMessageItCannotRead(t *testing.T) {
	// Act: a truncated field.
	err := carriedCodec{}.Unmarshal([]byte{0x0a, 0x05}, &carriedMsg{message: &zettelv1.GetWorkspaceStatusRequest{}})

	// Assert
	if err == nil || !strings.Contains(err.Error(), "GetWorkspaceStatusRequest") {
		t.Fatalf("Unmarshal = %v, want a failure naming the message", err)
	}
}

func TestAnAnswerOfTheWrongTypeIsRefused(t *testing.T) {
	// Act
	_, err := uncarryResponse[zettelv1.GetWorkspaceStatusResponse](connect.NewResponse(&carriedMsg{message: ref()}))

	// Assert
	if err == nil || !strings.Contains(err.Error(), "GetWorkspaceStatusResponse") || !strings.Contains(err.Error(), "WorkspaceRef") {
		t.Fatalf("uncarryResponse = %v, want a refusal naming both types", err)
	}
}

// TestACallOfAMessageThatIsNotAProtobufIsFailedAndRecorded pins that a wrong
// message never reaches the other daemon, on every path that carries a call:
// nothing listens at the target, so a call sent there would say it is gone.
func TestACallOfAMessageThatIsNotAProtobufIsFailedAndRecorded(t *testing.T) {
	type notProto struct{}
	status := connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()})
	tests := []struct {
		name string
		call func(s *server, target string) error
	}{
		{"a unary request", func(s *server, target string) error {
			_, err := forwardUnary[notProto, zettelv1.GetWorkspaceStatusResponse](context.Background(), s, "Rpc", target, statusProcedure, connect.NewRequest(&notProto{}))
			return err
		}},
		{"a unary response", func(s *server, target string) error {
			_, err := forwardUnary[zettelv1.GetWorkspaceStatusRequest, notProto](context.Background(), s, "Rpc", target, statusProcedure, status)
			return err
		}},
		{"a stream's request", func(s *server, target string) error {
			return pipeStream[notProto, zettelv1.WatchFooterResponse](context.Background(), s, "Rpc", target, "/p", connect.NewRequest(&notProto{}), &sinkOf[zettelv1.WatchFooterResponse]{}, func() {})
		}},
		{"a stream's response", func(s *server, target string) error {
			return pipeStream[zettelv1.GetWorkspaceStatusRequest, notProto](context.Background(), s, "Rpc", target, "/p", status, &sinkOf[notProto]{}, func() {})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s, log := forwardingServer(), dlog.NewTestLogger()
			s.log = log
			target := refusingAddress(t)

			// Act
			err := tt.call(s, target)

			// Assert
			if connect.CodeOf(err) != connect.CodeInternal || !strings.Contains(err.Error(), "not a protobuf message") {
				t.Fatalf("the call answered %v, want an internal error naming the message", err)
			}
			errs := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Level: dlog.LevelError, Operation: "daemon.server.forward"})
			if len(errs) != 1 || errs[0].Context["rpc"] != "Rpc" || errs[0].Context["target"] != target || errs[0].Context["cause"] == nil {
				t.Fatalf("error records %+v, want one naming the rpc, the target and the cause", errs)
			}
		})
	}
}

// BenchmarkForwardedUnary is one call through a forwarding daemon.
func BenchmarkForwardedUnary(b *testing.B) {
	_, forwarded := unaryPair(b, func(context.Context, *statusRequest) (*statusResponse, error) {
		return connect.NewResponse(&zettelv1.GetWorkspaceStatusResponse{
			Result: &zettelv1.GetWorkspaceStatusResponse_Success{Success: &zettelv1.GetWorkspaceStatusSuccess{Status: &zettelv1.WorkspaceStatus{Name: "there"}}},
		}), nil
	})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := forwarded.CallUnary(context.Background(), connect.NewRequest(&zettelv1.GetWorkspaceStatusRequest{Workspace: ref()})); err != nil {
			b.Fatal(err)
		}
	}
}

// BenchmarkForwardedStreamOf10000Pushes is one long stream through a
// forwarding daemon.
func BenchmarkForwardedStreamOf10000Pushes(b *testing.B) {
	const pushes = 10_000
	_, forwarded := streamPair(b, forwardingServer(), func(_ context.Context, _ *watchRequest, stream *watchStream) error {
		frame := withUnknown(&zettelv1.WatchHostWorkspaceResponse{}, strings.Repeat("x", 512))
		for range pushes {
			if err := stream.Send(frame); err != nil {
				return err
			}
		}
		return nil
	})
	b.ReportAllocs()
	for b.Loop() {
		stream, err := forwarded.CallServerStream(context.Background(), connect.NewRequest(&zettelv1.WatchHostWorkspaceRequest{Workspace: ref()}))
		if err != nil {
			b.Fatal(err)
		}
		got := 0
		for stream.Receive() {
			got++
		}
		if err := errors.Join(stream.Err(), stream.Close()); err != nil || got != pushes {
			b.Fatalf("received %d pushes (%v), want %d", got, err, pushes)
		}
	}
}
