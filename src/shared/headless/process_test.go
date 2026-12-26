package headless

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/vendorcall"
)

// waitBound bounds one wait on an event these tests' fakes give at once.
const waitBound = 5 * time.Second

// waitingLine is what the CLI writes while it still waits for its question.
const waitingLine = `{"type":"system","subtype":"ui_invalidate","event":"ui.render"}`

// initLine is what the CLI writes once it has its question.
const initLine = `{"type":"system","subtype":"init"}`

// steppedProcess is a vendor process a test drives: it is running once
// `running` hands over its call, writes what the test calls line with, and
// exits with what the test sends on exit, or as killed when it is ended.
type steppedProcess struct {
	running chan execCall
	exit    chan error
}

var errKilled = errors.New("signal: killed")

// stepped answers a client whose one exec is a steppedProcess, with its log
// and its spend.
func stepped(t *testing.T) (*Client, *steppedProcess, *dlog.TestLogger, *spendSink) {
	t.Helper()
	log := dlog.NewTestLogger()
	sink := &spendSink{}
	c := New(permissiveGuard(t), "fake-claude", sink.sink, log)
	p := &steppedProcess{running: make(chan execCall, 1), exit: make(chan error, 1)}
	c.exec = func(ctx context.Context, call execCall) error {
		call.started()
		p.running <- call
		select {
		case err := <-p.exit:
			return err
		case <-ctx.Done():
			return errKilled
		}
	}
	return c, p, log, sink
}

// await answers what ch gives, failing the test when it gives nothing.
func await[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(waitBound):
		t.Fatalf("waited %s for %s", waitBound, what)
		panic("unreachable")
	}
}

// answer is what a Run or an Ask answered.
type answer struct {
	resp Response
	err  error
}

func question(prompt string) Request {
	return Request{Kind: KindInference, Site: "classifier", ConfigDir: "/roots/multi", Prompt: prompt, Timeout: time.Minute}
}

// records answers every record of a process's end at level.
func records(log *dlog.TestLogger, level string) []string {
	var out []string
	for _, r := range log.Records() {
		if r.Operation == opProcess && r.Level == level {
			out = append(out, r.Message)
		}
	}
	return out
}

func TestRunAnswersAtTheResultLineAndCollectsTheProcessBehindIt(t *testing.T) {
	tests := []struct {
		name string
		// after drives the process once Run has answered.
		after     func(c *Client, call execCall, p *steppedProcess)
		wantError string
		wantInfo  string
		wantCalls int
	}{
		{name: "a clean exit records nothing", after: func(_ *Client, _ execCall, p *steppedProcess) { p.exit <- nil }, wantCalls: 1},
		{name: "a failed exit is recorded", after: func(_ *Client, _ execCall, p *steppedProcess) { p.exit <- errors.New("exit status 1") },
			wantError: "the vendor process failed after its answer was used", wantCalls: 1},
		{name: "a stream that breaks is recorded", after: func(_ *Client, call execCall, p *steppedProcess) {
			call.line("not json")
			p.exit <- nil
		}, wantError: "the vendor process failed after its answer was used", wantCalls: 1},
		{name: "a call stated after the answer is still counted", after: func(_ *Client, call execCall, p *steppedProcess) {
			call.line(strings.TrimSpace(assistantLine("m2", "claude-haiku-5-5", coldUsage)))
			p.exit <- nil
		}, wantCalls: 2},
		{name: "a closing client ends it", after: func(c *Client, _ execCall, _ *steppedProcess) { c.Close() },
			wantInfo: "a vendor process nobody waits for was ended on purpose", wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, p, log, sink := stepped(t)
			got := make(chan answer, 1)
			go func() {
				resp, err := c.Run(context.Background(), question("q"))
				got <- answer{resp, err}
			}()
			call := await(t, "the process to run", p.running)

			// Act
			call.line(initLine)
			call.line(strings.TrimSpace(assistantLine("m1", "claude-haiku-5-5", coldUsage)))
			call.line(okStream)
			a := await(t, "the answer, with the process still running", got)
			told := len(sink.entries)
			tt.after(c, call, p)
			c.live.Wait()

			// Assert
			if a.err != nil || a.resp.Text != "ok" {
				t.Fatalf("Run = %+v, %v; want the answer", a.resp, a.err)
			}
			if told != 1 {
				t.Fatalf("the spend was told %d times by the answer, want once", told)
			}
			var calls []vendorcall.Call
			for _, e := range sink.entries {
				calls = append(calls, e...)
			}
			if len(calls) != tt.wantCalls {
				t.Fatalf("%d calls counted, want %d", len(calls), tt.wantCalls)
			}
			wantRecord(t, log, "error", tt.wantError)
			wantRecord(t, log, "info", tt.wantInfo)
		})
	}
}

