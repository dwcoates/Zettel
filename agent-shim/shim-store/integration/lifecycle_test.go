// lifecycle_test.go — SUBJECT: how the process answers SIGTERM while it serves,
// the instant it can be reached, and while a failed boot is held open.
//
// Every test here ends its store, so each runs one of its own.
package integration

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	conversationv1 "zettel/proto/conversation/v1"
	"zettel/testrun/testenv"
)

// TestSigtermEndsAnOpenWatchCleanly: a shutdown is not a way for a caller to
// hang forever waiting on a stream nobody will ever write to again. The store
// runs as a profiling test run's does, so its whole life is profiled into the
// test's own directory (testenv.ExitProfile) and the profile is written on
// this same exit. Not parallel: the run's directory is the test process's
// environment.
func TestSigtermEndsAnOpenWatchCleanly(t *testing.T) {
	// Arrange: a stream proved live before the store is taken down.
	profiles := t.TempDir()
	t.Setenv(testenv.ProfileDir, profiles)
	store := startStore(t, storeOptions{})
	ctx := callContext(t)
	cli := store.client()
	shim := streamProducer(cli)
	shim.write(ctx, t, shim.responseEntry("main", "L1"))
	stream := watchBook(ctx, t, cli, openSession(ctx, t, cli, "main", nil).GetWatch())
	shim.write(ctx, t, shim.responseEntry("main", "L2"))
	assertTexts(t, "the live tail", stream.next(t, 1), []string{"L2"})

	// Act.
	store.signal(syscall.SIGTERM)

	// Assert: the stream ends, and ends as a finished one: the store closes
	// every watch before it drains, so its caller sees no error and no line it
	// was not sent. A stream that hangs fails in awaitEnd.
	if rest, err := stream.awaitEnd(t); err != nil || len(rest) != 0 {
		t.Errorf("the open watch ended with %q left and %v, want nothing left and a clean end", rest, err)
	}
	if err := store.awaitExit(); err != nil {
		t.Errorf("SIGTERM with an open watch was not an orderly exit: %v\nstderr:\n%s", err, store.stderrText())
	}
	// The log says what stopped the store, and that it left cleanly.
	named := 0
	for _, rec := range store.ownRecords("store.shutdown") {
		if rec.Level == "info" && strings.Contains(rec.Message, "signal=terminated") {
			named++
		}
	}
	if named != 1 {
		t.Errorf("shutdown records naming the signal = %d, want exactly 1: %v", named, store.ownRecords("store.shutdown"))
	}
	if rec := store.onlyRecord("exit", "info"); !strings.Contains(rec.Message, "cleanly") {
		t.Errorf("the exit record = %q, want a clean exit", rec.Message)
	}
	// Its profile is written, where its record says.
	profile := filepath.Join(profiles, testenv.ProfileName(t.Name()), fmt.Sprintf("store-%d.cpu.pprof", store.cmd.Process.Pid))
	if info, err := os.Stat(profile); err != nil || info.Size() == 0 {
		t.Errorf("the store's whole-life profile %s: %v, want a written profile", profile, err)
	}
	if rec := store.onlyRecord("store.profiling.exit_stopped", "info"); !strings.Contains(rec.Message, profile) {
		t.Errorf("the profile's record = %q, want it to name %s", rec.Message, profile)
	}
}

// TestTheTextOfAnOpenBlockSurvivesASigtermRestart: the text is in memory alone
// until the store goes, and its next process serves it.
func TestTheTextOfAnOpenBlockSurvivesASigtermRestart(t *testing.T) {
	// Arrange.
	store := startStore(t, storeOptions{})
	ctx := callContext(t)
	shim := streamProducer(store.client())
	begins := uint64(0)
	shim.writeOpenBlock(ctx, t, "w-open-1", &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Start{Start: &conversationv1.AgentResponseStart{}}})
	shim.writeOpenBlock(ctx, t, "w-open-2", &conversationv1.AgentResponse{Result: &conversationv1.AgentResponse_Update{
		Update: &conversationv1.AgentResponseUpdate{NewMarkdown: "Hello", BeginsAtByte: &begins},
	}})

	// Act.
	store.signal(syscall.SIGTERM)
	if err := store.awaitExit(); err != nil {
		t.Fatalf("SIGTERM was not an orderly exit: %v\nstderr:\n%s", err, store.stderrText())
	}
	store.launch()
	store.awaitReady()

	// Assert.
	lines := openSession(ctx, t, store.client(), "main", nil).GetPage().GetLines()
	if len(lines) != 1 {
		t.Fatalf("page = %v, want the open block alone", lines)
	}
	start := lines[0].GetLine().GetAgentItem().GetAgentFrame().GetUpdate().GetActivity().GetResponse().GetStart()
	if start.GetMarkdownSoFar() != "Hello" {
		t.Fatalf("start = %v, want the text so far", start)
	}
}

