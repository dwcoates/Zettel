// Package h2cserver is the one way a service serves a Connect handler to the
// daemon over a unix socket: prior-knowledge HTTP/2 cleartext on a listener
// the caller hands it, with a drain that ends every standing stream.
//
// The h2c handler hijacks each connection, so the HTTP server's own Shutdown
// neither waits for a handler in flight nor tells it to stop. This server
// counts the handlers in flight and Shutdown waits for them within its
// context. It closes Draining first, so a streaming handler that watches
// Draining ends its stream and its caller reopens on the service that
// replaces this one.
//
// A handler's return is not its response delivered: the HTTP/2 server writes
// the response's last frame after it. So once the handlers are done, Shutdown
// has the HTTP/2 server send every connection a GOAWAY
// (http2.ConfigureServer), which it writes after every frame already queued,
// and waits until each connection has written one. It then closes the
// connections itself, because the HTTP/2 server holds a connection open a
// fixed second after its last stream.
package h2cserver

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/h2c"
)

// Admit decides whether an accepted connection is served. It answers the
// connection to serve (usually conn itself), a release called once when that
// connection closes, and false for a connection it refused, which the
// server has then closed.
type Admit func(conn net.Conn) (admitted net.Conn, release func(), ok bool)

// Server serves one handler over h2c.
type Server struct {
	http  *http.Server
	admit Admit
	// draining is closed by Shutdown.
	draining     chan struct{}
	drainingOnce sync.Once
	connsMu      sync.Mutex
	conns        map[net.Conn]struct{}
	// inflight counts the handlers running; idleWaiters are closed when it
	// reaches zero. Both are guarded by inflightMu.
	inflightMu  sync.Mutex
	inflight    int
	idleWaiters []chan struct{}
}

// New builds a Server over handler. readHeaderTimeout bounds a client's
// request headers. admit may be nil, and then every connection is served.
func New(handler http.Handler, readHeaderTimeout time.Duration, admit Admit) *Server {
	s := &Server{
		http:     &http.Server{ReadHeaderTimeout: readHeaderTimeout},
		admit:    admit,
		draining: make(chan struct{}),
		conns:    map[net.Conn]struct{}{},
	}
	counted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.enter()
		defer s.leave()
		handler.ServeHTTP(w, r)
	})
	h2s := &http2.Server{}
	if err := http2.ConfigureServer(s.http, h2s); err != nil {
		panic(fmt.Sprintf("h2cserver.New: configuring the HTTP/2 server failed: %v", err))
	}
	s.http.Handler = h2c.NewHandler(counted, h2s)
	return s
}

func (s *Server) enter() {
	s.inflightMu.Lock()
	s.inflight++
	s.inflightMu.Unlock()
}

func (s *Server) leave() {
	s.inflightMu.Lock()
	s.inflight--
	if s.inflight == 0 {
		for _, w := range s.idleWaiters {
			close(w)
		}
		s.idleWaiters = nil
	}
	s.inflightMu.Unlock()
}

// idle answers a channel closed once no request is in flight.
func (s *Server) idle() <-chan struct{} {
	s.inflightMu.Lock()
	defer s.inflightMu.Unlock()
	ch := make(chan struct{})
	if s.inflight == 0 {
		close(ch)
	} else {
		s.idleWaiters = append(s.idleWaiters, ch)
	}
	return ch
}

// Draining is closed when Shutdown begins.
func (s *Server) Draining() <-chan struct{} { return s.draining }

// Serve serves on ln until Shutdown; it returns http.ErrServerClosed then.
func (s *Server) Serve(ln net.Listener) error {
	return s.http.Serve(trackingListener{Listener: ln, server: s})
}

// BeginDrain closes Draining without stopping the server: the listener still
// accepts, and a handler that refuses new standing streams once draining
// answers them. Shutdown calls it first.
func (s *Server) BeginDrain() { s.drainingOnce.Do(func() { close(s.draining) }) }

// OpenConns counts the connections the server admitted and has not yet
// closed; Shutdown leaves it at zero.
func (s *Server) OpenConns() int {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	return len(s.conns)
}

