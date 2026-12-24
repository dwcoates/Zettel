package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"sync"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
)

// guardBound bounds a wait on a fake holder in these tests: a guard against a
// hang, never a wait, since every fake ends its stream at once when asked.
const guardBound = 5 * time.Second

// testSharedOpts is a SharedAccept's options for a test that is not about
// the hand-back: one that takes the connection and answers nothing.
func testSharedOpts(log dlog.Logger) SharedOpts {
	return SharedOpts{HandBack: func(*os.File) error { return nil }, EndBound: guardBound, Log: log}
}

// sharedPair answers a listener standing for the holder's shared socket and a
// second copy of it, as a successor would take it: two listeners on one
// socket.
func sharedPair(t *testing.T) (net.Listener, net.Listener) {
	t.Helper()
	first, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f, err := first.(*net.TCPListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	second, err := net.FileListener(f)
	if err != nil {
		t.Fatal(err)
	}
	return first, second
}

func dialTCP(t *testing.T, addr net.Addr) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr.String())
	if err != nil {
		t.Fatalf("dial %s: %v", addr, err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestSharedAcceptAcceptsOnBothListeners(t *testing.T) {
	// Arrange
	private, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	shared, successorCopy := sharedPair(t)
	defer successorCopy.Close()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	if err := l.AddShared(shared, newFakeReturned(), testSharedOpts(dlog.NewTestLogger())); err != nil {
		t.Fatalf("AddShared: %v", err)
	}
	defer l.Close()

	// Act
	dialTCP(t, private.Addr())
	dialTCP(t, shared.Addr())
	first, err1 := l.Accept()
	second, err2 := l.Accept()

	// Assert
	if err1 != nil || err2 != nil {
		t.Fatalf("Accept = %v, %v; want both connections", err1, err2)
	}
	first.Close()
	second.Close()
}

// failingFirst is a listener whose first TIMES accepts fail with ERR, as the
// host's file table being full for a moment makes them. Its one pump alone
// calls Accept.
type failingFirst struct {
	net.Listener
	err   error
	times int
}

func (l *failingFirst) Accept() (net.Conn, error) {
	if l.times > 0 {
		l.times--
		return nil, l.err
	}
	return l.Listener.Accept()
}

// TestEachListenerOutlivesAFailedAccept pins the outage of 2026-12-23: one
// accept failed on a full file table, and the shared address was never
// accepted on again while the private one went on.
func TestEachListenerOutlivesAFailedAccept(t *testing.T) {
	tests := []struct {
		name         string
		errno        syscall.Errno
		times        int
		privateFails bool
		dialsShared  bool
	}{
		{name: "the shared listener, the host out of descriptors", errno: syscall.ENFILE, times: 1, dialsShared: true},
		{name: "the shared listener, the process out of descriptors", errno: syscall.EMFILE, times: 1, dialsShared: true},
		{name: "the shared listener, failing several times running", errno: syscall.ENFILE, times: 3, dialsShared: true},
		{name: "the private listener, the host out of descriptors", errno: syscall.ENFILE, times: 1, privateFails: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			private, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			shared, successorCopy := sharedPair(t)
			defer successorCopy.Close()
			full := acceptError(tt.errno)
			addr := private.Addr()
			if tt.dialsShared {
				addr, shared = shared.Addr(), &failingFirst{Listener: shared, err: full, times: tt.times}
			}
			if tt.privateFails {
				private = &failingFirst{Listener: private, err: full, times: tt.times}
			}
			log := dlog.NewTestLogger()
			l := NewSharedAccept(private, log)
			if err := l.AddShared(shared, newFakeReturned(), testSharedOpts(log)); err != nil {
				t.Fatalf("AddShared: %v", err)
			}
			defer l.Close()

			// Act
			dialTCP(t, addr)
			got := acceptWithin(t, l)

			// Assert
			if got.err != nil {
				t.Fatalf("Accept = %v, want the connect made after the failure", got.err)
			}
			got.conn.Close()
			var recorded int
			for _, r := range log.Records() {
				if r.Level == dlog.LevelError && r.Operation == "daemon.server.accept" {
					recorded++
					if r.Context["addr"] != addr.String() {
						t.Errorf("the record names %v, want the listener that failed, %s", r.Context["addr"], addr)
					}
				}
			}
			if recorded != tt.times {
				t.Errorf("%d records of failed accepts, want one for each of the %d", recorded, tt.times)
			}
		})
	}
}

// acceptWithin answers L's next Accept, failing the test if it hangs.
func acceptWithin(t *testing.T, l net.Listener) acceptResult {
	t.Helper()
	accepted := make(chan acceptResult, 1)
	go func() {
		conn, err := l.Accept()
		accepted <- acceptResult{conn: conn, err: err}
	}()
	select {
	case r := <-accepted:
		return r
	case <-time.After(guardBound):
		t.Fatal("Accept answered nothing")
		return acceptResult{}
	}
}

// TestAListenerLostForGoodEndsTheServe pins that a failure no retry can mend is
// recorded and ends the HTTP server's Serve, and the daemon with it, rather
// than leaving the daemon up with one listener gone.
func TestAListenerLostForGoodEndsTheServe(t *testing.T) {
	for _, tc := range []struct {
		name  string
		errno syscall.Errno
	}{
		{name: "a failure of the listener itself", errno: syscall.EINVAL},
		{name: "a failure net/http would retry by itself", errno: syscall.ETIMEDOUT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			private, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			shared, successorCopy := sharedPair(t)
			defer successorCopy.Close()
			log := dlog.NewTestLogger()
			l := NewSharedAccept(private, log)
			defer l.Close()
			lost := &failingFirst{Listener: shared, err: acceptError(tc.errno), times: 1}
			if err := l.AddShared(lost, newFakeReturned(), testSharedOpts(log)); err != nil {
				t.Fatalf("AddShared: %v", err)
			}
			srv := &http.Server{}
			served := make(chan error, 1)

			// Act
			go func() { served <- srv.Serve(l) }()

			// Assert
			select {
			case err := <-served:
				if !errors.Is(err, tc.errno) {
					t.Fatalf("Serve = %v, want the listener's own failure", err)
				}
			case <-time.After(guardBound):
				t.Fatal("Serve went on with one of its listeners gone for good")
			}
			records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Message: "the listener stopped accepting connections"})
			if len(records) != 1 || records[0].Level != dlog.LevelError {
				t.Fatalf("records = %+v, want one ERROR for the lost listener", records)
			}
		})
	}
}

