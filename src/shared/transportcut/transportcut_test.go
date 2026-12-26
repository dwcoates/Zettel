package transportcut

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"connectrpc.com/connect"
)

// TestIs pins which failures can be the link breaking under a call: only
// those this side read off a cut stream, never an answer the peer sent.
func TestIs(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "unavailable", err: connect.NewError(connect.CodeUnavailable, errors.New("unexpected EOF")), want: true},
		{name: "a response cut partway through an envelope",
			err: connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("protocol error: incomplete envelope: %w", io.ErrUnexpectedEOF)), want: true},
		{name: "an invalid_argument with no cut beneath it", err: connect.NewError(connect.CodeInvalidArgument, errors.New("bad request")), want: false},
		{name: "a unary response cut partway through its body",
			err: connect.NewError(connect.CodeUnknown, fmt.Errorf("read message: %w", io.ErrUnexpectedEOF)), want: true},
		{name: "an unknown naming an unexpected EOF with no cut beneath it", err: connect.NewError(connect.CodeUnknown, errors.New("read message: unexpected EOF")), want: false},
		{name: "a refusal the peer answered", err: connect.NewError(connect.CodeInternal, errors.New("the fold came apart")), want: false},
		{name: "not found", err: connect.NewError(connect.CodeNotFound, io.ErrUnexpectedEOF), want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Is(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("Is(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestEndedEarly pins that only a stream this side read to an early end
// counts, never another cause of `unavailable`.
func TestEndedEarly(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "an unavailable wrapping an unexpected end", err: connect.NewError(connect.CodeUnavailable, fmt.Errorf("post: %w", io.ErrUnexpectedEOF)), want: true},
		{name: "a bare unexpected end", err: io.ErrUnexpectedEOF, want: true},
		{name: "an unavailable that only names an unexpected end", err: connect.NewError(connect.CodeUnavailable, errors.New("unexpected EOF")), want: false},
		{name: "a whole stream's end", err: io.EOF, want: false},
		{name: "no error", err: nil, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := EndedEarly(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("EndedEarly(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// TestDetail pins that a relayed failure reads in the peer's own words.
func TestDetail(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "no failure says nothing"},
		{name: "a connect error loses its code prefix", err: connect.NewError(connect.CodeInternal, errors.New("the fold came apart")), want: "the fold came apart"},
		{name: "a wrapped connect error is read the same", err: fmt.Errorf("start: %w", connect.NewError(connect.CodeInternal, errors.New("the fold came apart"))), want: "the fold came apart"},
		{name: "any other error is said whole", err: errors.New("no such pid"), want: "no such pid"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := Detail(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("Detail(%v) = %q, want %q", tt.err, got, tt.want)
			}
		})
	}
}
