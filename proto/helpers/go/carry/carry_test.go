package carry_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	testservicev1 "zettel/proto/testservice/v1"
	"zettel/proto/testservice/v1/testservicev1connect"
	"zettel/protohelpers/carry"
)

type (
	stopRequest  = connect.Request[testservicev1.StopRunRequest]
	stopResponse = connect.Response[testservicev1.StopRunResponse]
	stopHandler  = func(context.Context, *stopRequest) (*stopResponse, error)
	stopCaller   interface {
		CallUnary(context.Context, *stopRequest) (*stopResponse, error)
	}
)

const stopProcedure = testservicev1connect.TestsStopRunProcedure

// served stands THERE up as the StopRun rpc and answers its URL.
func served(t *testing.T, there stopHandler) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.Handle(stopProcedure, connect.NewUnaryHandler(stopProcedure, there, connect.WithIdempotency(connect.IdempotencyNoSideEffects)))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv.URL + stopProcedure
}

// plain is the client the generator wrote before its unary calls were carried,
// which a carried one must not be told from.
func plain(client connect.HTTPClient, url string, options ...connect.ClientOption) stopCaller {
	return connect.NewClient[testservicev1.StopRunRequest, testservicev1.StopRunResponse](client, url, options...)
}

func carried(client connect.HTTPClient, url string, options ...connect.ClientOption) stopCaller {
	return carry.NewClient[testservicev1.StopRunRequest, testservicev1.StopRunResponse](client, url, options...)
}

// withUnknown gives M a field its schema lacks, as a peer of a newer build
// sends one.
func withUnknown[M proto.Message](m M) M {
	raw := protowire.AppendTag(nil, 50001, protowire.BytesType)
	m.ProtoReflect().SetUnknown(protowire.AppendString(raw, "a field this build does not know"))
	return m
}

// wire is an HTTP client that keeps what it was given to send.
type wire struct {
	method, url string
	header      http.Header
	body        []byte
}

func (w *wire) Do(req *http.Request) (*http.Response, error) {
	w.method, w.url, w.header = req.Method, req.URL.String(), req.Header.Clone()
	if req.Body != nil {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		w.body, req.Body = body, io.NopCloser(bytes.NewReader(body))
	}
	return http.DefaultClient.Do(req)
}

var codecs = []struct {
	name    string
	options []connect.ClientOption
}{
	{"binary", nil},
	{"JSON", []connect.ClientOption{connect.WithProtoJSON()}},
}

func TestACarriedCallSendsWhatAPlainOneDoes(t *testing.T) {
	get := []connect.ClientOption{connect.WithHTTPGet(), connect.WithIdempotency(connect.IdempotencyNoSideEffects)}
	message := withUnknown(&testservicev1.StopRunRequest{Run: &testservicev1.RunId{Value: "r1"}})
	tests := []struct {
		name    string
		message *testservicev1.StopRunRequest
		options []connect.ClientOption
		method  string
	}{
		{"binary", message, nil, http.MethodPost},
		{"JSON", message, []connect.ClientOption{connect.WithProtoJSON()}, http.MethodPost},
		{"a binary GET", message, get, http.MethodGet},
		{"a JSON GET", message, append(slices.Clone(get), connect.WithProtoJSON()), http.MethodGet},
		{"a nil message", nil, nil, http.MethodPost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			url := served(t, func(context.Context, *stopRequest) (*stopResponse, error) {
				return connect.NewResponse(&testservicev1.StopRunResponse{}), nil
			})
			sent := func(client func(connect.HTTPClient, string, ...connect.ClientOption) stopCaller) wire {
				var w wire
				req := connect.NewRequest(tt.message)
				req.Header().Add("X-Asked", "one")
				req.Header().Add("X-Asked", "two")
				if _, err := client(&w, url, tt.options...).CallUnary(context.Background(), req); err != nil {
					t.Fatalf("CallUnary: %v", err)
				}
				return w
			}
			want := sent(plain)

			// Act
			got := sent(carried)

			// Assert
			if want.method != tt.method {
				t.Fatalf("the plain call went as %s, want the %s this case is about", want.method, tt.method)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("the carried call sent %+v, want what the plain one sent, %+v", got, want)
			}
		})
	}
}