// alwaysFull is a listener every accept on which fails with ENFILE, until it
// is closed; failed is closed at its first failure.
type alwaysFull struct {
	net.Listener
	once   sync.Once
	failed chan struct{}
}

func (l *alwaysFull) Accept() (net.Conn, error) {
	l.once.Do(func() { close(l.failed) })
	return nil, acceptError(syscall.ENFILE)
}

// TestAStopEndsASharedListenerThatKeepsFailing pins that the handover's stop
// still ends the shared accept loop while the host is out of descriptors: the
// private listener goes on, and Close joins the stopped pump.
func TestAStopEndsASharedListenerThatKeepsFailing(t *testing.T) {
	// Arrange
	private, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	shared, successorCopy := sharedPair(t)
	defer successorCopy.Close()
	full := &alwaysFull{Listener: shared, failed: make(chan struct{})}
	log := dlog.NewTestLogger()
	l := NewSharedAccept(private, log)
	if err := l.AddShared(full, newFakeReturned(), testSharedOpts(log)); err != nil {
		t.Fatalf("AddShared: %v", err)
	}
	select {
	case <-full.failed:
	case <-time.After(guardBound):
		t.Fatal("the shared listener was never accepted on")
	}

	// Act
	stopErr := l.StopShared()
	dialTCP(t, private.Addr())
	got := acceptWithin(t, l)
	closed := make(chan error, 1)
	go func() { closed <- l.Close() }()

	// Assert
	if stopErr != nil {
		t.Fatalf("StopShared: %v", stopErr)
	}
	if got.err != nil {
		t.Fatalf("Accept after the stop = %v, want the private listener's connection", got.err)
	}
	got.conn.Close()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close: %v", err)
		}
	case <-time.After(guardBound):
		t.Fatal("Close never joined the stopped listener's pump")
	}
}