// wantRecord fails unless want is the one record of a process's end at
// level, or there is none when want is "".
func wantRecord(t *testing.T, log *dlog.TestLogger, level, want string) {
	t.Helper()
	got := records(log, level)
	if (want == "" && len(got) != 0) || (want != "" && !slices.Equal(got, []string{want})) {
		t.Fatalf("records at %s = %q, want %q", level, got, want)
	}
}

// TestAnErrorResultWaitsForTheExitsOwnAccount pins that only an answer is
// used early: a result reporting an error is answered with why the CLI exited.
func TestAnErrorResultWaitsForTheExitsOwnAccount(t *testing.T) {
	// Arrange
	c, p, log, _ := stepped(t)
	got := make(chan answer, 1)
	go func() {
		resp, err := c.Run(context.Background(), question("q"))
		got <- answer{resp, err}
	}()
	call := await(t, "the process to run", p.running)

	// Act
	call.line(`{"type":"result","subtype":"success","is_error":true,"result":"OAuth session expired"}`)
	p.exit <- errors.New("exit status 1 (stderr: login)")
	a := await(t, "the failure", got)
	c.live.Wait()

	// Assert
	if CauseOf(a.err) != CauseExitStatus || !strings.Contains(a.err.Error(), "stderr: login") || !strings.Contains(a.err.Error(), "OAuth session expired") {
		t.Fatalf("err = %v, want the exit's account and the envelope's", a.err)
	}
	wantRecord(t, log, "error", "")
}

func TestRunEndsTheProcessWhenItsCallerGivesUp(t *testing.T) {
	tests := []struct {
		name      string
		ctx       func() (context.Context, context.CancelFunc)
		wantCause string
	}{
		{name: "a canceled caller", ctx: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			return ctx, cancel
		}, wantCause: CauseExitStatus},
		{name: "a caller past its own deadline", ctx: func() (context.Context, context.CancelFunc) {
			return context.WithDeadline(context.Background(), time.Unix(1, 0))
		}, wantCause: CauseTimeout},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, _, log, _ := stepped(t)
			ctx, cancel := tt.ctx()
			defer cancel()

			// Act
			_, err := c.Run(ctx, question("q"))
			c.live.Wait()

			// Assert
			if CauseOf(err) != tt.wantCause {
				t.Fatalf("err = %v, want the %s cause", err, tt.wantCause)
			}
			wantRecord(t, log, "error", "")
			wantRecord(t, log, "info", "")
		})
	}
}

// TestAnAnswerPutsTheExitsBoundInTheTimeoutsPlace pins that a process that
// answered just within its Timeout is given its own time to exit.
func TestAnAnswerPutsTheExitsBoundInTheTimeoutsPlace(t *testing.T) {
	// Arrange
	c, _, _, _ := stepped(t)
	p := newProcess(c, question("q"))
	p.within(time.Hour, errOverdue)
	timeout := p.bound

	// Act
	p.read(okStream)

	// Assert
	if p.bound == timeout || timeout.Stop() {
		t.Fatal("the question's Timeout still bounds a process that answered")
	}
	p.finish()
}

// TestABoundReplacedAsItCameDueEndsNothing pins the bound whose timer had
// already fired when another took its place.
func TestABoundReplacedAsItCameDueEndsNothing(t *testing.T) {
	// Arrange: the first bound is due at once, and its callback waits for the
	// lock this test holds while it puts another in its place.
	c, _, _, _ := stepped(t)
	p := newProcess(c, question("q"))
	other := time.NewTimer(time.Hour)
	defer other.Stop()
	p.within(0, errOverdue)

	// Act
	p.mu.Lock()
	replaced := context.Cause(p.ctx) == nil
	p.bound = other
	p.mu.Unlock()
	p.within(0, errLingering)
	<-p.ctx.Done()

	// Assert: the callback of the first either ran whole before the lock was
	// taken, or found itself replaced.
	if cause := context.Cause(p.ctx); replaced && !errors.Is(cause, errLingering) {
		t.Fatalf("ended by %v, want the standing bound", cause)
	}
}

