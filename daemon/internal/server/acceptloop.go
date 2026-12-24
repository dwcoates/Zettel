package server

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"syscall"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/hostshortage"
	"zettel/logging/clock"
	"zettel/logging/shortage"
)

// RetryAccept wraps a listener so a TRANSIENT accept failure is reported at
// ERROR and retried with capped backoff (hostshortage.Backoff), and anything
// else ends the loop.
//
// NOT A THROTTLE ON HEALTHY TRAFFIC: nothing waits here unless Accept has
// actually failed. What the wait covers is the one condition that produces a
// storm of them — the process is out of file descriptors — where retrying at
// full speed spins a core and writes a record per attempt without making a
// descriptor available.
//
// THE LOOP MUST NEVER END QUIETLY. `http.Server.Serve` returns on an accept
// error it does not itself consider temporary, and the daemon's only caller
// then returns that error and the process exits — which is the correct
// outcome, because Emacs respawns a daemon that exited and cannot tell a
// listening-but-dead one from a healthy one. What was missing is the RECORD: a
// serve loop that ended on EMFILE, or a listener closed underneath the process,
// left nothing in the run log to say so.
//
// Descriptor exhaustion is the transient case and it is the one that matters
// here: a per-workspace log sink, a shim socket, a watch stream and a store
// connection all hold descriptors, and a leak in any of them surfaces as EMFILE
// at Accept — on the one path whose failure stops the daemon answering anything
// at all.
//
// A TERMINAL FAILURE IS ANSWERED WRAPPED, so it is no net.Error. `http.Server`
// retries by itself any net.Error that says it is Temporary, and ETIMEDOUT says
// so; Serve would then go on with SharedAccept's other listener while this one
// is gone for good.
//
// CLOSE ENDS A WAIT UNDER WAY. SharedAccept joins the pump calling Accept when
// it closes, so a wait that ran on would hold the daemon's exit for up to
// hostshortage.BackoffCeiling.
func RetryAccept(inner net.Listener, log dlog.Logger) net.Listener {
	return &retryAccept{Listener: inner, log: log, after: clock.System{}.After, closed: make(chan struct{})}
}

// retryAccept is RetryAccept's listener.
type retryAccept struct {
	net.Listener
	log dlog.Logger
	// backoff is the current wait, and failures the transient failures it
	// grew from; an accepted connection resets both.
	backoff  time.Duration
	failures int
	// after is time.After, replaced by a test that holds the wait.
	after func(time.Duration) <-chan time.Time
	// closed is closed by Close, and ends the wait under way.
	closed    chan struct{}
	closeOnce sync.Once
}

// Close closes the listener and ends the wait before the next retry.
func (l *retryAccept) Close() error {
	l.closeOnce.Do(func() { close(l.closed) })
	return l.Listener.Close()
}

// ended records the orderly end of the accept loop, at DEBUG.
func (l *retryAccept) ended(attempt int) {
	l.log.Debug("daemon.server.accept", "the listener was closed; the accept loop is ending", dlog.Context{
		"addr":    addrText(l.Listener),
		"attempt": attempt,
	})
}

// Accept answers the next connection, retrying the failures that a later
// attempt can succeed at.
func (l *retryAccept) Accept() (net.Conn, error) {
	for attempt := 0; ; attempt++ {
		conn, err := l.Listener.Accept()
		if err == nil {
			l.backoff, l.failures = 0, 0
			return conn, nil
		}
		// THE DAEMON'S OWN EXIT CLOSES THIS LISTENER. `http.Server.Shutdown`
		// closes it before the process leaves, so net.ErrClosed here is the
		// orderly end of the loop and not a fault: reported at ERROR it would
		// put a record against every clean shutdown in the suite and in
		// production. It is still RETURNED, because Serve must end.
		if errors.Is(err, net.ErrClosed) {
			l.ended(attempt)
			return nil, err
		}
		if !transientAcceptError(err) {
			l.log.Error("daemon.server.accept", "the listener stopped accepting connections", dlog.Context{
				"addr":    addrText(l.Listener),
				"attempt": attempt,
				"error":   err.Error(),
			})
			return nil, fmt.Errorf("the listener stopped accepting connections: %w", err)
		}
		l.failures++
		l.backoff = hostshortage.Backoff(l.failures)
		l.log.Error("daemon.server.accept", "a connection could not be accepted; retrying", dlog.Context{
			"addr":       addrText(l.Listener),
			"attempt":    attempt,
			"backoff_ms": l.backoff.Milliseconds(),
			"error":      err.Error(),
		})
		select {
		case <-l.after(l.backoff):
		case <-l.closed:
			l.ended(attempt)
			return nil, net.ErrClosed
		}
	}
}

// transientAcceptError reports whether a later Accept can succeed where this
// one failed.
//
// Each of these says the kernel could not hand over THIS connection, never
// that the listener is gone:
//
//   - a host shortage (shortage.Is): no descriptor or socket memory.
//   - ECONNABORTED, ECONNRESET: the peer left between the SYN and the accept.
//   - EINTR: a signal landed in the syscall.
//   - EAGAIN: the runtime's poller was woken with nothing ready.
func transientAcceptError(err error) bool {
	if shortage.Is(err) {
		return true
	}
	for _, errno := range []syscall.Errno{
		syscall.ECONNABORTED, syscall.ECONNRESET,
		syscall.EINTR, syscall.EAGAIN,
	} {
		if errors.Is(err, errno) {
			return true
		}
	}
	return false
}

// addrText names a listener's address for a record, and says so when it has
// none rather than panicking inside the error path.
func addrText(l net.Listener) string {
	if l == nil {
		return ""
	}
	addr := l.Addr()
	if addr == nil {
		return ""
	}
	return addr.String()
}
