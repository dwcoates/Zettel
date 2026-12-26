// Package integration boots the REAL learn binary on a private unix socket and
// drives it only through learn.v1 Connect clients, the way the daemon does.
// It proves what needs the process itself: the boot, the wire, the graph
// outliving a restart, and the orderly exit on SIGTERM. Every graph rule is
// proven at the unit tier (internal/graph, internal/server).
package integration

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	sharedlogging "zettel/logging"
	"zettel/logging/kernelevent/awaittest"
	learnv1 "zettel/proto/learn/v1"
	"zettel/proto/learn/v1/learnv1connect"
	"zettel/testrun/testenv"

	"connectrpc.com/connect"
	"golang.org/x/net/http2"
)

var binary string

func TestMain(m *testing.M) {
	dir := ""
	built, err := testenv.ProgramOr(os.Getenv, "learn", func() (string, error) {
		d, err := os.MkdirTemp("", "learn-itest-bin")
		if err != nil {
			return "", err
		}
		dir = d
		out := filepath.Join(d, "learn")
		build := exec.Command("go", "build", "-buildvcs=false", "-o", out, ".")
		build.Dir = ".."
		build.Stdout, build.Stderr = os.Stderr, os.Stderr
		return out, build.Run()
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "integration: building learn: %v\n", err)
		os.Exit(1)
	}
	binary = built
	code := m.Run()
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

type process struct {
	cmd    *exec.Cmd
	socket string
	log    string
	db     string
	// done closes at the process's exit, and err is how it exited, read only
	// after it.
	done chan struct{}
	err  error
}

// errExited is why a wait on the process ends at its exit.
var errExited = errors.New("learn exited")

// readyBound is twice the measured healthy boot (a few milliseconds) plus the
// exec of a cold binary on a loaded host.
const readyBound = 10 * time.Second

func start(t *testing.T, db string) *process {
	t.Helper()
	sockDir, err := os.MkdirTemp("/tmp", "zt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	work := t.TempDir()
	p := &process{socket: filepath.Join(sockDir, "z.sock"), log: filepath.Join(work, "learn.log"), db: db, done: make(chan struct{})}
	p.cmd = exec.Command(binary, "--socket", p.socket, "--db", db, "--log", p.log)
	p.cmd.Env = append(os.Environ(), "ZETTEL_LOCK_DIR="+filepath.Join(work, "run"), "ZETTEL_HOME="+work)
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		p.err = p.cmd.Wait()
		close(p.done)
	}()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			_ = p.cmd.Process.Kill()
			<-p.done
		}
	})
	// READINESS IS OBSERVED, NOT WAITED OUT: the socket accepting is the
	// service's own statement that it serves. The socket raises no event when it
	// starts accepting, so it is dialed at each record learn writes:
	// `learn.listen` follows the listen.
	bound, cancel := context.WithTimeout(context.Background(), readyBound)
	defer cancel()
	alive, release := awaittest.Until(bound, p.done, errExited)
	defer release()
	accepts := func() bool {
		conn, err := net.Dial("unix", p.socket)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	}
	ready, err := awaittest.Change(alive, awaittest.NewRetry(t.Logf), accepts, awaittest.Log(p.log))
	switch {
	case err != nil:
		t.Fatalf("waiting for learn to accept: %v\n%s", err, p.logText())
	case ready:
	case errors.Is(context.Cause(alive), errExited):
		t.Fatalf("learn exited before serving: %v\n%s", p.err, p.logText())
	default:
		t.Fatalf("learn did not accept within %s\n%s", readyBound, p.logText())
	}
	return p
}

// logText is the process's whole log: the log file and its warnings file.
func (p *process) logText() string {
	b, _ := os.ReadFile(p.log)
	w, _ := os.ReadFile(sharedlogging.WarningsPath(p.log))
	return string(b) + string(w)
}

func (p *process) client() learnv1connect.LearnClient {
	transport := &http2.Transport{AllowHTTP: true, DialTLSContext: func(ctx context.Context, _, _ string, _ *tls.Config) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", p.socket)
	}}
	return learnv1connect.NewLearnClient(&http.Client{Transport: transport}, "http://learn")
}

func (p *process) stop(t *testing.T) {
	t.Helper()
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
		if p.err != nil {
			t.Fatalf("learn exited with %v after SIGTERM\n%s", p.err, p.logText())
		}
	case <-time.After(readyBound):
		t.Fatalf("learn did not exit within %s of SIGTERM", readyBound)
	}
}

func TestServesTheGraphOverTheSocketAndKeepsItAcrossARestart(t *testing.T) {
	// Arrange
	db := filepath.Join(t.TempDir(), "learn.db")
	first := start(t, db)
	ctx := context.Background()
	recorded, err := first.client().RecordExchange(ctx, connect.NewRequest(&learnv1.RecordExchangeRequest{
		Thread: &learnv1.ThreadId{Id: "t1"}, Turn: &learnv1.ExchangeTurn{TurnId: "turn1"},
		Question:       &learnv1.NodeQuestion{Text: "What are quarks?"},
		Parent:         &learnv1.NodeParent{Origin: &learnv1.NodeParent_ThreadStart{ThreadStart: &learnv1.NodeParentThreadStart{}}},
		AnswerMarkdown: "Elementary particles.",
	}))
	if err != nil || recorded.Msg.GetSuccess() == nil {
		t.Fatalf("RecordExchange: %v %v", err, recorded)
	}
	first.stop(t)

	// Act
	second := start(t, db)
	thread, err := second.client().GetThread(ctx, connect.NewRequest(&learnv1.GetThreadRequest{Thread: &learnv1.ThreadId{Id: "t1"}}))

	// Assert
	if err != nil || len(thread.Msg.GetSuccess().GetNodes()) != 1 ||
		thread.Msg.GetSuccess().GetNodes()[0].GetAnswer().GetMarkdown() != "Elementary particles." {
		t.Fatalf("GetThread after restart = %v, %v; want the node carried forward", thread, err)
	}
	second.stop(t)

	// The exit it was asked for is orderly: its last record says so, and its
	// socket is gone.
	lines := strings.Split(strings.TrimSpace(second.logText()), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, `"operation":"learn.exit"`) || !strings.Contains(last, "cleanly") {
		t.Errorf("last record = %q, want the clean exit", last)
	}
	if _, err := os.Stat(second.socket); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the socket outlived the process: %v", err)
	}
}