// TestAnAnswerAtItsTimeoutIsNoFailure pins the answer that was read as its
// process was being ended for lateness: the client's own act, not a fault.
func TestAnAnswerAtItsTimeoutIsNoFailure(t *testing.T) {
	// Arrange
	c, _, log, _ := stepped(t)
	p := newProcess(c, question("q"))
	p.asked = true
	p.end(errOverdue)
	p.read(okStream)

	// Act
	p.collect(errKilled)
	resp, err := p.await(context.Background(), time.Now())

	// Assert
	if err != nil || resp.Text != "ok" {
		t.Fatalf("await = %+v, %v; want the answer", resp, err)
	}
	wantRecord(t, log, "error", "")
	wantRecord(t, log, "info", "a vendor process nobody waits for was ended on purpose")
}

// TestAProcessThatAnswersButNeverExitsIsEnded pins that using the answer
// early leaves no process behind.
func TestAProcessThatAnswersButNeverExitsIsEnded(t *testing.T) {
	// Arrange: the process answers at once and then never exits.
	log := dlog.NewTestLogger()
	c := New(permissiveGuard(t), "fake-claude", discardSpend, log)
	c.exec = func(ctx context.Context, call execCall) error {
		call.line(okStream)
		<-ctx.Done()
		return errKilled
	}
	c.exitBound = time.Millisecond

	// Act
	resp, err := c.Run(context.Background(), question("q"))
	c.live.Wait()

	// Assert
	if err != nil || resp.Text != "ok" {
		t.Fatalf("Run = %+v, %v; want the answer it gave", resp, err)
	}
	wantRecord(t, log, "error", "the vendor process failed after its answer was used")
}

func TestCloseRefusesALaterRunAndPrepare(t *testing.T) {
	// Arrange
	c, _, _, _ := stepped(t)

	// Act
	c.Close()
	_, runErr := c.Run(context.Background(), question("q"))
	_, prepareErr := c.Prepare(question(""))
	refused := newProcess(c, question("q"))
	refused.within(time.Hour, errOverdue)
	_ = c.start(refused, nil, strings.NewReader("q"))

	// Assert
	if refused.bound.Stop() {
		t.Fatal("a refused run's bound still runs")
	}
	if CauseOf(runErr) != CauseExitStatus || prepareErr == nil {
		t.Fatalf("after Close, Run = %v and Prepare = %v; want both refused", runErr, prepareErr)
	}
}

func TestCloseReportsAProcessItCouldNotCollect(t *testing.T) {
	// Arrange: a process whose end never comes while Close waits.
	c, _, log, _ := stepped(t)
	c.closeBound = time.Millisecond
	release, running := make(chan struct{}), make(chan struct{})
	c.exec = func(context.Context, execCall) error {
		close(running)
		<-release
		return nil
	}
	p, err := c.Prepare(question(""))
	if err != nil {
		t.Fatal(err)
	}
	await(t, "the process to run", running)

	// Act
	c.Close()

	// Assert
	wantRecord(t, log, "error", "a vendor process ended at the close was not collected in time")
	close(release)
	await(t, "its end", p.Ended())
}

// prepare answers a prepared process that runs, and its call.
func prepare(t *testing.T, c *Client, p *steppedProcess) (Prepared, execCall) {
	t.Helper()
	ready, err := c.Prepare(question(""))
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return ready, await(t, "the prepared process to run", p.running)
}

// readsItsQuestion makes c's stepped process read its stdin, and hands over
// what it read once its stdin ended. It reads through a copy of its own of the
// pipe's end, as a child holds one of its own.
func readsItsQuestion(t *testing.T, c *Client) <-chan []byte {
	t.Helper()
	asked := make(chan []byte, 1)
	inner := c.exec
	c.exec = func(ctx context.Context, call execCall) error {
		fd, err := syscall.Dup(int(call.stdin.(*os.File).Fd()))
		if err != nil {
			t.Errorf("dup: %v", err)
		}
		go func() {
			theirs := os.NewFile(uintptr(fd), "child stdin")
			defer func() { _ = theirs.Close() }()
			body, _ := io.ReadAll(theirs)
			asked <- body
		}()
		return inner(ctx, call)
	}
	return asked
}