func TestAStoppedSharedListenerLeavesItsConnectsToTheNextDaemon(t *testing.T) {
	// Arrange
	private, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	shared, successorCopy := sharedPair(t)
	defer successorCopy.Close()
	sharedAddr := shared.Addr()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	if err := l.AddShared(shared, newFakeReturned(), testSharedOpts(dlog.NewTestLogger())); err != nil {
		t.Fatalf("AddShared: %v", err)
	}
	defer l.Close()

	// Act
	stopErr := l.StopShared()
	dialTCP(t, sharedAddr)
	conn, acceptErr := successorCopy.Accept()
	dialTCP(t, private.Addr())
	own, ownErr := l.Accept()

	// Assert: the next daemon accepted the shared connect, and this one still
	// accepts on its private listener.
	if stopErr != nil {
		t.Fatalf("StopShared: %v", stopErr)
	}
	if acceptErr != nil {
		t.Fatalf("the next daemon's accept = %v, want the queued connect", acceptErr)
	}
	conn.Close()
	if ownErr != nil {
		t.Fatalf("the private accept after the stop = %v, want it served", ownErr)
	}
	own.Close()
}

// TestAStoppedSharedListenerNeverAcceptsAgain pins that the accept right on
// the shared address, once given up, is never taken back: an AddShared after
// StopShared adds nothing and starts no accept loop, while one before it
// still serves.
func TestAStoppedSharedListenerNeverAcceptsAgain(t *testing.T) {
	cases := []struct {
		name      string
		stopFirst bool
		wantErr   error
	}{
		{name: "an add before the stop accepts on the shared listener"},
		{name: "an add after the stop is refused and adds nothing", stopFirst: true, wantErr: ErrSharedStopped},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			private, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			shared, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			defer shared.Close()
			l := NewSharedAccept(private, dlog.NewTestLogger())
			defer l.Close()
			if tc.stopFirst {
				if err := l.StopShared(); err != nil {
					t.Fatalf("StopShared: %v", err)
				}
			}

			// Act
			addErr := l.AddShared(shared, newFakeReturned(), testSharedOpts(dlog.NewTestLogger()))

			// Assert
			if !errors.Is(addErr, tc.wantErr) || (tc.wantErr == nil && addErr != nil) {
				t.Fatalf("AddShared = %v, want %v", addErr, tc.wantErr)
			}
			l.mu.Lock()
			added := l.shared != nil || l.returned != nil
			l.mu.Unlock()
			if added == tc.stopFirst {
				t.Fatalf("shared listener added = %v after a stop first = %v", added, tc.stopFirst)
			}
			if tc.stopFirst {
				return
			}
			dialTCP(t, shared.Addr())
			conn, err := l.Accept()
			if err != nil {
				t.Fatalf("Accept on the added shared listener = %v", err)
			}
			conn.Close()
		})
	}
}

