package storeprocess

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"syscall"
	"time"

	"zettel/logging/clock"
)

// LogRecord mirrors the store's JSONL record. A test reads the log as the
// store's own account of what it did; the correlation keys live in Context.
type LogRecord struct {
	Timestamp string         `json:"timestamp"`
	Runtime   string         `json:"runtime"`
	PID       int            `json:"pid"`
	Level     string         `json:"level"`
	Verbosity string         `json:"verbosity"`
	Operation string         `json:"operation"`
	Message   string         `json:"message"`
	RequestID string         `json:"request_id"`
	Context   map[string]any `json:"context"`
}

// DumpBound is how long a store asked for its goroutines has to write them and
// exit. The Go runtime's own SIGQUIT handler does both at once, so this covers
// only the scheduling of a decided exit.
const DumpBound = 2 * time.Second

// DumpOnStall asks a live store to dump every goroutine to its stderr and exit
// (the Go runtime's own SIGQUIT handling), and waits up to bound for it to go,
// which exited says by closing. It answers a line for the failure message
// saying what happened.
func DumpOnStall(store *os.Process, exited <-chan struct{}, bound time.Duration) string {
	if err := store.Signal(syscall.SIGQUIT); err != nil {
		if errors.Is(err, os.ErrProcessDone) {
			return "the store was already gone; no goroutine dump"
		}
		return fmt.Sprintf("could not ask the store for a goroutine dump: %v", err)
	}
	select {
	case <-exited:
		return "SIGQUIT sent; the Go runtime's goroutine dump is in the stderr below"
	case <-clock.System{}.After(bound):
		return fmt.Sprintf("SIGQUIT sent for a goroutine dump, but the store did not exit within %s", bound)
	}
}

// DescribeStartup says how far one store process got: when its socket first
// accepted (a negative firstAccept is never) and each record it logged,
// timed from its start.
func DescribeStartup(startedAt time.Time, firstAccept time.Duration, pid int, records []LogRecord) string {
	var b strings.Builder
	if firstAccept < 0 {
		b.WriteString("startup: the socket never accepted")
	} else {
		b.WriteString(fmt.Sprintf("startup: the socket first accepted %s after the process started", firstAccept.Round(time.Millisecond)))
	}
	logged := 0
	for _, rec := range records {
		if rec.PID != pid {
			continue
		}
		logged++
		at, err := time.Parse(time.RFC3339Nano, rec.Timestamp)
		if err != nil {
			b.WriteString(fmt.Sprintf("\n  %s at an unreadable timestamp %q", rec.Operation, rec.Timestamp))
			continue
		}
		b.WriteString(fmt.Sprintf("\n  %s at +%s", rec.Operation, at.Sub(startedAt).Round(time.Millisecond)))
	}
	if logged == 0 {
		b.WriteString(fmt.Sprintf("\n  pid %d logged nothing", pid))
	}
	return b.String()
}
