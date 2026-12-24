package kernelevent

import (
	"testing"

	"golang.org/x/sys/unix"
)

// A queue inherited by a child outlives every process that would read it.
func TestNewQueueIsCloseOnExec(t *testing.T) {
	// Arrange, Act
	kq, err := newQueue()
	if err != nil {
		t.Fatalf("newQueue: %v", err)
	}
	defer unix.Close(kq)

	// Assert
	if flags, err := unix.FcntlInt(uintptr(kq), unix.F_GETFD, 0); err != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("the queue's descriptor flags = %#x, %v, want FD_CLOEXEC", flags, err)
	}
}
