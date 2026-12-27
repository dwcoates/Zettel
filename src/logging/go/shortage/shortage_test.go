package shortage

import (
	"errors"
	"fmt"
	"net"
	"os"
	"syscall"
	"testing"
)

func TestIs(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "the host out of descriptors", err: &os.PathError{Op: "open", Path: "/f", Err: syscall.ENFILE}, want: true},
		{name: "the process out of descriptors", err: &net.OpError{Op: "dial", Err: os.NewSyscallError("socket", syscall.EMFILE)}, want: true},
		{name: "no buffer space", err: fmt.Errorf("read: %w", syscall.ENOBUFS), want: true},
		{name: "no kernel memory", err: fmt.Errorf("kqueue: %w", syscall.ENOMEM), want: true},
		{name: "a missing file", err: syscall.ENOENT},
		{name: "a refused permission", err: syscall.EACCES},
		{name: "an error that only reads like one", err: errors.New("too many open files in system")},
		{name: "no error"},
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
