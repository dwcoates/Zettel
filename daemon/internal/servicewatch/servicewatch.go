// Package servicewatch is the daemon's one way to follow the standing watch of
// an auxiliary service of Zettel's (the persistent wifi, the news digest, the
// login and the chess board services).
//
// THE FOLLOW IS CONNECTION-SCOPED. Each connection begins with the service's
// current standing, so a service that restarted is read again from its first
// message. A service's socket is owned by a socket holder, so a connection made
// while the service restarts queues until the next one accepts, and there is no
// start-up ordering and no retry timer.
package servicewatch

import (
	"context"
	"fmt"
	"net/http"
	"time"

	"connectrpc.com/connect"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/logging/clock"
	"zettel/logging/shortage"
)

// FirstBound bounds the time from a new connection to a service's unix socket
// to the first message it serves. A connection made while the service starts
// queues on the held socket until the service has read its standing, so the
// expected time is that read plus the connection: the live daemon's own record
// of 205 readings of the machine's wifi standing (the `took_ms` of
// `daemon.persistentwifi.probe`, 2026-11-25 to 2026-11-26) had a median of 40ms,
// a 99th percentile of 159ms and a worst of 412ms, and a connection to a serving
// service took at worst 1.31ms over 300 fresh connections on 2026-11-26 under
// the test runner's CPU governor. Five times 413.3ms is 2.07s, rounded up to
// 2.1s. The news digest's first standing is one local SQLite read, so it takes
// the same bound. It bounds only the record: a connection that passes it is
// kept, waiting on the held socket.
const FirstBound = 2100 * time.Millisecond

// Stream is one open watch, as connect.ServerStreamForClient serves it.
type Stream[M any] interface {
	Receive() bool
	Msg() *M
	Err() error
	ResponseHeader() http.Header
	Close() error
}

// Opening answers the Open of a watch whose request says nothing.
func Opening[Req, M any](watch func(context.Context, *connect.Request[Req]) (*connect.ServerStreamForClient[M], error)) func(context.Context) (Stream[M], error) {
	return func(ctx context.Context) (Stream[M], error) {
		stream, err := watch(ctx, connect.NewRequest(new(Req)))
		if err != nil {
			return nil, err
		}
		return stream, nil
	}
}

// End is how one connection ended.
type End struct {
	// Served is whether the service served the watch.
	Served bool
	// Answered is whether the service answered at all: one that is shutting down
	// refuses the watch, and a dial that failed is no answer.
	Answered bool
	// Err is what ended the connection, nil for a stream that ended cleanly.
	Err error
}

// Reached is whether the connection reached the service.
func (e End) Reached() bool { return e.Served || e.Answered }

// Cause is what ended the connection, in words.
func (e End) Cause() string {
	if e.Err == nil {
		return "the stream ended cleanly"
	}
	return e.Err.Error()
}

// Watch is one service's standing watch. Every field is required unless it says
// otherwise.
type Watch[M any] struct {
	// Name names the watch in its records, as "the login service's flow watch".
	Name string
	// Open opens the watch on a connection that ends with the context it is
	// handed (Opening).
	Open func(context.Context) (Stream[M], error)
	// CloseIdle closes the idle connections Open's client holds, so the next
	// connection dials fresh: a connection that ended is never reused, since the
	// service behind it may be the one that is going away.
	CloseIdle func()
	// Serves is whether a message shows that the service serves the watch. Nil
	// is every message.
	Serves func(*M) bool
	// Take is handed every message, in order.
	Take func(*M)
	// Ended is told each connection's end before the next one is opened. Nil
	// tells nobody.
	Ended func(End)
	// FirstBound is how long a connection may go unserved before that is
	// recorded at ERROR, once. The connection is kept: the service may be
	// answering late, and its socket is held for it. Zero records nothing.
	FirstBound time.Duration
	// Unavailable is the error Follow's own wraps.
	Unavailable error
	// Clock times the bound and the waits of a shortage.
	Clock clock.Source
	// Log takes the records, under Operation.
	Log       dlog.Logger
	Operation string
}

// Follow follows the watch until ctx ends, and answers nil then.
//
// A connection that reached the service is followed by another at once. A
// service whose binary a deploy replaces ends every stream it serves, so the end
// of a served one is the designed handover and an INFO; one the service refused
// as it was shutting down is a DEBUG. A connection that never reached the
// service ends the follow with an error, since opening another at once would
// only spin, unless the host had no descriptor to dial with: that says nothing
// of the service, and the dial is tried again (hostshortage).
func (w Watch[M]) Follow(ctx context.Context) error {
	retry := hostshortage.NewRetry(w.Clock, w.Log, w.Operation, w.Name)
	for {
		end := w.connection(ctx, retry.Recovered)
		if ctx.Err() != nil {
			return nil
		}
		w.CloseIdle()
		if w.Ended != nil {
			w.Ended(end)
		}
		switch {
		case end.Served:
			w.Log.Info(w.Operation, "{watch} ended; it is reopened on a fresh connection",
				dlog.Context{"watch": w.Name, "cause": end.Cause()})
		case end.Answered:
			w.Log.Debug(w.Operation, "{watch} was refused; it is reopened on a fresh connection",
				dlog.Context{"watch": w.Name, "cause": end.Cause()})
		case shortage.Is(end.Err):
			if retry.Wait(ctx, end.Err) != nil {
				return nil
			}
		default:
			w.Log.Error(w.Operation, "{watch} ended before the service served it; it is not reopened",
				dlog.Context{"watch": w.Name, "cause": end.Cause()})
			return fmt.Errorf("%w: %s", w.Unavailable, end.Cause())
		}
	}
}

// connection runs one connection to its end, and calls onServed once the service
// serves it.
func (w Watch[M]) connection(ctx context.Context, onServed func()) (end End) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	letGo := w.boundFirst()
	defer func() {
		if !end.Served {
			letGo()
		}
	}()
	stream, err := w.Open(ctx)
	if err != nil {
		return End{Err: err}
	}
	defer func() { _ = stream.Close() }()
	for stream.Receive() {
		msg := stream.Msg()
		if !end.Served && (w.Serves == nil || w.Serves(msg)) {
			end.Served = true
			letGo()
			onServed()
		}
		w.Take(msg)
	}
	// A refusal from the service itself carries its headers; a dial that failed
	// has none.
	end.Answered, end.Err = len(stream.ResponseHeader()) > 0, stream.Err()
	return end
}

// boundFirst records a connection that goes unserved for FirstBound, and answers
// what lets the bound go, which is called once. A record under way is written
// before letGo returns, so it never follows the connection's end.
func (w Watch[M]) boundFirst() (letGo func()) {
	if w.FirstBound == 0 {
		return func() {}
	}
	recorded := make(chan struct{})
	bound := w.Clock.AfterFunc(w.FirstBound, func() {
		defer close(recorded)
		w.Log.Error(w.Operation, "{watch} was served nothing within {bound}; the daemon keeps waiting on the service's socket",
			dlog.Context{"watch": w.Name, "bound": w.FirstBound.String()})
	})
	return func() {
		if !bound.Stop() {
			<-recorded
		}
	}
}