// TestAStopRacingAnAddLeavesNoSharedAccept pins that the add and the stop
// are one critical section: whichever wins, no shared listener is left
// accepting once both returned. The add either landed first, and the stop
// closed it, or was refused.
func TestAStopRacingAnAddLeavesNoSharedAccept(t *testing.T) {
	for round := 0; round < 32; round++ {
		// Arrange
		private, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		shared, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		l := NewSharedAccept(private, dlog.NewTestLogger())
		start := make(chan struct{})
		var wg sync.WaitGroup
		var addErr, stopErr error
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			addErr = l.AddShared(shared, newFakeReturned(), testSharedOpts(dlog.NewTestLogger()))
		}()
		go func() { defer wg.Done(); <-start; stopErr = l.StopShared() }()

		// Act
		close(start)
		wg.Wait()

		// Assert
		if stopErr != nil {
			t.Fatalf("round %d: StopShared = %v", round, stopErr)
		}
		switch {
		case addErr == nil:
			// The add won: the stop must have closed the listener it added
			// (a deadline set on an open listener succeeds; on a closed one
			// it answers net.ErrClosed, without blocking either way).
			if err := shared.(*net.TCPListener).SetDeadline(time.Now()); !errors.Is(err, net.ErrClosed) {
				t.Fatalf("round %d: the added shared listener is still open after the stop (SetDeadline = %v)", round, err)
			}
		case errors.Is(addErr, ErrSharedStopped):
			l.mu.Lock()
			added := l.shared != nil
			l.mu.Unlock()
			if added {
				t.Fatalf("round %d: a refused add left a shared listener", round)
			}
			shared.Close()
		default:
			t.Fatalf("round %d: AddShared = %v, want nil or ErrSharedStopped", round, addErr)
		}
		l.Close()
	}
}

func TestSharedAcceptClosesBoth(t *testing.T) {
	// Arrange
	private, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := NewSharedAccept(private, dlog.NewTestLogger())

	// Act
	closeErr := l.Close()
	_, acceptErr := l.Accept()

	// Assert
	if closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	if !errors.Is(acceptErr, net.ErrClosed) {
		t.Fatalf("Accept after Close = %v, want net.ErrClosed", acceptErr)
	}
	if l.StopShared() != nil {
		t.Fatal("StopShared with no shared listener must be a no-op")
	}
}

// fakeReturned is a holder's accept stream the test feeds: Next answers each
// connection put on conns, then io.EOF once the stream is stopped.
type fakeReturned struct {
	conns chan net.Conn
	stop  chan struct{}
	once  sync.Once
}

func newFakeReturned() *fakeReturned {
	return &fakeReturned{conns: make(chan net.Conn, 4), stop: make(chan struct{})}
}

func (f *fakeReturned) Next() (net.Conn, error) {
	select {
	case c := <-f.conns:
		return c, nil
	case <-f.stop:
		return nil, io.EOF
	}
}

func (f *fakeReturned) Stop() error { f.once.Do(func() { close(f.stop) }); return nil }

func (f *fakeReturned) Close() error { return f.Stop() }

func TestCloseJoinsThePumpReturnedBeforeItReturns(t *testing.T) {
	// Arrange
	private, shared := sharedPair(t)
	log := dlog.NewTestLogger()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	if err := l.AddShared(shared, newFakeReturned(), testSharedOpts(log)); err != nil {
		t.Fatal(err)
	}

	// Act
	closeErr := l.Close()
	// Everything the pump records is in the log by now, so the run log can
	// close right after Close without refusing a late write.
	records := dlog.FilterRecords(log.Records(), dlog.RecordQuery{Message: "the holder ended its stream of handed-back connections"})

	// Assert
	if closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	if len(records) != 1 {
		t.Fatalf("the pump's stream-end records when Close returned = %d, want 1: Close must join the pump", len(records))
	}
}

// heldReturned is a holder's stream whose end the test releases by hand:
// Next blocks until release is closed, or until Close, and Stop records
// that it was asked.
type heldReturned struct {
	release chan struct{}
	closed  chan struct{}
	stopped chan struct{}
	once    sync.Once
}

func newHeldReturned() *heldReturned {
	return &heldReturned{release: make(chan struct{}), closed: make(chan struct{}), stopped: make(chan struct{})}
}

func (h *heldReturned) Next() (net.Conn, error) {
	select {
	case <-h.release:
		return nil, io.EOF
	case <-h.closed:
		return nil, net.ErrClosed
	}
}

func (h *heldReturned) Stop() error { h.once.Do(func() { close(h.stopped) }); return nil }