// TestAPreparedProcessIsAskedAsTheTextFormAsks pins that the ready form
// differs from the cold one in how the question is read, and in nothing else.
func TestAPreparedProcessIsAskedAsTheTextFormAsks(t *testing.T) {
	// Arrange
	const prompt = "Line one \"quoted\" <tag> & é\n\n  indented \n"
	c, p, log, _ := stepped(t)
	asked := readsItsQuestion(t, c)
	ready, call := prepare(t, c, p)
	cold := composeArgs(question(prompt), inputText)

	// Act
	got := make(chan answer, 1)
	go func() {
		resp, err := ready.Ask(context.Background(), prompt)
		got <- answer{resp, err}
	}()
	read := await(t, "the question, to its end", asked)
	call.line(initLine)
	call.line(okStream)
	a := await(t, "the answer", got)
	p.exit <- nil
	await(t, "the process's end", ready.Ended())

	// Assert
	if a.err != nil || a.resp.Text != "ok" {
		t.Fatalf("Ask = %+v, %v; want the answer", a.resp, a.err)
	}
	if want := slices.Insert(slices.Clone(cold), 1, "--input-format", "stream-json"); !slices.Equal(call.args, want) {
		t.Fatalf("argv = %q, want the text form's with its input format: %q", call.args, want)
	}
	if !slices.Contains(call.env, "CLAUDE_CONFIG_DIR=/roots/multi") {
		t.Fatal("the prepared process bills no account root")
	}
	var msg struct {
		Type    string
		Message struct{ Role, Content string }
	}
	if err := json.Unmarshal(read, &msg); err != nil || strings.Count(string(read), "\n") != 1 {
		t.Fatalf("stdin = %q (%v), want one message on one line", read, err)
	}
	if msg.Type != "user" || msg.Message.Role != "user" || msg.Message.Content != prompt {
		t.Fatalf("message = %+v, want the prompt verbatim as the user's", msg)
	}
	wantRecord(t, log, "error", "")
}

func TestAPreparedProcessThatEndsBeforeItsQuestion(t *testing.T) {
	tests := []struct {
		name string
		// lines is what it wrote after it was asked.
		lines []string
		// first reports that it ended before it was asked at all.
		first     bool
		wantAsked bool
		wantError string
	}{
		{name: "ended while it waited", first: true, wantError: "a prepared vendor process ended while it waited for its question"},
		{name: "ended as it was asked", wantError: "a prepared vendor process ended as it was asked, before it took the question"},
		{name: "ended having written only what a waiting one does", lines: []string{waitingLine, ""}, wantError: "a prepared vendor process ended as it was asked, before it took the question"},
		{name: "ended with the question taken", lines: []string{initLine}, wantAsked: true},
		{name: "ended with a first line nobody can read", lines: []string{"warning: an update is available"}, wantAsked: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, p, log, _ := stepped(t)
			asked := readsItsQuestion(t, c)
			ready, call := prepare(t, c, p)
			if tt.first {
				p.exit <- errors.New("exit status 1")
				await(t, "the process's end", ready.Ended())
			}

			// Act
			got := make(chan answer, 1)
			go func() {
				resp, err := ready.Ask(context.Background(), "q")
				got <- answer{resp, err}
			}()
			if !tt.first {
				await(t, "the question, to its end", asked)
				for _, l := range tt.lines {
					call.line(l)
				}
				p.exit <- errors.New("exit status 1")
			}
			a := await(t, "Ask to answer", got)

			// Assert
			if unasked := errors.Is(a.err, ErrEndedUnasked); a.err == nil || unasked == tt.wantAsked {
				t.Fatalf("Ask = %v, want ErrEndedUnasked: %v", a.err, !tt.wantAsked)
			}
			if tt.wantAsked && CauseOf(a.err) != CauseExitStatus {
				t.Fatalf("Ask = %v, want the %s cause", a.err, CauseExitStatus)
			}
			wantRecord(t, log, "error", tt.wantError)
		})
	}
}

// TestAskPastItsTimeoutIsATimeout pins that an unanswered ready process is a
// question that failed, never one to ask again.
func TestAskPastItsTimeoutIsATimeout(t *testing.T) {
	// Arrange
	c, _, log, _ := stepped(t)
	req := question("")
	req.Timeout = time.Millisecond
	ready, err := c.Prepare(req)
	if err != nil {
		t.Fatal(err)
	}

	// Act
	_, err = ready.Ask(context.Background(), "q")

	// Assert
	if CauseOf(err) != CauseTimeout {
		t.Fatalf("Ask = %v, want the %s cause", err, CauseTimeout)
	}
	wantRecord(t, log, "error", "")
}

