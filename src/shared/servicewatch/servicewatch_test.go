package servicewatch

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/logging/clock/clocktest"
)

const testOp = "daemon.test.watch"

var (
	errUnavailable = errors.New("the service is unavailable")
	errDraining    = errors.New("draining")
	errNoSocket    = errors.New("no socket")
)

// message is one message of the scripted service.
type message string

// scripted is one connection: it serves msgs, holds until the test lets it go
// when hold is set, then ends with err.
type scripted struct {
	openErr error
	msgs    []message
	answers bool
	err     error
	hold    chan struct{}

	ctx  context.Context
	next message
}

func (s *scripted) Receive() bool {
	if len(s.msgs) == 0 {
		if s.hold != nil {
			select {
			case <-s.hold:
			case <-s.ctx.Done():
			}
		}
		return false
	}
	s.next, s.msgs = s.msgs[0], s.msgs[1:]
	return true
}

func (s *scripted) Msg() *message { return &s.next }
func (s *scripted) Err() error    { return s.err }
func (s *scripted) Close() error  { return nil }

func (s *scripted) ResponseHeader() http.Header {
	if s.answers {
		return http.Header{"Content-Type": {"application/proto"}}
	}
	return nil
}

// standing is a connection that serves nothing more and stands until its context
// ends.
func standing(msgs ...message) *scripted {
	return &scripted{msgs: msgs, answers: true, hold: make(chan struct{})}
}

// world is one watch over scripted connections.
type world struct {
	watch Watch[message]
	log   *dlog.TestLogger
	clock *clocktest.Fake
	// told is every message taken, every end told ("end: <cause>") and every
	// closing of the idle connections, in order.
	told []string
	// opened is sent each connection's number as it opens.
	opened chan int
}

func newWorld(t *testing.T, connections ...*scripted) *world {
	t.Helper()
	w := &world{log: dlog.NewTestLogger(), clock: clocktest.NewFake(t, time.Unix(0, 0)), opened: make(chan int, len(connections))}
	n := 0
	w.watch = Watch[message]{
		Name: "the test service's watch",
		Open: func(ctx context.Context) (Stream[message], error) {
			c := connections[n]
			n++
			c.ctx = ctx
			w.opened <- n
			if c.openErr != nil {
				return nil, c.openErr
			}
			return c, nil
		},
		CloseIdle:   func() { w.told = append(w.told, "close idle") },
		Take:        func(m *message) { w.told = append(w.told, string(*m)) },
		Ended:       func(e End) { w.told = append(w.told, "end: "+e.Cause()) },
		Unavailable: errUnavailable,
		Clock:       w.clock, Log: w.log, Operation: testOp,
	}
	return w
}

// follow follows the watch, and answers what ends it and waits for its end.
func (w *world) follow() (stop func() error) {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.watch.Follow(ctx) }()
	return func() error { cancel(); return <-done }
}

// recorded is the levels of the watch's records, in order.
func (w *world) recorded() []string {
	var levels []string
	for _, r := range dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Operation: testOp}) {
		levels = append(levels, r.Level)
	}
	return levels
}

func TestFollowOpensAnotherConnectionAfterOneThatReachedTheService(t *testing.T) {
	tests := []struct {
		name      string
		first     *scripted
		wantTold  []string
		wantLevel string
	}{
		{name: "one the service served", first: &scripted{msgs: []message{"a", "b"}, answers: true},
			wantTold: []string{"a", "b", "close idle", "end: the stream ended cleanly", "c"}, wantLevel: dlog.LevelInfo},
		{name: "one the service refused", first: &scripted{answers: true, err: errDraining},
			wantTold: []string{"close idle", "end: draining", "c"}, wantLevel: dlog.LevelDebug},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t, tt.first, standing("c"))

			// Act
			stop := w.follow()
			<-w.opened
			<-w.opened
			err := stop()

			// Assert
			if err != nil {
				t.Fatalf("Follow = %v, want nil once its context ends", err)
			}
			if !slices.Equal(w.told, tt.wantTold) {
				t.Fatalf("told %q, want %q", w.told, tt.wantTold)
			}
			if got := w.recorded(); !slices.Equal(got, []string{tt.wantLevel}) {
				t.Fatalf("records at %q, want one at %q", got, tt.wantLevel)
			}
		})
	}
}

func TestFollowEndsWithAnErrorWhenAConnectionNeverReachedTheService(t *testing.T) {
	tests := []struct {
		name  string
		first *scripted
	}{
		{name: "one that could not be opened", first: &scripted{openErr: errNoSocket}},
		{name: "one that failed with no answer", first: &scripted{err: errNoSocket}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t, tt.first)

			// Act
			err := w.watch.Follow(context.Background())

			// Assert
			if !errors.Is(err, errUnavailable) || !strings.Contains(err.Error(), errNoSocket.Error()) {
				t.Fatalf("Follow = %v, want the watch's error with its cause", err)
			}
			if want := []string{"close idle", "end: no socket"}; !slices.Equal(w.told, want) {
				t.Fatalf("told %q, want %q", w.told, want)
			}
			records := dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Operation: testOp})
			if len(records) != 1 || records[0].Level != dlog.LevelError || records[0].Context["watch"] != w.watch.Name || records[0].Context["cause"] != errNoSocket.Error() {
				t.Fatalf("records = %+v, want one ERROR naming the watch and the cause", records)
			}
		})
	}
}

