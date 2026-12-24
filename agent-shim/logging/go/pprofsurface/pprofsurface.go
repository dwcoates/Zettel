// Package pprofsurface is the OPT-IN, LOCAL-ONLY Go profiling surface of the
// store and of the sidecar.
//
// There is deliberately no always-on listener. A profiling endpoint exposes
// goroutine stacks, command lines and heap contents, so it exists only when an
// operator asked for it by name, and only on a surface nothing off this machine
// can reach: a unix domain socket, or an explicitly loopback TCP address.
// Anything else — a wildcard bind, a routable host — is refused at construction
// rather than served and hoped about.
package pprofsurface

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"strings"
	"sync"
	"time"

	"zettel/logging/singletonsocket"
)

// Path is the mount point every profile hangs off, matching net/http/pprof's
// own convention so `go tool pprof` URLs need no translation.
const Path = "/debug/pprof/"

// loopbackHosts are the only TCP hosts a profiling listener may bind. A
// wildcard bind (an empty host, "0.0.0.0", "::") is NOT among them: it would
// publish the process's stacks and heap to the network.
var loopbackHosts = map[string]bool{"127.0.0.1": true, "::1": true, "localhost": true}

// Surface is a running profiling listener.
type Surface struct {
	network  string
	address  string
	listener net.Listener
	server   *http.Server
	// served is CLOSED once this surface has answered its first request. A
	// closed channel is readable forever, so a caller waiting on it cannot
	// miss the signal — which is what lets a doomed boot hold the surface open
	// until it has actually been profiled rather than for a hopeful interval.
	served     chan struct{}
	servedOnce sync.Once
	// answering holds each connection whose request a handler has finished
	// and whose response may still be on its way to the socket.
	answering sync.Map
}

// Open binds the profiling surface described by addr.
//
// An empty addr returns (nil, nil): the capability is off, which is not an
// error and is the default. An addr containing a path separator is a unix
// domain socket path; anything else is a TCP address whose host must be
// loopback.
func Open(addr string) (*Surface, error) {
	if addr == "" {
		return nil, nil
	}
	if strings.ContainsRune(addr, os.PathSeparator) {
		return openUnix(addr)
	}
	return openTCP(addr)
}

func openUnix(path string) (*Surface, error) {
	// A LEFTOVER SOCKET IS RECLAIMED; ANYTHING ELSE IS REFUSED. A previous
	// process that died holding this path leaves a stale socket which would
	// otherwise make the capability permanently unusable — but unlinking
	// whatever happens to be at an operator-supplied path is how a profiling
	// knob deletes somebody's file, so the mode is proved first
	// (singletonsocket.ListenReclaiming).
	listener, res, err := singletonsocket.ListenReclaiming(path)
	if err != nil {
		return nil, fmt.Errorf("pprofsurface: bind socket %q: %w", path, err)
	}
	return newSurface("unix", res.Path, listener), nil
}

func openTCP(addr string) (*Surface, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("pprofsurface: %q is neither a socket path nor a host:port address: %w", addr, err)
	}
	if !loopbackHosts[host] {
		return nil, fmt.Errorf("pprofsurface: refusing to serve profiles on non-loopback host %q (use 127.0.0.1, ::1, or a unix socket path); a profiling endpoint exposes goroutine stacks, the command line and heap contents", host)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort(host, port))
	if err != nil {
		return nil, fmt.Errorf("pprofsurface: listen on %q: %w", addr, err)
	}
	return newSurface("tcp", listener.Addr().String(), listener), nil
}

func newSurface(network, address string, listener net.Listener) *Surface {
	s := &Surface{
		network:  network,
		address:  address,
		listener: listener,
		served:   make(chan struct{}),
	}
	// A private mux, never http.DefaultServeMux: importing net/http/pprof
	// registers on the default mux as a side effect, and a process that
	// serves anything else off that mux would publish profiles it never
	// mounted.
	s.server = &http.Server{
		Handler:           s.recordAnswering(Handler()),
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext:       func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) },
		ConnState:         s.recordServed,
	}
	return s
}

// connKey is the request context's key for its connection.
type connKey struct{}

// recordAnswering marks a request's connection once its handler finished.
func (s *Surface) recordAnswering(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
		s.answering.Store(r.Context().Value(connKey{}), nil)
	})
}

// recordServed closes the served channel after the first answered request.
//
// THE CONNECTION SAYS WHEN, NOT THE HANDLER: net/http writes the end of a
// response only after its handler returned, and then moves the connection to
// idle or closes it. A process that exits on Served closes every connection,
// so a signal at the handler's return cut the very profile it waited for.
func (s *Surface) recordServed(c net.Conn, state http.ConnState) {
	if state != http.StateIdle && state != http.StateClosed {
		return
	}
	if _, answered := s.answering.LoadAndDelete(c); answered {
		s.servedOnce.Do(func() { close(s.served) })
	}
}

// Served is closed once the surface has answered a request, its whole response
// written. An unopened
// surface never serves anything, so it reports a channel that never closes.
func (s *Surface) Served() <-chan struct{} {
	if s == nil {
		return nil
	}
	return s.served
}

// Handler is the profiling mux: index, cmdline, profile, symbol and trace, plus
// the named runtime profiles the index links to.
func Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(Path, pprof.Index)
	mux.HandleFunc(Path+"cmdline", pprof.Cmdline)
	mux.HandleFunc(Path+"profile", pprof.Profile)
	mux.HandleFunc(Path+"symbol", pprof.Symbol)
	mux.HandleFunc(Path+"trace", pprof.Trace)
	return mux
}

// Network is "unix" or "tcp".
func (s *Surface) Network() string { return s.network }

// Address is the resolved socket path or host:port. For a TCP surface bound on
// port 0 this is the port the kernel actually chose, which is what makes the
// startup record it is logged in usable.
func (s *Surface) Address() string { return s.address }

// URL is the base a `go tool pprof` invocation targets. A unix surface has no
// URL form, so it reports the socket path its client must dial instead.
func (s *Surface) URL() string {
	if s.network == "unix" {
		return "unix://" + s.address + Path
	}
	return "http://" + s.address + Path
}

// Serve runs the listener until Close. It returns the serve error, which is
// http.ErrServerClosed after an ordinary Close.
func (s *Surface) Serve() error {
	if s == nil {
		return errors.New("pprofsurface: Serve called on an unopened surface")
	}
	return s.server.Serve(s.listener)
}

// Close stops the listener and removes a unix socket it created.
func (s *Surface) Close() error {
	if s == nil {
		return nil
	}
	err := s.server.Close()
	if s.network == "unix" {
		if removeErr := os.Remove(s.address); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(err, fmt.Errorf("pprofsurface: remove socket %q: %w", s.address, removeErr))
		}
	}
	return err
}