// Shutdown ends every standing stream, waits within ctx for every handler in
// flight to return and closes the connections still open. It answers ctx's
// error when a handler outlasts ctx, and the connections are closed then too.
func (s *Server) Shutdown(ctx context.Context) error {
	s.BeginDrain()
	var err error
	select {
	case <-s.idle():
		// The GOAWAYs are queued after every response frame, so a connection
		// that has written one has written its responses.
		marks := s.writeMarks()
		err = s.http.Shutdown(ctx)
		for conn, mark := range marks {
			if err != nil {
				break
			}
			select {
			case <-conn.wroteSince(mark):
			case <-ctx.Done():
				err = ctx.Err()
			}
		}
	case <-ctx.Done():
		err = ctx.Err()
		_ = s.http.Shutdown(ctx)
	}
	s.connsMu.Lock()
	open := make([]net.Conn, 0, len(s.conns))
	for conn := range s.conns {
		open = append(open, conn)
	}
	s.connsMu.Unlock()
	for _, conn := range open {
		_ = conn.Close()
	}
	return err
}

// trackingListener hands every accepted connection to its Server.
type trackingListener struct {
	net.Listener
	server *Server
}

func (t trackingListener) Accept() (net.Conn, error) {
	for {
		conn, err := t.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if tracked, ok := t.server.track(conn); ok {
			return tracked, nil
		}
	}
}

// trackedConn forgets itself when it closes.
type trackedConn struct {
	net.Conn
	server  *Server
	release func()
	once    sync.Once
	// writes counts Write calls; writeWaiters wait for it to pass a mark or
	// the connection to close. Guarded by mu.
	mu           sync.Mutex
	writes       uint64
	closed       bool
	writeWaiters []writeWaiter
}

type writeWaiter struct {
	mark uint64
	done chan struct{}
}

func (c *trackedConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.mu.Lock()
	c.writes++
	kept := c.writeWaiters[:0]
	for _, w := range c.writeWaiters {
		if c.writes > w.mark {
			close(w.done)
		} else {
			kept = append(kept, w)
		}
	}
	c.writeWaiters = kept
	c.mu.Unlock()
	return n, err
}

// wroteSince answers a channel closed once the connection has written after
// mark, or has closed.
func (c *trackedConn) wroteSince(mark uint64) <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	done := make(chan struct{})
	if c.closed || c.writes > mark {
		close(done)
		return done
	}
	c.writeWaiters = append(c.writeWaiters, writeWaiter{mark: mark, done: done})
	return done
}

// writeMarks answers every open connection with its write count now.
func (s *Server) writeMarks() map[*trackedConn]uint64 {
	s.connsMu.Lock()
	defer s.connsMu.Unlock()
	marks := make(map[*trackedConn]uint64, len(s.conns))
	for conn := range s.conns {
		tc := conn.(*trackedConn)
		tc.mu.Lock()
		marks[tc] = tc.writes
		tc.mu.Unlock()
	}
	return marks
}

func (c *trackedConn) Close() error {
	c.once.Do(func() {
		c.mu.Lock()
		c.closed = true
		for _, w := range c.writeWaiters {
			close(w.done)
		}
		c.writeWaiters = nil
		c.mu.Unlock()
		c.server.connsMu.Lock()
		delete(c.server.conns, c)
		c.server.connsMu.Unlock()
		if c.release != nil {
			c.release()
		}
	})
	return c.Conn.Close()
}

// track admits conn and registers it, answering false for a connection the
// admit function refused.
func (s *Server) track(conn net.Conn) (net.Conn, bool) {
	release := func() {}
	if s.admit != nil {
		admitted, rel, ok := s.admit(conn)
		if !ok {
			return nil, false
		}
		conn, release = admitted, rel
	}
	tracked := &trackedConn{Conn: conn, server: s, release: release}
	s.connsMu.Lock()
	s.conns[tracked] = struct{}{}
	s.connsMu.Unlock()
	return tracked, true
}