func TestFollowTriesADialAShortageRefusedAgainAfterItsBackoff(t *testing.T) {
	// Arrange
	w := newWorld(t, &scripted{openErr: syscall.ENFILE}, standing("a"))

	// Act
	stop := w.follow()
	waited := w.clock.NextAsked()
	w.clock.Advance(waited)
	<-w.opened
	<-w.opened
	err := stop()

	// Assert
	if err != nil || waited != hostshortage.Backoff(1) {
		t.Fatalf("Follow = %v after a wait of %v, want nil and the shortage's backoff", err, waited)
	}
	if got := w.recorded(); !slices.Equal(got, []string{dlog.LevelError, dlog.LevelInfo}) {
		t.Fatalf("records at %q, want the refusal and the recovery", got)
	}
}

func TestFollowEndsWithItsContextDuringAShortagesWait(t *testing.T) {
	// Arrange
	w := newWorld(t, &scripted{openErr: syscall.ENFILE})

	// Act
	stop := w.follow()
	w.clock.NextAsked()
	err := stop()

	// Assert
	if err != nil {
		t.Fatalf("Follow = %v, want nil once its context ends", err)
	}
}

func TestAMessageThatDoesNotServeTheWatchIsTakenAndLeavesItUnserved(t *testing.T) {
	// Arrange: the connection hands over one message, which does not serve it.
	w := newWorld(t, &scripted{msgs: []message{"other"}, err: errNoSocket})
	w.watch.Serves = func(m *message) bool { return *m == "opened" }

	// Act
	err := w.watch.Follow(context.Background())

	// Assert
	if !errors.Is(err, errUnavailable) || w.told[0] != "other" {
		t.Fatalf("Follow = %v having told %q, want the message taken and the watch unserved", err, w.told)
	}
}

func TestAConnectionUnservedForTheFirstBoundIsRecordedOnceAndKept(t *testing.T) {
	// Arrange
	unserved := standing()
	w := newWorld(t, unserved)
	w.watch.FirstBound = FirstBound

	// Act
	stop := w.follow()
	<-w.opened
	w.clock.Advance(w.clock.NextAsked())
	records := dlog.FilterRecords(w.log.Records(), dlog.RecordQuery{Operation: testOp})
	kept := unserved.ctx.Err() == nil
	err := stop()

	// Assert
	if len(records) != 1 || records[0].Level != dlog.LevelError || records[0].Context["bound"] != FirstBound.String() || records[0].Context["watch"] != w.watch.Name {
		t.Fatalf("records = %+v, want one ERROR naming the watch and the bound", records)
	}
	if err != nil || !kept {
		t.Fatalf("Follow = %v, connection kept = %v; want it kept until the context ends", err, kept)
	}
}

func TestTheFirstBoundIsLetGo(t *testing.T) {
	tests := []struct {
		name       string
		connection *scripted
	}{
		{name: "once the service serves the watch", connection: standing("a")},
		{name: "once the connection ends unserved", connection: standing()},
		{name: "once the watch cannot be opened", connection: &scripted{openErr: errNoSocket}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			w := newWorld(t, tt.connection)
			w.watch.FirstBound = FirstBound

			// Act
			stop := w.follow()
			<-w.opened
			_ = stop()

			// Assert
			if armed := w.clock.Armed(); len(armed) != 0 {
				t.Fatalf("%v is still armed, want the bound let go", armed)
			}
		})
	}
}

func TestTheServedWatchLetsItsBoundGoBeforeItEnds(t *testing.T) {
	// Arrange: the message taken says what is armed as it is taken.
	w := newWorld(t, standing("a"))
	w.watch.FirstBound = FirstBound
	armed := make(chan []time.Duration, 1)
	w.watch.Take = func(*message) { armed <- w.clock.Armed() }

	// Act
	stop := w.follow()
	got := <-armed
	_ = stop()

	// Assert
	if len(got) != 0 {
		t.Fatalf("%v is armed on a served watch, want nothing", got)
	}
}

func TestOpeningAsksWithAnEmptyRequestAndPassesAFailureOn(t *testing.T) {
	// Arrange
	type request struct{ field int }
	var asked *request
	open := Opening(func(_ context.Context, req *connect.Request[request]) (*connect.ServerStreamForClient[message], error) {
		asked = req.Msg
		return nil, errNoSocket
	})

	// Act
	stream, err := open(context.Background())

	// Assert: a nil stream of the interface's own, never a typed nil.
	if asked == nil || *asked != (request{}) || stream != nil || !errors.Is(err, errNoSocket) {
		t.Fatalf("Opening asked %+v and answered %v, %v; want an empty request, no stream and the failure", asked, stream, err)
	}
}