func (h *heldReturned) Close() error {
	select {
	case <-h.closed:
	default:
		close(h.closed)
	}
	return nil
}

func TestStopSharedReturnsOnceTheHolderEndedTheStream(t *testing.T) {
	// Arrange: a holder that has not yet ended the stream it was asked to
	// stop.
	private, shared := sharedPair(t)
	returned := newHeldReturned()
	log := dlog.NewTestLogger()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	if err := l.AddShared(shared, returned, testSharedOpts(log)); err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// Act
	stopped := make(chan error, 1)
	go func() { stopped <- l.StopShared() }()
	<-returned.stopped
	select {
	case err := <-stopped:
		t.Fatalf("StopShared returned %v before the holder ended the stream", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(returned.release)

	// Assert: the stop returns once the pump read the end, and says so.
	select {
	case err := <-stopped:
		if err != nil {
			t.Fatalf("StopShared: %v", err)
		}
	case <-time.After(guardBound):
		t.Fatal("StopShared did not return after the holder ended the stream")
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Message: "the holder ended this daemon's accept stream once asked to stop"}); !ok {
		t.Fatalf("records = %+v, want the stream's end recorded with its wait", log.Records())
	}
}

func TestStopSharedReportsAHolderThatNeverEndsTheStream(t *testing.T) {
	// Arrange: a holder that never ends the stream.
	private, shared := sharedPair(t)
	returned := newHeldReturned()
	log := dlog.NewTestLogger()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	opts := testSharedOpts(log)
	opts.EndBound = 20 * time.Millisecond
	if err := l.AddShared(shared, returned, opts); err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	// Act
	err := l.StopShared()

	// Assert: the stop returns at the bound, and the bound's run-out is an
	// ERROR.
	if err != nil {
		t.Fatalf("StopShared: %v", err)
	}
	r, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error", Operation: "daemon.server.returned"})
	if !ok || r.Context["bound_ms"] != int64(20) {
		t.Fatalf("records = %+v, want the bound's run-out at ERROR naming the bound", log.Records())
	}
}

func TestAConnectionThePumpHoldsAtTheCloseIsHandedBack(t *testing.T) {
	// Arrange: the holder handed a connection over, and nothing accepts it
	// here any more.
	private, shared := sharedPair(t)
	returned := newFakeReturned()
	log := dlog.NewTestLogger()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	handedBack := make(chan net.Conn, 1)
	opts := testSharedOpts(log)
	opts.HandBack = func(file *os.File) error {
		conn, err := net.FileConn(file)
		if err != nil {
			return err
		}
		handedBack <- conn
		return nil
	}
	if err := l.AddShared(shared, returned, opts); err != nil {
		t.Fatal(err)
	}
	client, handed := tcpPair(t)
	returned.conns <- handed
	// The pump records a connection as it takes it, before it offers it to
	// Accept.
	taken, cancel := context.WithTimeout(context.Background(), guardBound)
	defer cancel()
	if _, err := log.Await(taken, dlog.RecordQuery{Level: "info", Message: "a connection a departing daemon handed back reached this daemon from the holder"}); err != nil {
		t.Fatalf("the pump never took the connection: %v", err)
	}

	// Act: the pump has the connection and no Accept takes it; the close
	// finds it held.
	closeErr := l.Close()

	// Assert: the holder got it back, with the client's call still unread.
	if closeErr != nil {
		t.Fatalf("Close: %v", closeErr)
	}
	select {
	case next := <-handedBack:
		defer next.Close()
		callReaches(t, client, next)
	default:
		t.Fatalf("the connection held at the close was not handed back; records = %+v", log.Records())
	}
	if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Message: "a connection held when the accept closed was handed back to the holder, for the daemon accepting next"}); !ok {
		t.Fatalf("records = %+v, want the hand-back at the close recorded", log.Records())
	}
	// The close released the pump before it awaited the stream's end, so
	// the wait never ran out.
	if r, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "error"}); ok {
		t.Fatalf("record = %+v, want no ERROR: the pump only needed releasing", r)
	}
}

