package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// TestAcceptFlushesTheStreamingContentType pins the acceptance mechanism: the
// headers are the acceptance, and they carry the request's streaming codec.
func TestAcceptFlushesTheStreamingContentType(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}

	// Act.
	writer.accept("application/connect+json")

	// Assert.
	if got := recorder.Header().Get("Content-Type"); got != "application/connect+json" {
		t.Fatalf("Content-Type = %q, want the request's streaming codec", got)
	}
}

// TestAcceptStatesTheAcceptanceInItsHeaders pins what a daemon relaying this
// stream reads: a refused stream answers headers too, so the acceptance is a
// header of its own and not the headers' arrival.
func TestAcceptStatesTheAcceptanceInItsHeaders(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}

	// Act.
	writer.accept("application/connect+json")

	// Assert.
	if recorder.Header().Get(AcceptedHeader) == "" {
		t.Fatal("an accepted stream's headers do not state its acceptance")
	}
}

// TestAResponseNeverAcceptedStatesNoAcceptance pins the other half: a
// response the handler wrote without accepting carries no acceptance.
func TestAResponseNeverAcceptedStatesNoAcceptance(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}

	// Act.
	writer.WriteHeader(http.StatusOK)

	// Assert.
	if got := recorder.Header().Get(AcceptedHeader); got != "" {
		t.Fatalf("a response nobody accepted states acceptance %q", got)
	}
}

// TestAcceptStreamRunsItsHookBeforeStatingTheAcceptance pins the order a
// relayed page's hold depends on: the hook has run by the time the client can
// read that the stream is accepted.
func TestAcceptStreamRunsItsHookBeforeStatingTheAcceptance(t *testing.T) {
	// Arrange.
	h := newHarness(t)
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}
	var headersWrittenAtHook bool
	ctx := context.WithValue(context.Background(), acceptWriterKey{}, writer)
	ctx = withAcceptHook(ctx, func() { headersWrittenAtHook = writer.wroteHeader })

	// Act.
	h.Server.(*server).acceptStream(ctx, "WatchFooter")

	// Assert.
	if headersWrittenAtHook || !writer.wroteHeader {
		t.Fatalf("the hook ran with headers written = %v, and the stream ended with headers written = %v", headersWrittenAtHook, writer.wroteHeader)
	}
}

// TestAcceptSendsStatusOK pins that acceptance is a 200 before any frame.
func TestAcceptSendsStatusOK(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}

	// Act.
	writer.accept("application/connect+proto")

	// Assert.
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
}

// TestAcceptIsIdempotent pins that a second accept does not re-send headers,
// which would be a superfluous WriteHeader the runtime logs.
func TestAcceptIsIdempotent(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}
	writer.accept("application/connect+json")

	// Act.
	writer.accept("application/connect+proto")

	// Assert.
	if got := recorder.Header().Get("Content-Type"); got != "application/connect+json" {
		t.Fatalf("Content-Type = %q, want the first acceptance's", got)
	}
}

// TestALaterAgreeingWriteHeaderIsSwallowed pins that connect-go's own
// WriteHeader after acceptance passes without a recorded conflict.
func TestALaterAgreeingWriteHeaderIsSwallowed(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}
	writer.accept("application/connect+json")

	// Act.
	writer.WriteHeader(http.StatusOK)

	// Assert.
	if writer.conflict != nil {
		t.Fatalf("conflict = %v, want none for an agreeing status", *writer.conflict)
	}
}

// TestADisagreeingWriteHeaderIsRecorded pins that a handler trying to REFUSE a
// stream this writer already accepted is never silently swallowed.
func TestADisagreeingWriteHeaderIsRecorded(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}
	writer.accept("application/connect+json")

	// Act.
	writer.WriteHeader(http.StatusInternalServerError)

	// Assert.
	if writer.conflict == nil || *writer.conflict != http.StatusInternalServerError {
		t.Fatalf("conflict = %v, want the disagreeing status recorded", writer.conflict)
	}
}

// TestUnaryResponsesAreUntouched pins that a unary call's first WriteHeader is
// connect-go's own and passes straight through.
func TestUnaryResponsesAreUntouched(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}

	// Act.
	writer.WriteHeader(http.StatusTeapot)

	// Assert.
	if recorder.Code != http.StatusTeapot {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusTeapot)
	}
}

// TestUnwrapReachesTheRealWriter pins that http.NewResponseController — which
// connect-go uses to set write deadlines — still reaches the real writer.
func TestUnwrapReachesTheRealWriter(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	writer := &acceptWriter{ResponseWriter: recorder}

	// Act.
	unwrapped := writer.Unwrap()

	// Assert.
	if unwrapped != http.ResponseWriter(recorder) {
		t.Fatal("Unwrap did not answer the real ResponseWriter")
	}
}