// TestAnAnswerThatCannotBeDecodedNamesItsMessage pins that a call's failure
// says which message was wrong, as a plain call's does.
func TestAnAnswerThatCannotBeDecodedNamesItsMessage(t *testing.T) {
	// Arrange: a truncated field.
	truncated := connectFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/proto"}}, Body: io.NopCloser(bytes.NewReader([]byte{0x0a, 0x05}))}, nil
	})
	call := func(client stopCaller) error {
		_, err := client.CallUnary(context.Background(), connect.NewRequest(&testservicev1.StopRunRequest{}))
		return err
	}
	want := call(plain(truncated, "http://there/rpc"))

	// Act
	got := call(carried(truncated, "http://there/rpc"))

	// Assert
	if want == nil || got == nil || got.Error() != want.Error() || !strings.Contains(got.Error(), "StopRunResponse") {
		t.Fatalf("answered %v, want the plain call's %v, naming the message", got, want)
	}
}

// TestACarriedGRPCCallReadsItsError covers the one message that is no rpc's and
// that the carrier's codec decodes all the same: gRPC's status.
func TestACarriedGRPCCallReadsItsError(t *testing.T) {
	// Arrange
	refusal := connect.NewError(connect.CodeFailedPrecondition, errors.New("the run is held"))
	detail, err := connect.NewErrorDetail(&testservicev1.RunId{Value: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	refusal.AddDetail(detail)
	mux := http.NewServeMux()
	mux.Handle(stopProcedure, connect.NewUnaryHandler(stopProcedure, func(context.Context, *stopRequest) (*stopResponse, error) { return nil, refusal }))
	srv := httptest.NewUnstartedServer(mux)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	defer srv.Close()
	call := func(client stopCaller) error {
		_, err := client.CallUnary(context.Background(), connect.NewRequest(&testservicev1.StopRunRequest{}))
		return err
	}
	want := call(plain(srv.Client(), srv.URL+stopProcedure, connect.WithGRPC()))

	// Act
	got := call(carried(srv.Client(), srv.URL+stopProcedure, connect.WithGRPC()))

	// Assert
	sameError(t, got, want)
}

// TestAMessagePrintsAsTheOneItHolds pins what fmt makes of a Message, which a
// dry run falls back on for a request JSON cannot spell.
func TestAMessagePrintsAsTheOneItHolds(t *testing.T) {
	// Arrange
	sent := &testservicev1.StopRunRequest{Run: &testservicev1.RunId{Value: "r\xff"}}
	req, err := carry.Request(connect.NewRequest(sent))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	got := fmt.Sprintf("%v", req.Any())

	// Assert
	if want := fmt.Sprintf("%v", sent); got != want {
		t.Fatalf("printed %q, want %q", got, want)
	}
}

func TestACarriedCallAnswersAsAPlainOneDoes(t *testing.T) {
	refusal := connect.NewError(connect.CodeFailedPrecondition, errors.New("the run is held"))
	refusal.Meta().Set("X-Why", "held")
	detail, err := connect.NewErrorDetail(&testservicev1.RunId{Value: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	refusal.AddDetail(detail)
	tests := []struct {
		name   string
		answer func() (*stopResponse, error)
	}{
		{"an answer with a field this build does not know, headers and trailers", func() (*stopResponse, error) {
			resp := connect.NewResponse(withUnknown(&testservicev1.StopRunResponse{Result: &testservicev1.StopRunResponse_Failure{
				Failure: &testservicev1.StopRunFailure{Detail: "no such run"}}}))
			resp.Header().Add("X-Answer", "one")
			resp.Header().Add("X-Answer", "two")
			resp.Trailer().Set("X-End", "last")
			return resp, nil
		}},
		{"an empty answer", func() (*stopResponse, error) {
			return connect.NewResponse(&testservicev1.StopRunResponse{}), nil
		}},
		{"an error with its code, message, details and metadata", func() (*stopResponse, error) { return nil, refusal }},
	}
	for _, tt := range tests {
		for _, codec := range codecs {
			t.Run(tt.name+", "+codec.name, func(t *testing.T) {
				// Arrange
				url := served(t, func(context.Context, *stopRequest) (*stopResponse, error) { return tt.answer() })
				call := func(client stopCaller) (*stopResponse, error) {
					return client.CallUnary(context.Background(), connect.NewRequest(&testservicev1.StopRunRequest{}))
				}
				want, wantErr := call(plain(http.DefaultClient, url, codec.options...))

				// Act
				got, gotErr := call(carried(http.DefaultClient, url, codec.options...))

				// Assert
				if wantErr != nil {
					sameError(t, gotErr, wantErr)
					return
				}
				if gotErr != nil {
					t.Fatalf("the carried call failed: %v", gotErr)
				}
				if !proto.Equal(got.Msg, want.Msg) {
					t.Errorf("answered %v, want %v", got.Msg, want.Msg)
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
}

// sameError holds GOT to everything a caller can read of the rpc error WANT.
func sameError(t *testing.T, got, want error) {
	t.Helper()
	var g, w *connect.Error
	if !errors.As(want, &w) || !errors.As(got, &g) {
		t.Fatalf("answered the error %v, want the rpc error %v", got, want)
	}
	if g.Code() != w.Code() || g.Message() != w.Message() || g.Meta().Get("X-Why") != w.Meta().Get("X-Why") {
		t.Errorf("answered %v with X-Why %q, want %v with %q", g, g.Meta().Get("X-Why"), w, w.Meta().Get("X-Why"))
	}
	if len(g.Details()) != 1 || len(w.Details()) != 1 {
		t.Fatalf("answered %d details, want the plain call's %d, which is one", len(g.Details()), len(w.Details()))
	}
	if gd, wd := g.Details()[0], w.Details()[0]; gd.Type() != wd.Type() || !bytes.Equal(gd.Bytes(), wd.Bytes()) {
		t.Errorf("answered the detail %v, want %v", gd, wd)
	}
}

func TestACarriedCallEndsWithItsContext(t *testing.T) {
	// Arrange: the rpc answers only once its call has ended.
	arrived, ended := make(chan struct{}), make(chan struct{})
	url := served(t, func(ctx context.Context, _ *stopRequest) (*stopResponse, error) {
		close(arrived)
		<-ctx.Done()
		close(ended)
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	result := make(chan error, 1)
	go func() {
		_, err := carried(http.DefaultClient, url).CallUnary(ctx, connect.NewRequest(&testservicev1.StopRunRequest{}))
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
}

// TestAnInterceptorReadsTheRpcsOwnMessages pins what a client's interceptors
// see of a carried call: the procedure, its options, and messages that are the
// rpc's own to whatever reads a protobuf message.
func TestAnInterceptorReadsTheRpcsOwnMessages(t *testing.T) {
	// Arrange
	url := served(t, func(context.Context, *stopRequest) (*stopResponse, error) {
		return connect.NewResponse(&testservicev1.StopRunResponse{Result: &testservicev1.StopRunResponse_Success{Success: &testservicev1.StopRunSuccess{}}}), nil
	})
	var spec connect.Spec
	var asked, answered any
	read := connect.UnaryInterceptorFunc(func(next connect.UnaryFunc) connect.UnaryFunc {
		return func(ctx context.Context, req connect.AnyRequest) (connect.AnyResponse, error) {
			resp, err := next(ctx, req)
			if err == nil {
				spec, asked, answered = req.Spec(), req.Any(), resp.Any()
			}
			return resp, err
		}
	})
	sent := &testservicev1.StopRunRequest{Run: &testservicev1.RunId{Value: "r1"}}

	// Act
	resp, err := carried(http.DefaultClient, url, connect.WithInterceptors(read), connect.WithIdempotency(connect.IdempotencyIdempotent)).
		CallUnary(context.Background(), connect.NewRequest(sent))

	// Assert
	if err != nil {
		t.Fatalf("CallUnary: %v", err)
	}
	if spec.Procedure != stopProcedure || spec.IdempotencyLevel != connect.IdempotencyIdempotent || !spec.IsClient {
		t.Errorf("the interceptor read the spec %+v", spec)
	}
	for _, m := range []struct {
		what string
		got  any
		want proto.Message
	}{{"request", asked, sent}, {"response", answered, resp.Msg}} {
		got, ok := m.got.(proto.Message)
		if !ok || !proto.Equal(got, m.want) {
			t.Errorf("the interceptor read the %s %v, want %v", m.what, m.got, m.want)
		}
	}
}

func TestACarriedStreamAnswersEachMessageAsItsOwn(t *testing.T) {
	// Arrange
	const procedure = testservicev1connect.TestsWatchRunProcedure
	frames := []*testservicev1.WatchRunResponse{
		withUnknown(&testservicev1.WatchRunResponse{}), {}, withUnknown(&testservicev1.WatchRunResponse{}),
	}
	mux := http.NewServeMux()
	mux.Handle(procedure, connect.NewServerStreamHandler(procedure, func(_ context.Context, _ *connect.Request[testservicev1.WatchRunRequest], stream *connect.ServerStream[testservicev1.WatchRunResponse]) error {
		for _, f := range frames {
			if err := stream.Send(f); err != nil {
				return err
			}
		}
		return nil
	}))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	kind, err := carry.KindOf[testservicev1.WatchRunResponse]()
	if err != nil {
		t.Fatal(err)
	}
	req, err := carry.Request(connect.NewRequest(&testservicev1.WatchRunRequest{}))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	stream, err := carry.NewCarrier(http.DefaultClient, srv.URL+procedure, kind).CallServerStream(context.Background(), req)
	if err != nil {
		t.Fatalf("CallServerStream: %v", err)
	}
	defer stream.Close()
	var got []*testservicev1.WatchRunResponse
	for stream.Receive() {
		m, err := carry.As[testservicev1.WatchRunResponse](stream.Msg())
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, m)
	}

	// Assert
	if err := stream.Err(); err != nil {
		t.Fatalf("the stream ended with %v", err)
	}
	if !slices.EqualFunc(got, frames, func(a, b *testservicev1.WatchRunResponse) bool { return proto.Equal(a, b) }) {
		t.Errorf("received %v, want %v", got, frames)
	}
}

// TestAWrongMessageIsRefusedBeforeAnythingIsSent holds a wrong message to an
// error, never a panic: a caller's defect must reach its caller's log.
func TestAWrongMessageIsRefusedBeforeAnythingIsSent(t *testing.T) {
	type notProto struct{}
	unsent := connectFunc(func(*http.Request) (*http.Response, error) {
		t.Error("a call with a wrong message was sent")
		return nil, errors.New("never sent")
	})
	tests := []struct {
		name string
		do   func() error
		want string
	}{
		{"a request that is not a protobuf message", func() error {
			_, err := carry.NewClient[notProto, testservicev1.StopRunResponse](unsent, "http://there/rpc").CallUnary(context.Background(), connect.NewRequest(&notProto{}))
			return err
		}, "notProto is not a protobuf message"},
		{"a response that is not a protobuf message", func() error {
			_, err := carry.NewClient[testservicev1.StopRunRequest, notProto](unsent, "http://there/rpc").CallUnary(context.Background(), connect.NewRequest(&testservicev1.StopRunRequest{}))
			return err
		}, "notProto is not a protobuf message"},
		{"the kind of a type that is not a protobuf message", func() error {
			_, err := carry.KindOf[notProto]()
			return err
		}, "notProto is not a protobuf message"},
		{"an answer read as another rpc's", func() error {
			other, err := carry.Request(connect.NewRequest(&testservicev1.RunId{}))
			if err != nil {
				return err
			}
			_, err = carry.As[testservicev1.StopRunResponse](other.Msg)
			return err
		}, "StopRunResponse was answered *testservicev1.RunId"},
		{"an answer that holds nothing", func() error {
			_, err := carry.As[testservicev1.StopRunResponse](&carry.Message{})
			return err
		}, "StopRunResponse was answered <nil>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			err := tt.do()

			// Assert
			if !errors.Is(err, carry.ErrWrongMessage) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("answered %v, want a wrong message saying %q", err, tt.want)
			}
		})
	}
}

// TestAMessageMadeByHandIsAnErrorToSend pins that a Message no Request made
// fails its call instead of the process.
func TestAMessageMadeByHandIsAnErrorToSend(t *testing.T) {
	// Arrange
	url := served(t, func(context.Context, *stopRequest) (*stopResponse, error) {
		return connect.NewResponse(&testservicev1.StopRunResponse{}), nil
	})
	kind, err := carry.KindOf[testservicev1.StopRunResponse]()
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = carry.NewCarrier(http.DefaultClient, url, kind).CallUnary(context.Background(), connect.NewRequest(&carry.Message{}))

	// Assert
	if !errors.Is(err, carry.ErrWrongMessage) || !strings.Contains(err.Error(), "a Message that holds nothing") {
		t.Fatalf("answered %v, want a wrong message that holds nothing", err)
	}
}

type connectFunc func(*http.Request) (*http.Response, error)

func (f connectFunc) Do(req *http.Request) (*http.Response, error) { return f(req) }

// TestTheGeneratedClientsCarryTheirUnaryCalls pins that the generated code
// goes through this package, which only the generation's own step sees to: a
// client left on connect's compiles its whole stack again and says nothing.
func TestTheGeneratedClientsCarryTheirUnaryCalls(t *testing.T) {
	// Act
	client := reflect.TypeOf(testservicev1connect.NewTestsClient(http.DefaultClient, "http://there")).Elem()

	// Assert
	for field, want := range map[string]string{
		"startRun": reflect.TypeFor[*carry.Client[testservicev1.StartRunRequest, testservicev1.StartRunResponse]]().String(),
		"stopRun":  reflect.TypeFor[*carry.Client[testservicev1.StopRunRequest, testservicev1.StopRunResponse]]().String(),
		"watchRun": reflect.TypeFor[*connect.Client[testservicev1.WatchRunRequest, testservicev1.WatchRunResponse]]().String(),
	} {
		f, ok := client.FieldByName(field)
		if !ok || f.Type.String() != want {
			t.Errorf("the generated client's %s is %v, want %s", field, f.Type, want)
		}
	}
}