// TestAskEndsTheProcessWhenItsCallerGivesUp pins that a caller that leaves
// takes its ready process with it, and that this is no reason to ask again.
func TestAskEndsTheProcessWhenItsCallerGivesUp(t *testing.T) {
	// Arrange
	c, p, log, _ := stepped(t)
	ready, _ := prepare(t, c, p)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// Act
	_, err := ready.Ask(ctx, "q")
	await(t, "the process's end", ready.Ended())

	// Assert
	if errors.Is(err, ErrEndedUnasked) || CauseOf(err) != CauseExitStatus {
		t.Fatalf("Ask = %v, want the %s cause", err, CauseExitStatus)
	}
	wantRecord(t, log, "error", "")
}

// TestAQuestionNobodyReadsEndsWithTheProcess pins that Ask is bounded while it
// writes: the question fills the pipe, and something still holds the pipe's
// other end after the process is gone.
func TestAQuestionNobodyReadsEndsWithTheProcess(t *testing.T) {
	// Arrange
	c, p, _, _ := stepped(t)
	inner := c.exec
	c.exec = func(ctx context.Context, call execCall) error {
		fd, err := syscall.Dup(int(call.stdin.(*os.File).Fd()))
		if err != nil {
			t.Errorf("dup: %v", err)
		}
		t.Cleanup(func() { _ = syscall.Close(fd) })
		return inner(ctx, call)
	}
	req := question("")
	req.Timeout = time.Millisecond
	ready, err := c.Prepare(req)
	if err != nil {
		t.Fatal(err)
	}
	await(t, "the prepared process to run", p.running)

	// Act
	got := make(chan answer, 1)
	go func() {
		resp, err := ready.Ask(context.Background(), strings.Repeat("x", 1<<20))
		got <- answer{resp, err}
	}()
	a := await(t, "Ask to give up", got)

	// Assert
	if CauseOf(a.err) != CauseTimeout {
		t.Fatalf("Ask = %v, want the %s cause", a.err, CauseTimeout)
	}
}

func TestDiscardEndsThePreparedProcess(t *testing.T) {
	tests := []struct {
		name string
		// exits reports that it exits at its stdin's end, with err.
		exits     bool
		err       error
		wantError string
	}{
		{name: "it exits at its stdin's end", exits: true},
		{name: "it fails as it exits", exits: true, err: errors.New("exit status 1"), wantError: "a discarded vendor process did not exit cleanly"},
		{name: "it never exits, and is killed", wantError: "a discarded vendor process did not exit cleanly"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, p, log, _ := stepped(t)
			c.exitBound = waitBound
			if !tt.exits {
				c.exitBound = time.Millisecond
			}
			ready, _ := prepare(t, c, p)

			// Act
			ready.Discard()
			if tt.exits {
				p.exit <- tt.err
			}
			await(t, "the process's end", ready.Ended())

			// Assert
			wantRecord(t, log, "error", tt.wantError)
		})
	}
}

// TestAPreparedProcessTakesOneClaim pins that it is never reused: one
// question's words cannot reach another's answer.
func TestAPreparedProcessTakesOneClaim(t *testing.T) {
	ask := func(p Prepared) { _, _ = p.Ask(context.Background(), "q") }
	discard := func(p Prepared) { p.Discard() }
	tests := []struct {
		name          string
		first, second func(Prepared)
	}{
		{name: "asked twice", first: ask, second: ask},
		{name: "discarded once asked", first: ask, second: discard},
		{name: "asked once discarded", first: discard, second: ask},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, p, _, _ := stepped(t)
			ready, _ := prepare(t, c, p)
			p.exit <- nil
			tt.first(ready)

			// Act
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				tt.second(ready)
			}()

			// Assert
			if recovered == nil {
				t.Fatal("the second claim did not panic")
			}
		})
	}
}

func TestPrepareRefuses(t *testing.T) {
	tests := []struct {
		name      string
		guard     bool
		req       Request
		wantPanic bool
	}{
		{name: "a site the guard forbids", guard: true, req: question("")},
		{name: "a request that carries its question", req: question("q"), wantPanic: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, p, _, _ := stepped(t)
			if tt.guard {
				c.guard, c.bin = forbiddingGuard(t), DefaultBin
			}

			// Act
			var err error
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_, err = c.Prepare(tt.req)
			}()

			// Assert
			if (recovered != nil) != tt.wantPanic || (!tt.wantPanic && CauseOf(err) != CauseGuardRefused) {
				t.Fatalf("Prepare = %v, panic %v", err, recovered)
			}
			if len(p.running) != 0 {
				t.Fatal("a refused process ran")
			}
		})
	}
}