// TestAcceptStreamLogsUnderTheContractedOperation pins that every branch of a
// stream's acceptance is recorded as daemon.server.stream_accept with the rpc
// as context, never under the bare rpc name.
func TestAcceptStreamLogsUnderTheContractedOperation(t *testing.T) {
	cases := []struct {
		name    string
		ctx     func() context.Context
		message string
	}{
		{name: "a muxed subscription", message: "a muxed subscription was accepted on its page's stream",
			ctx: func() context.Context { return withAcceptNotifier(context.Background(), func() {}) }},
		{name: "no accept writer", message: "no accept writer is installed for this request",
			ctx: context.Background},
		{name: "a dedicated stream", message: "flushed the response headers on stream acceptance",
			ctx: func() context.Context {
				return context.WithValue(context.Background(), acceptWriterKey{}, &acceptWriter{ResponseWriter: httptest.NewRecorder()})
			}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange.
			log := dlog.NewTestLogger()
			s := &server{log: log}

			// Act.
			s.acceptStream(tc.ctx(), "WatchExample")

			// Assert.
			r, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Message: tc.message})
			if !ok || r.Operation != "daemon.server.stream_accept" || r.Context["rpc"] != "WatchExample" {
				t.Fatalf("records = %+v, want %q under daemon.server.stream_accept naming the rpc", log.Records(), tc.message)
			}
		})
	}
}

// TestWhatFollowsAnAnswerRunsOnceItIsWritten pins the order a selection's
// mention targets depend on: the handler's answer is written before what was
// put after it runs, and a request that never crossed the mux runs it at once.
func TestWhatFollowsAnAnswerRunsOnceItIsWritten(t *testing.T) {
	tests := []struct {
		name    string
		handler func(order *[]string) http.HandlerFunc
		want    []string
	}{
		{name: "after the answer, in the order added", want: []string{"answer", "first", "second"},
			handler: func(order *[]string) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					runAfterAnswer(r.Context(), func() { *order = append(*order, "first") })
					runAfterAnswer(r.Context(), func() { *order = append(*order, "second") })
					_, _ = w.Write([]byte("{}"))
					*order = append(*order, "answer")
				}
			}},
		{name: "a handler that panics still releases what waits on it", want: []string{"first"},
			handler: func(order *[]string) http.HandlerFunc {
				return func(_ http.ResponseWriter, r *http.Request) {
					runAfterAnswer(r.Context(), func() { *order = append(*order, "first") })
					panic("handler")
				}
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange.
			var order []string
			mux := withAcceptWriter(tt.handler(&order), &streamFrames{})

			// Act.
			func() {
				defer func() { _ = recover() }()
				mux.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, "/", nil))
			}()

			// Assert.
			if !slices.Equal(order, tt.want) {
				t.Fatalf("order = %v, want %v", order, tt.want)
			}
		})
	}
}

// answerReadBound bounds a client on the loopback reading a two-byte answer
// to its end after the flush: over 600 of them a median near 50µs and 9.2ms at
// worst, measured on 2026-12-23 at a load of about 40. The bound is left at a
// quarter second, as streamReleaseBound is, for a goroutine waiting its turn
// on a host the merge gate loads.
const answerReadBound = 250 * time.Millisecond

// TestWhatFollowsAnAnswerWaitsForTheWholeAnswerToBeSent pins the wire's half:
// a client has read the answer to its end before what follows it is over.
func TestWhatFollowsAnAnswerWaitsForTheWholeAnswerToBeSent(t *testing.T) {
	// Arrange: what follows the answer waits for the client to have read it.
	read := make(chan struct{})
	readFirst := make(chan bool, 1)
	srv := httptest.NewServer(withAcceptWriter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runAfterAnswer(r.Context(), func() {
			select {
			case <-read:
				readFirst <- true
			case <-time.After(answerReadBound):
				readFirst <- false
			}
		})
		_, _ = w.Write([]byte("{}"))
	}), &streamFrames{}))
	defer srv.Close()

	// Act.
	resp, err := http.Post(srv.URL, "application/json", nil)
	if err != nil {
		t.Fatalf("POST: %v", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	close(read)

	// Assert.
	if err != nil || string(body) != "{}" {
		t.Fatalf("the answer = %q (%v), want {}", body, err)
	}
	if !<-readFirst {
		t.Fatalf("the client had not read the whole answer %v into what follows it", answerReadBound)
	}
}

// TestAnAnswerNothingFollowsStatesNoLength pins that only an answer with work
// behind it is given a length here.
func TestAnAnswerNothingFollowsStatesNoLength(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	mux := withAcceptWriter(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("{}"))
	}), &streamFrames{})

	// Act.
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", nil))

	// Assert.
	if got := recorder.Header().Get("Content-Length"); got != "" || recorder.Flushed {
		t.Fatalf("Content-Length = %q, flushed = %v, want neither", got, recorder.Flushed)
	}
}

// TestAFailedAnswerKeepsItsStatus pins that a refusal with work behind it
// reaches the client as the refusal.
func TestAFailedAnswerKeepsItsStatus(t *testing.T) {
	// Arrange.
	recorder := httptest.NewRecorder()
	ran := false
	mux := withAcceptWriter(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		runAfterAnswer(r.Context(), func() { ran = true })
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("{}"))
	}), &streamFrames{})

	// Act.
	mux.ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/", nil))

	// Assert.
	if recorder.Code != http.StatusNotFound || !ran {
		t.Fatalf("status = %d, ran = %v, want 404 and true", recorder.Code, ran)
	}
}

// TestWhatFollowsAnAnswerRunsAtOnceOutsideTheMux pins the other half: with no
// answer to wait for, nothing is left waiting.
func TestWhatFollowsAnAnswerRunsAtOnceOutsideTheMux(t *testing.T) {
	// Arrange.
	ran := false

	// Act.
	runAfterAnswer(context.Background(), func() { ran = true })

	// Assert.
	if !ran {
		t.Fatal("what follows the answer never ran")
	}
}
