package childproc

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// RunLines is Run for a child whose standard output is wanted AS IT COMES:
// line is called with each line the child writes, without its newline, on the
// caller's goroutine, and a last line with no newline is delivered too. It
// returns once the child has exited and everything it wrote was delivered,
// answering its standard error, and runErr and err as Run does.
//
// THE END OF THE OUTPUT IS THE CHILD'S EXIT, never the pipe's end: a process
// the child left behind holds the pipe open for as long as it lives (Capture).
// The child's exit wakes the read, and what the child had written by then is
// all in the pipe, so it is drained without waiting for more.
func RunLines(cmd *exec.Cmd, started func(), line func(string)) (stderr string, runErr, err error) {
	return runLines(cmd, started, func(r io.Reader) error { return eachLine(r, line) })
}

// runLines is RunLines with the reading of the child's output as a seam, so a
// test can fail it. A child whose output is no longer read is killed: left
// alone, it could write until the pipe is full and never exit.
func runLines(cmd *exec.Cmd, started func(), read func(io.Reader) error) (stderr string, runErr, err error) {
	capture, err := CaptureStderr(cmd)
	if err != nil {
		return "", nil, err
	}
	r, w, err := os.Pipe()
	if err != nil {
		return "", nil, errors.Join(fmt.Errorf("childproc: make the child's stdout pipe: %w", err), capture.Close())
	}
	defer func() { _ = r.Close() }()
	cmd.Stdout = w
	runErr = cmd.Start()
	closeErr := w.Close()
	if runErr != nil {
		return "", runErr, errors.Join(closeErr, capture.Close())
	}
	if started != nil {
		started()
	}
	waited := make(chan error, 1)
	// inflight: joined: the function that starts it waits for it.
	go func() {
		err := cmd.Wait()
		if deadlineErr := r.SetReadDeadline(time.Unix(1, 0)); deadlineErr != nil {
			panic(fmt.Sprintf("childproc: a pipe this function holds open refused a read deadline: %v", deadlineErr))
		}
		waited <- err
	}()
	readErr := read(&untilExit{r: r})
	if readErr != nil {
		if killErr := cmd.Process.Kill(); killErr != nil && !errors.Is(killErr, os.ErrProcessDone) {
			readErr = errors.Join(readErr, fmt.Errorf("childproc: kill the child whose output is not read: %w", killErr))
		}
	}
	runErr = <-waited
	stderr, captureErr := capture.Finish()
	if err := errors.Join(closeErr, readErr, captureErr); err != nil {
		return "", runErr, err
	}
	return stderr, runErr, nil
}

// eachLine calls line with every line of r, to r's end.
func eachLine(r io.Reader, line func(string)) error {
	br := bufio.NewReader(r)
	for {
		text, err := br.ReadString('\n')
		if text != "" {
			line(strings.TrimSuffix(text, "\n"))
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("childproc: read the child's output: %w", err)
		}
	}
}

// untilExit reads a pipe until its end, or until its read deadline expires,
// which says the child exited: what the pipe still holds is then read without
// waiting, and an empty pipe is the end.
type untilExit struct {
	r      *os.File
	exited bool
}

func (u *untilExit) Read(p []byte) (int, error) {
	if !u.exited {
		n, err := u.r.Read(p)
		if n > 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
			return n, err
		}
		u.exited = true
		if err := u.r.SetReadDeadline(time.Time{}); err != nil {
			return 0, err
		}
	}
	conn, err := u.r.SyscallConn()
	if err != nil {
		return 0, err
	}
	var n int
	var readErr error
	// The callback answers true whatever it read, so it never waits.
	if err := conn.Read(func(fd uintptr) bool {
		for {
			n, readErr = syscall.Read(int(fd), p)
			if !errors.Is(readErr, syscall.EINTR) {
				return true
			}
		}
	}); err != nil {
		return 0, err
	}
	switch {
	case errors.Is(readErr, syscall.EAGAIN), readErr == nil && n == 0:
		return 0, io.EOF
	case readErr != nil:
		return 0, readErr
	}
	return n, nil
}