func TestNewPanicsWithNoLogger(t *testing.T) {
	// Arrange
	defer func() {
		// Assert
		if recover() == nil {
			t.Fatal("New with no logger did not panic")
		}
	}()

	// Act
	New(permissiveGuard(t), "fake-claude", discardSpend, nil)
}

// envHolder makes this test binary the daemon of
// TestAPreparedProcessDoesNotOutliveItsDaemon; its value is the fake vendor.
const envHolder = "ZETTEL_TEST_HEADLESS_HOLDER"

// TestAPreparedProcessDoesNotOutliveItsDaemon kills a process that holds a
// prepared one, as a crash would, and awaits the prepared one's exit. It needs
// real processes: what ends the prepared one is the kernel closing the dead
// holder's pipe.
func TestAPreparedProcessDoesNotOutliveItsDaemon(t *testing.T) {
	if bin := os.Getenv(envHolder); bin != "" {
		c := New(permissiveGuard(t), bin, discardSpend, dlog.NewTestLogger())
		if _, err := c.Prepare(question("")); err != nil {
			t.Fatal(err)
		}
		// Held until it is killed: its own stdin never ends before that.
		_, _ = io.Copy(io.Discard, os.Stdin)
		return
	}
	// Arrange: the vendor holds a FIFO's write end for its whole life, says on
	// it that it runs, and exits at its stdin's end, so the FIFO's end is the
	// vendor's exit.
	vendor := fakeVendor(t, "exec 4> \"$FIFO\"\necho up >&4\nwhile read -r _; do :; done")
	fifo := vendor + ".fifo"
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	holder := exec.Command(os.Args[0], "-test.run=^TestAPreparedProcessDoesNotOutliveItsDaemon$")
	holder.Env = append(os.Environ(), envHolder+"="+vendor, "FIFO="+fifo)
	hold, err := holder.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Close() }()
	if err := holder.Start(); err != nil {
		t.Fatal(err)
	}
	up, gone := make(chan string, 1), make(chan error, 1)
	go func() {
		f, err := os.Open(fifo)
		if err != nil {
			gone <- err
			return
		}
		defer func() { _ = f.Close() }()
		br := bufio.NewReader(f)
		line, _ := br.ReadString('\n')
		up <- line
		_, err = io.Copy(io.Discard, br)
		gone <- err
	}()
	await(t, "the prepared vendor to run", up)

	// Act
	if err := holder.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = holder.Wait()

	// Assert
	if err := await(t, "the prepared vendor to exit", gone); err != nil {
		t.Fatalf("follow the vendor: %v", err)
	}
}

// TestAPreparedProcessAnswersThroughTheProductionExec runs a scripted vendor
// for real: it waits on its stdin, takes the question as one line, and answers
// before it exits, which it does only once the answer was used.
func TestAPreparedProcessAnswersThroughTheProductionExec(t *testing.T) {
	// Arrange: the vendor holds its exit until the FIFO gives it a line. The
	// test holds the FIFO open both ways, so no open of it waits for the other
	// side.
	vendor := fakeVendor(t, `read -r question
printf '%s\n' '`+initLine+`'
case "$question" in *'"content":"the words"'*) printf '%s\n' '`+okStream+`';; esac
read -r _ < "$0.fifo"
exit 0`)
	if err := syscall.Mkfifo(vendor+".fifo", 0o600); err != nil {
		t.Fatal(err)
	}
	release, err := os.OpenFile(vendor+".fifo", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = release.Close() }()
	log := dlog.NewTestLogger()
	c := New(permissiveGuard(t), vendor, discardSpend, log)
	ready, err := c.Prepare(question(""))
	if err != nil {
		t.Fatal(err)
	}

	// Act
	resp, err := ready.Ask(context.Background(), "the words")
	exited := false
	select {
	case <-ready.Ended():
		exited = true
	default:
	}
	if _, err := release.WriteString("exit\n"); err != nil {
		t.Fatal(err)
	}
	await(t, "the vendor's exit", ready.Ended())

	// Assert
	if err != nil || resp.Text != "ok" || exited {
		t.Fatalf("Ask = %+v, %v (exited %v); want the answer while the vendor still ran", resp, err, exited)
	}
	wantRecord(t, log, "error", "")
}