// writeOpenBlock writes one frame of one response block under one row, as the
// shim does.
func (p *producer) writeOpenBlock(ctx context.Context, t *testing.T, writeID string, response *conversationv1.AgentResponse) {
	t.Helper()
	frame := responseFrame("main", "act-open", "")
	frame.GetUpdate().GetActivity().GetItem().(*conversationv1.AgentActivity_Response).Response = response
	p.write(ctx, t, p.agentEntry(writeID, "u-open", frameLine(agentID("main"), frame)))
}

// TestSigtermTheInstantTheSocketAcceptsIsStillAnOrderlyExit pins the window
// between binding the socket and being able to answer a signal.
//
// The kernel queues connections from listen(2) onward, so a supervisor — or
// this harness — sees a READY store the moment the socket is bound. If the
// signal handler is installed after that, SIGTERM in the gap still has its
// default disposition and kills the process outright: no listener close, so the
// socket file survives and the successor meets a corpse. The handler is
// installed before anything is bound (runWithLogger), which makes "the socket
// accepts" imply "signals are answered". The signal goes on the first accepted
// dial, never on the serve record: the boot goes on between the two. The order
// itself is proved by TestASignalAsTheSocketsAreBoundIsAnswered (main_test.go);
// this is the same promise kept by the real process.
func TestSigtermTheInstantTheSocketAcceptsIsStillAnOrderlyExit(t *testing.T) {
	// Arrange
	store := startStore(t, storeOptions{noWait: true})

	// Act.
	store.signalOnFirstAccept(syscall.SIGTERM)

	// Assert.
	if err := store.awaitExit(); err != nil {
		t.Fatalf("SIGTERM right after the socket accepted was not an orderly exit: %v", err)
	}
	if store.socketExists() {
		t.Fatalf("the socket %q survived; a hard kill left it behind", store.socket)
	}
}

// TestSigtermDuringAWedgedBootStillExitsNonZeroWithoutASocket is the shutdown
// obligation at the one point the process is neither booting nor serving.
//
// A boot that failed with an ENABLED profiling surface is HELD OPEN — that is
// what makes the surface's before-the-database boot order mean anything — so
// there is a real window in which the process is alive, answering nothing on
// the service socket, and about to exit. A supervisor bouncing the service hits
// exactly that window.
//
// THAT THE SIGNAL MET THE HOLD IS PROVED, NOT ASSUMED. The signal goes once the
// store has recorded that it holds, and the kernel's own account of the exit
// says SIGTERM ended it: a store that had left its hold first would have
// exited by itself, with a status of its own.
func TestSigtermDuringAWedgedBootStillExitsNonZeroWithoutASocket(t *testing.T) {
	// Arrange: a --db path that cannot be created, and a profiling surface for
	// the failed boot to hold open.
	blocker := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(blocker, []byte("this is a file, not a directory"), 0o600); err != nil {
		t.Fatalf("creating the database blocker: %v", err)
	}
	store := startStore(t, storeOptions{
		dbPath:    filepath.Join(blocker, "events.db"),
		pprofAddr: shortSocketPath(t),
		noWait:    true,
	})
	stalled, err := store.await(func() bool { return len(store.ownRecords("store.pprof.hold")) > 0 })
	if err != nil || stalled != "" {
		t.Fatalf("the store never logged its store.pprof.hold record: %v %s\nstderr:\n%s", err, stalled, store.stderrText())
	}

	// Act: the supervisor bounces the service mid-hold.
	store.signal(syscall.SIGTERM)

	// Assert.
	err = store.awaitExit()
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		t.Fatalf("a wedged boot ended with %v, want a failed exit\nstderr:\n%s", err, store.stderrText())
	}
	if status, ok := exited.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Errorf("the wedged boot ended with %v, want SIGTERM to have ended it in its hold", err)
	}
	if store.socketExists() {
		t.Errorf("a wedged boot left the service socket %q behind for a successor to reclaim", store.socket)
	}
}
