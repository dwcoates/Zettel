package harness

import (
	"bufio"
	"context"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	workspacev1 "zettel/proto/workspace/v1"
)

func TestShimInfoFlagFindsAValue(t *testing.T) {
	// Arrange
	info := ShimInfo{Argv: []string{"fakeshim", "main.js", "--listen", "/s.sock", "--log-fd", "3", "--fake"}}

	// Act
	got, ok := info.Flag("--listen")

	// Assert
	if !ok || got != "/s.sock" {
		t.Fatalf("Flag(--listen) = %q, %v, want the socket path", got, ok)
	}
}

func TestShimInfoFlagReportsAnAbsentFlag(t *testing.T) {
	// Arrange
	info := ShimInfo{Argv: []string{"fakeshim", "main.js"}}

	// Act
	_, ok := info.Flag("--listen")

	// Assert
	if ok {
		t.Fatal("Flag(--listen) reported present, want absent")
	}
}

func TestShimInfoHasFlagFindsABareFlag(t *testing.T) {
	// Arrange
	info := ShimInfo{Argv: []string{"fakeshim", "main.js", "--fake"}}

	// Act / Assert
	if !info.HasFlag("--fake") {
		t.Fatal("HasFlag(--fake) = false, want true")
	}
	if info.HasFlag("--real") {
		t.Fatal("HasFlag(--real) = true, want false")
	}
}

func TestWorkspaceLockPathMatchesTheShimContract(t *testing.T) {
	// Arrange / Act
	got := WorkspaceLockPath("/locks", "/w/one")

	// Assert
	name := filepath.Base(got)
	if len(name) != len("workspace-")+8+len(".lock") {
		t.Fatalf("WorkspaceLockPath = %q, want workspace-<8 hex>.lock", name)
	}
}

func TestWorkspaceLockPathIgnoresPathSpelling(t *testing.T) {
	// Arrange / Act
	plain := WorkspaceLockPath("/locks", "/w/one")
	noisy := WorkspaceLockPath("/locks", "/w/two/../one/")

	// Assert
	if plain != noisy {
		t.Fatalf("WorkspaceLockPath = %q and %q, want one key per cleaned path", plain, noisy)
	}
}

func TestProfileFileNameIgnoresPathSpelling(t *testing.T) {
	// Arrange / Act
	plain := profileFileName("/w/one")
	noisy := profileFileName("/w/two/../one/")

	// Assert
	if plain != noisy {
		t.Fatalf("profileFileName = %q and %q, want one name per cleaned path", plain, noisy)
	}
}

func TestShimControlConnectCapturesProcessIdentityBeforeStandDown(t *testing.T) {
	// Arrange
	socket := filepath.Join(ShortTempDir(t), "shim.ctl")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen on fake control socket: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	served := make(chan error, 1)
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			served <- err
			return
		}
		defer conn.Close()
		scanner := bufio.NewScanner(conn)
		if !scanner.Scan() {
			served <- scanner.Err()
			return
		}
		var command controlCommand
		if err := json.Unmarshal(scanner.Bytes(), &command); err != nil {
			served <- err
			return
		}
		if command.Op != "info" {
			served <- &unexpectedControlOperation{got: command.Op}
			return
		}
		served <- json.NewEncoder(conn).Encode(controlReply{OK: true, Info: &ShimInfo{PID: 424242}})
	}()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	t.Cleanup(cancel)
	control := &ShimControl{Socket: socket, t: t, d: &Daemon{t: t, ctx: ctx}}

	// Act
	control.connect()
	t.Cleanup(control.close)

	// Assert
	if err := <-served; err != nil {
		t.Fatalf("serve opening process identity: %v", err)
	}
	if control.pid != 424242 {
		t.Fatalf("captured process id = %d, want 424242", control.pid)
	}
}

type unexpectedControlOperation struct{ got string }

func (e *unexpectedControlOperation) Error() string {
	return "unexpected control operation " + e.got
}