func TestHandBackAtCloseRecordsEachOutcome(t *testing.T) {
	giveErr := errors.New("the holder is gone")
	cases := []struct {
		name      string
		conn      func(t *testing.T) (client, held net.Conn)
		give      func(*os.File) error
		wantLevel string
		wantMsg   string
	}{
		{name: "handed back", conn: sharedTCP, give: func(*os.File) error { return nil },
			wantLevel: "info", wantMsg: "a connection held when the accept closed was handed back to the holder, for the daemon accepting next"},
		{name: "the hand-back failed", conn: sharedTCP, give: func(*os.File) error { return giveErr },
			wantLevel: "error", wantMsg: "a connection held when the accept closed could not be handed back; it was closed with its call unread"},
		{name: "read from already", conn: func(t *testing.T) (net.Conn, net.Conn) {
			client, held := sharedTCP(t)
			if _, err := client.Write([]byte("x")); err != nil {
				t.Fatal(err)
			}
			if _, err := held.Read(make([]byte, 1)); err != nil {
				t.Fatal(err)
			}
			return client, held
		}, give: func(*os.File) error { return nil },
			wantLevel: "error", wantMsg: "a connection held when the accept closed was not unread, so it could not be handed back; it was closed"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			_, held := tc.conn(t)
			log := dlog.NewTestLogger()
			l := &SharedAccept{opts: SharedOpts{HandBack: tc.give, EndBound: guardBound, Log: log}}

			// Act
			l.handBackAtClose(held, log)

			// Assert
			if _, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: tc.wantLevel, Message: tc.wantMsg}); !ok {
				t.Fatalf("records = %+v, want %s %q", log.Records(), tc.wantLevel, tc.wantMsg)
			}
		})
	}
}

// sharedTCP answers a client and the shared connection the daemon took for it.
func sharedTCP(t *testing.T) (client, held net.Conn) {
	t.Helper()
	client, server := tcpPair(t)
	return client, newSharedConn(server)
}

func TestAHandedBackConnectionReceivedIsRecorded(t *testing.T) {
	// Arrange
	private, shared := sharedPair(t)
	returned := newFakeReturned()
	log := dlog.NewTestLogger()
	l := NewSharedAccept(private, dlog.NewTestLogger())
	if err := l.AddShared(shared, returned, testSharedOpts(log)); err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	client, handed := tcpPair(t)
	defer client.Close()

	// Act
	returned.conns <- handed
	conn, err := l.Accept()

	// Assert
	if err != nil {
		t.Fatalf("Accept: %v", err)
	}
	defer conn.Close()
	r, ok := dlog.FindRecord(log.Records(), dlog.RecordQuery{Level: "info", Message: "a connection a departing daemon handed back reached this daemon from the holder"})
	if !ok || r.Context["remote"] != client.LocalAddr().String() {
		t.Fatalf("records = %+v, want the connection's arrival recorded with the client's address", log.Records())
	}
}

func TestSharedOptsRequireEveryField(t *testing.T) {
	cases := []struct {
		name string
		opts SharedOpts
	}{
		{name: "no hand-back", opts: SharedOpts{EndBound: guardBound, Log: dlog.NewTestLogger()}},
		{name: "no bound", opts: SharedOpts{HandBack: func(*os.File) error { return nil }, Log: dlog.NewTestLogger()}},
		{name: "no log", opts: SharedOpts{HandBack: func(*os.File) error { return nil }, EndBound: guardBound}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			private, shared := sharedPair(t)
			defer shared.Close()
			l := NewSharedAccept(private, dlog.NewTestLogger())
			defer l.Close()

			// Act
			defer func() {
				// Assert
				if recover() == nil {
					t.Fatal("AddShared accepted options with a field missing, want a panic")
				}
			}()
			_ = l.AddShared(shared, newFakeReturned(), tc.opts)
		})
	}
}
