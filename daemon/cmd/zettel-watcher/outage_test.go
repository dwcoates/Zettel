package main

import (
	"errors"
	"fmt"
	"net"
	"syscall"
	"testing"

	"connectrpc.com/connect"
)

// onPort is CAUSE on a connection whose local port is PORT, as a host call
// answers it.
func onPort(port int, cause error) error {
	return connect.NewError(connect.CodeUnavailable, &net.OpError{Op: "read", Net: "tcp",
		Source: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}, Addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 7}, Err: cause})
}

func TestCallOutageJudgesEachFailure(t *testing.T) {
	type verdict struct {
		end  callEnd
		news bool
	}
	garbled := errors.New("garbled")
	tests := []struct {
		name string
		errs []error
		want []verdict
	}{
		{name: "an absence is news once", errs: []error{absentErr, absentErr}, want: []verdict{{daemonAbsent, true}, {daemonAbsent, false}}},
		{name: "a fault is news once per cause", errs: []error{garbled, errors.New("refused"), garbled}, want: []verdict{{daemonFault, true}, {daemonFault, true}, {daemonFault, false}}},
		{name: "a fault on another port is no new cause", errs: []error{onPort(1, syscall.ETIMEDOUT), onPort(2, syscall.ETIMEDOUT)}, want: []verdict{{daemonFault, true}, {daemonFault, false}}},
		{name: "resets in a row are a daemon leaving and then one fault", errs: []error{onPort(1, syscall.ECONNRESET), onPort(2, syscall.ECONNRESET), onPort(3, syscall.ECONNRESET)},
			want: []verdict{{daemonLeft, true}, {daemonFault, true}, {daemonFault, false}}},
		{name: "resets apart are news once", errs: []error{onPort(1, syscall.ECONNRESET), garbled, onPort(2, syscall.ECONNRESET)},
			want: []verdict{{daemonLeft, true}, {daemonFault, true}, {daemonLeft, false}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var o callOutage

			for i, err := range tt.errs {
				// Act
				end, news := o.judge(err)

				// Assert
				if got := (verdict{end, news}); got != tt.want[i] {
					t.Fatalf("failure %d (%v) = %+v, want %+v", i+1, err, got, tt.want[i])
				}
			}
		})
	}
}

func TestCauseOfKeepsTheTextAroundTheConnection(t *testing.T) {
	// Arrange
	err := fmt.Errorf("watch: %w", onPort(50123, syscall.ECONNRESET))

	// Act
	got := causeOf(err)

	// Assert
	if want := "watch: unavailable: read: connection reset by peer"; got != want {
		t.Fatalf("causeOf = %q, want %q", got, want)
	}
}