func TestAnOpenedShimThatHangsUpBeforeItsFirstReplyIsADepartedShim(t *testing.T) {
	// Arrange: a control socket that accepts and hangs up without answering,
	// for a shim process that has already exited -- the idle sweep stopping
	// the shim between the harness's connect and its opening info.
	socket := filepath.Join(ShortTempDir(t), "s.ctl")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			_ = c.Close()
		}
	}()
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatalf("run a process to exit: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	s := &ShimControl{Socket: socket, t: t, d: &Daemon{t: t, ctx: ctx}}

	// Act
	s.connectOrDeparted(exited.Process.Pid)

	// Assert
	if !s.departed || s.pid != exited.Process.Pid {
		t.Fatalf("departed = %v, pid = %d; want the departed shim %d", s.departed, s.pid, exited.Process.Pid)
	}
}

// TestOpenedShimAnswersAShimThatHasAlreadyLeft: at a short idle cutoff the
// opened shim can be hibernated before the harness dials its control socket.
// OpenedShim then answers that shim's identity, read off the bring-up's own
// spawn record, instead of waiting for a socket that never returns.
func TestOpenedShimAnswersAShimThatHasAlreadyLeft(t *testing.T) {
	// Arrange: the workspace's log names a shim whose process has exited, and
	// nothing serves its control socket.
	d := newOwnerForViews(t, t)
	d.shims = map[string]*ShimControl{}
	ws := &workspacev1.WorkspaceRef{Id: "1a2b3c4d5e6f", Dir: t.TempDir()}
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatalf("run a process to exit: %v", err)
	}
	log := WorkspaceLogPath(ws.GetDir(), "daemon")
	if err := os.MkdirAll(filepath.Dir(log), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(d.SocketPath(ws)), 0o755); err != nil {
		t.Fatal(err)
	}
	appendRecordsTo(t, log, LogRecord{Level: "info", Operation: "daemon.shimclient.spawn", Message: "shim spawned",
		Context: map[string]any{"uds": d.SocketPath(ws), "pid": exited.Process.Pid}})

	// Act
	s := d.OpenedShim(ws)

	// Assert
	if !s.departed || s.pid != exited.Process.Pid {
		t.Fatalf("departed = %v, pid = %d; want the departed shim %d", s.departed, s.pid, exited.Process.Pid)
	}
}

func TestStampedPush(t *testing.T) {
	tests := []struct {
		name  string
		op    string
		agent string
		at    EntryStamp
		want  controlCommand
	}{
		{name: "an unstamped frame push names only the agent and the frame", op: opPushAgentFrame, agent: "main",
			want: controlCommand{Op: "push_agent_frame", Agent: "main", Payload: "p"}},
		{name: "every stamp rides at once", op: opPushAgentFrame, agent: "main", at: EntryStamp{Pointer: "7", Turn: "turn-1", PlaceMs: 1000},
			want: controlCommand{Op: "push_agent_frame", Agent: "main", Pointer: "7", Turn: "turn-1", PlaceMs: 1000, Payload: "p"}},
		{name: "an empty agent leaves the payload's own agent to the fake", op: opPushAgentFrame, at: EntryStamp{Turn: "turn-1"},
			want: controlCommand{Op: "push_agent_frame", Turn: "turn-1", Payload: "p"}},
		{name: "a prompt push carries the same stamps", op: opPushUserPrompt, agent: "main", at: EntryStamp{Pointer: "g-1", Turn: "turn-1", PlaceMs: 1000},
			want: controlCommand{Op: "push_user_prompt", Agent: "main", Pointer: "g-1", Turn: "turn-1", PlaceMs: 1000, Payload: "p"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := stampedPush(tt.op, tt.agent, tt.at, "p")

			// Assert
			if got != tt.want {
				t.Fatalf("stampedPush = %+v, want %+v", got, tt.want)
			}
		})
	}
}
