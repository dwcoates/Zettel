package storeprocess

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestMain is this test binary's one entry: the stand-in process when it was
// started as one (exitOnQuitStandIn), and the package's tests otherwise.
func TestMain(m *testing.M) {
	if os.Getenv(exitOnQuitStandIn) == "1" {
		os.Exit(runExitOnQuitStandIn())
	}
	if err := os.Setenv("ZETTEL_FORBID_VENDOR_CALLS", "1"); err != nil {
		panic(err)
	}
	os.Exit(m.Run())
}

// stalledStore is a running stand-in for a store; done closes once it has
// exited and been reaped.
type stalledStore struct {
	cmd  *exec.Cmd
	done chan struct{}
}

// startStalledStore starts a stand-in store process whose SIGQUIT handling is
// the script given, returning once it has said "ready" (every script says so
// after its trap is set, so no signal lands before the disposition under
// test).
func startStalledStore(t *testing.T, cmd *exec.Cmd) *stalledStore {
	t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatalf("stdout pipe: %v", err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the stand-in store: %v", err)
	}
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || line != "ready\n" {
		t.Fatalf("stand-in readiness line = %q, %v; want \"ready\"", line, err)
	}
	s := &stalledStore{cmd: cmd, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(s.done)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-s.done
	})
	return s
}

// exitOnQuitStandIn makes this test binary, run with it set, a stand-in that
// exits 2 on SIGQUIT (TestMain, runExitOnQuitStandIn).
const exitOnQuitStandIn = "ZETTEL_TEST_EXIT_ON_SIGQUIT"

// exitOnQuitCommand is this test binary as that stand-in.
func exitOnQuitCommand() *exec.Cmd {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), exitOnQuitStandIn+"=1")
	return cmd
}

// runExitOnQuitStandIn is the stand-in for a process that exits on SIGQUIT,
// as the Go runtime's own handler does.
//
// IT IS SUBSCRIBED BEFORE IT SAYS READY, so no SIGQUIT can arrive before the
// handler that answers it. A shell's trap could not promise that: a trapped
// signal landing just before the shell entered its wait stayed pending until
// the 100s sleep it waited on ended, and the test's bound ran out first.
func runExitOnQuitStandIn() int {
	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGQUIT)
	fmt.Println("ready")
	<-quit
	return 2
}

func TestDumpOnStall(t *testing.T) {
	tests := []struct {
		name    string
		standIn func() *exec.Cmd
		bound   time.Duration
		want    string
	}{
		{
			name:    "a store that dumps and exits on SIGQUIT is reported as dumped",
			standIn: exitOnQuitCommand,
			bound:   DumpBound,
			want:    "goroutine dump is in the stderr below",
		},
		{
			name: "a store that ignores SIGQUIT is reported as not having exited",
			standIn: func() *exec.Cmd {
				return exec.Command("/bin/sh", "-c", `trap '' QUIT; echo ready; while :; do sleep 100 & wait $!; done`)
			},
			bound: 50 * time.Millisecond,
			want:  "did not exit within 50ms",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			s := startStalledStore(t, tc.standIn())

			// Act
			got := DumpOnStall(s.cmd.Process, s.done, tc.bound)

			// Assert
			if !strings.Contains(got, tc.want) {
				t.Fatalf("DumpOnStall = %q, want it to say %q", got, tc.want)
			}
		})
	}
}

func TestDumpOnStallOfAStoreAlreadyGone(t *testing.T) {
	// Arrange: the store has exited and been reaped.
	s := startStalledStore(t, exec.Command("/bin/sh", "-c", `echo ready; exit 0`))
	<-s.done

	// Act
	got := DumpOnStall(s.cmd.Process, s.done, DumpBound)

	// Assert
	if !strings.Contains(got, "already gone") {
		t.Fatalf("DumpOnStall = %q, want the already-gone answer", got)
	}
}

func TestDescribeStartup(t *testing.T) {
	start := time.Date(2026, 10, 2, 9, 0, 0, 0, time.FixedZone("x", -4*3600))
	at := func(d time.Duration) string { return start.Add(d).Format("2006-01-02T15:04:05.000000-07:00") }
	tests := []struct {
		name        string
		firstAccept time.Duration
		records     []LogRecord
		want        string
	}{
		{
			name:        "a process that never accepted nor logged",
			firstAccept: -1,
			want:        "startup: the socket never accepted\n  pid 7 logged nothing",
		},
		{
			name:        "a process that accepted, with its own records timed and another's ignored",
			firstAccept: 1500 * time.Millisecond,
			records: []LogRecord{
				{PID: 7, Operation: "store.db.open", Timestamp: at(40 * time.Millisecond)},
				{PID: 8, Operation: "store.serve", Timestamp: at(time.Second)},
				{PID: 7, Operation: "store.server.new", Timestamp: at(1490 * time.Millisecond)},
			},
			want: "startup: the socket first accepted 1.5s after the process started\n  store.db.open at +40ms\n  store.server.new at +1.49s",
		},
		{
			name:        "an unreadable timestamp is named, not dropped",
			firstAccept: -1,
			records:     []LogRecord{{PID: 7, Operation: "store.serve", Timestamp: "soon"}},
			want:        "startup: the socket never accepted\n  store.serve at an unreadable timestamp \"soon\"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := DescribeStartup(start, tt.firstAccept, 7, tt.records)

			// Assert
			if got != tt.want {
				t.Fatalf("DescribeStartup =\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}
