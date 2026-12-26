package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/inflight"
	"zettel/logging/clock"
)

// opProcess files the records of a vendor process's end that no caller is
// told: the client is their one owner.
const opProcess = "daemon.headless.process"

// exitBound is how long a process with nothing left to do may take to exit:
// one that answered, or one whose stdin ended unasked. The second, still
// starting, finishes starting first, so the bound covers a whole cold start:
// 1.91s was the slowest timed by hand to the CLI's first line (2026-12-23),
// and this is twice that. In four rounds at load averages of 28 to 35 one
// discarded as it was started was gone within 0.29s, one discarded waiting
// within 19ms, and one that answered within 22ms of its answer.
const exitBound = 4 * time.Second

// collectBound is how long Close waits for the processes it killed. A killed
// CLI was collected within 4ms in each of four rounds at load averages of 28
// to 35 (2026-12-23), so what this bounds is an exiting daemon's goroutines
// getting to run: 173ms at worst over 65 exits (streamEndBound in
// cmd/zettel), and this is about two and a half times that.
const collectBound = 450 * time.Millisecond

// Why the client ends a process it started. A process none of them ended,
// ended by itself.
var (
	// errClosing is the client's own Close.
	errClosing = errors.New("the headless client is closing")
	// errOverdue is a run past its Request's Timeout.
	errOverdue = fmt.Errorf("the run is past its timeout: %w", context.DeadlineExceeded)
	// errLingering is a process past exitBound.
	errLingering = errors.New("the process had nothing left to do and did not exit")
)

// callerGoneError is the caller's context ending before the answer.
type callerGoneError struct{ cause error }

func (e *callerGoneError) Error() string { return "the caller gave up: " + e.cause.Error() }
func (e *callerGoneError) Unwrap() error { return e.cause }

// process is one vendor process, from its start to its collection.
//
// ITS ANSWER AND ITS END ARE TWO EVENTS. `answered` closes when the stream's
// result line states an answer, which is when the caller takes it; the CLI
// then takes a few hundred milliseconds more to exit, and nobody waits for
// that. `ended` closes once the process has exited, with its status, its
// stderr and the rest of its stream read. An error result is no answer: it
// waits for the end, whose account says why.
//
// EVERY FAILURE HAS ONE OWNER. Until it answered, a process's failure is
// answered to its caller. After that, or while no question was asked, there
// is no caller to tell, and the client records it (recordEnd).
type process struct {
	c         *Client
	site      string
	configDir string
	model     string
	// ctx is the process's own lifetime, under the client's: its caller's
	// context ends it only until it answered.
	ctx context.Context
	end context.CancelCauseFunc

	answered chan struct{}
	ended    chan struct{}

	// out and hasAnswer are the reading goroutine's alone until answered
	// closes for text, and until ended closes for the rest.
	out       stream
	hasAnswer bool
	text      string
	// err is why the process failed, nil for a clean exit; cut is why the
	// client ended it, nil when it ended by itself. Both are set before ended
	// closes.
	err error
	cut error

	mu sync.Mutex
	// asked reports that a question was handed over, or is about to be;
	// discarded that none ever will be; over that the end was recorded.
	asked, discarded, over bool
	// bound ends the process past its time, nil until one is set: past its
	// Timeout until it answers, past exitBound once it has nothing left to do.
	bound clock.Callback
}

func newProcess(c *Client, req Request) *process {
	p := &process{c: c, site: req.Site, configDir: req.ConfigDir, model: req.Model,
		answered: make(chan struct{}), ended: make(chan struct{})}
	p.ctx, p.end = context.WithCancelCause(c.life)
	return p
}

// start runs p with args and stdin, counted until it is collected. A stdin
// that can be closed is the child's alone: this daemon's copy closes once the
// child runs, or never did. A closed client refuses.
func (c *Client) start(p *process, args []string, stdin io.Reader) error {
	handOver := func() {
		if own, ok := stdin.(io.Closer); ok {
			// The second close, after a start, finds it closed.
			_ = own.Close()
		}
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		handOver()
		p.finish()
		return &Error{Cause: CauseExitStatus, Detail: errClosing.Error()}
	}
	c.live.Add(1)
	c.mu.Unlock()
	env := os.Environ()
	if p.configDir != "" {
		env = append(env, "CLAUDE_CONFIG_DIR="+p.configDir)
	}
	// ITS WAIT FOR A QUESTION IS NO WORK IN FLIGHT, so the goroutine is not
	// counted: whoever asks counts it until it ended.
	inflight.Standing(func() {
		defer c.live.Done()
		exited := c.exec(p.ctx, execCall{bin: c.bin, args: args, env: env, stdin: stdin, started: handOver, line: p.read})
		handOver()
		p.collect(exited)
	})
	return nil
}

// read takes one line of the process's stdout. The first result that is an
// answer is handed over at once, its calls counted before it.
func (p *process) read(line string) {
	p.out.read(line)
	if p.hasAnswer || p.out.err != nil || p.out.result == nil || p.out.result.IsError {
		return
	}
	p.tellSpend()
	p.text = p.out.result.Result
	p.hasAnswer = true
	close(p.answered)
	p.within(p.c.exitBound, errLingering)
}

// tellSpend counts the calls stated since it last ran, so each is counted
// once: at the answer, and at the end for a run that gave none, since a run
// that failed after its calls still spent them.
func (p *process) tellSpend() {
	calls := p.out.untold()
	if len(calls) == 0 {
		return
	}
	if unended := p.out.unended(); unended > 0 {
		p.c.log.Debug(opProcess, "vendor calls never stated their final output; they are counted at the output their response opened with", dlog.Context{
			"site": p.site, "calls": len(p.out.calls), "unended": unended,
		})
	}
	p.c.spend(effectiveConfigDir(p.configDir), calls)
}

// collect takes the process's end: exited is why it failed, nil for a clean
// exit.
func (p *process) collect(exited error) {
	p.tellSpend()
	p.err = exited
	p.cut = context.Cause(p.ctx)
	asked, discarded := p.finish()
	p.recordEnd(asked, discarded)
	close(p.ended)
}

// finish lets go of what a process that runs no more still holds, its bound
// and its lifetime, and answers what became of it.
func (p *process) finish() (asked, discarded bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.over = true
	if p.bound != nil {
		p.bound.Stop()
	}
	p.end(nil)
	return p.asked, p.discarded
}

// within ends the process with why, unless it ends by itself first within d.
// It takes the place of the bound set before it, one already due included.
func (p *process) within(d time.Duration, why error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.over {
		return
	}
	if p.bound != nil {
		p.bound.Stop()
	}
	var bound clock.Callback
	bound = clock.System{}.AfterFunc(d, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.bound == bound {
			p.end(why)
		}
	})
	p.bound = bound
}

// recordEnd records the end of a process whose failure no caller is told. A
// process the client cut short on purpose is INFO; anything else is a vendor
// CLI that failed on its own, at ERROR.
func (p *process) recordEnd(asked, discarded bool) {
	failure := errors.Join(p.err, p.out.err)
	waiting := !asked && !discarded
	if (asked && !p.hasAnswer) || (failure == nil && !waiting) {
		// Its caller is told, or there is nothing to tell.
		return
	}
	fields := p.account(failure)
	var gone *callerGoneError
	switch {
	case errors.Is(p.cut, errClosing), errors.As(p.cut, &gone), errors.Is(p.cut, errOverdue):
		// An answer that came as its Timeout did was still the answer.
		p.c.log.Info(opProcess, "a vendor process nobody waits for was ended on purpose", fields)
	case waiting:
		p.c.log.Error(opProcess, "a prepared vendor process ended while it waited for its question", fields)
	case discarded:
		p.c.log.Error(opProcess, "a discarded vendor process did not exit cleanly", fields)
	default:
		p.c.log.Error(opProcess, "the vendor process failed after its answer was used", fields)
	}
}

// account is the fields of a record of an ended process: whose it was, its
// failure, and why the client ended it when it did.
func (p *process) account(failure error) dlog.Context {
	fields := dlog.Context{"site": p.site, "config_dir": p.configDir}
	if failure != nil {
		fields["cause"] = failure.Error()
	}
	if p.cut != nil {
		fields["ended_by"] = p.cut.Error()
	}
	return fields
}

// await answers the question asked at started: at the result line, or with
// why the process ended without an answer. The caller's ctx ending ends the
// process.
func (p *process) await(ctx context.Context, started time.Time) (Response, error) {
	unwatch := context.AfterFunc(ctx, func() { p.end(&callerGoneError{cause: context.Cause(ctx)}) })
	defer unwatch()
	select {
	case <-p.answered:
	case <-p.ended:
	}
	// BOTH MAY HAVE HAPPENED: an answer that arrived is the answer, whatever
	// the process did after it, which the end recorded.
	select {
	case <-p.answered:
		return Response{Text: p.text, Model: p.model, Duration: p.c.now().Sub(started)}, nil
	default:
	}
	return Response{}, p.failure()
}

// failure is why an ended process that gave no answer failed.
func (p *process) failure() error {
	if p.err != nil {
		// A DEADLINE IS ITS OWN CAUSE. exec reports a killed child as a plain
		// exit failure, so why the client ended it is what distinguishes "the
		// model took too long" from "the CLI fell over", and the two need
		// different remedies.
		if errors.Is(p.cut, context.DeadlineExceeded) {
			return &Error{Cause: CauseTimeout, Detail: p.err.Error()}
		}
		return &Error{Cause: CauseExitStatus, Detail: p.err.Error() + exitAccount(p.out.result, p.out.said.String())}
	}
	_, err := resultOf(p.out.result, p.out.err)
	return &Error{Cause: CauseUnreadableEnvelope, Detail: err.Error()}
}

// prepared is a process waiting for its question on a pipe this daemon holds
// the only write end of. THE PIPE IS WHAT KEEPS IT FROM OUTLIVING THE DAEMON:
// the kernel closes it however the daemon ends, and the CLI exits at its
// stdin's end.
type prepared struct {
	*process
	stdin   *os.File
	timeout time.Duration
}

// Prepare implements Preparer.
func (c *Client) Prepare(req Request) (Prepared, error) {
	if req.Prompt != "" {
		panic(fmt.Sprintf("headless: a process prepared for site %q was given its question; ask it", req.Site))
	}
	if err := c.permit(req); err != nil {
		return nil, err
	}
	theirs, ours, err := os.Pipe()
	if err != nil {
		return nil, &Error{Cause: CauseExitStatus, Detail: fmt.Sprintf("make the prepared process's stdin: %v", err)}
	}
	p := newProcess(c, req)
	if err := c.start(p, composeArgs(req, inputStreamJSON), theirs); err != nil {
		return nil, errors.Join(err, ours.Close())
	}
	return &prepared{process: p, stdin: ours, timeout: req.Timeout}, nil
}

// claim marks the process as asked or discarded, whichever set says, and
// reports whether it is still there to be. A second claim is a caller's bug.
func (p *prepared) claim(set func()) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.asked || p.discarded {
		panic(fmt.Sprintf("headless: the prepared process for site %q was already asked or discarded", p.site))
	}
	set()
	return !p.over
}

// Ask implements Prepared.
func (p *prepared) Ask(ctx context.Context, prompt string) (Response, error) {
	line := questionLine(prompt)
	if !p.claim(func() { p.asked = true }) {
		return Response{}, errors.Join(ErrEndedUnasked, p.stdin.Close())
	}
	started := p.c.now()
	p.within(p.timeout, errOverdue)
	inflight.Go(func() { <-p.ended })
	unwatch := context.AfterFunc(ctx, func() { p.end(&callerGoneError{cause: context.Cause(ctx)}) })
	defer unwatch()
	// A question larger than the pipe waits for its reader, and a process the
	// CLI left behind may hold the pipe open past the CLI's own end, so the
	// end of the process ends the write. A stdin already closed refuses the
	// deadline and has no write to end.
	unblock := context.AfterFunc(p.ctx, func() { _ = p.stdin.SetWriteDeadline(time.Unix(1, 0)) })
	defer unblock()
	// The question's end is stdin's: the CLI answers it and exits. A write
	// the process did not live to take shows in how it ended, below.
	_, writeErr := p.stdin.Write(line)
	writeErr = errors.Join(writeErr, p.stdin.Close())
	resp, err := p.await(ctx, started)
	if err == nil || p.cut != nil || p.out.begun {
		return resp, err
	}
	// THE CLI SAYS `init` ONCE IT HAS A QUESTION, before it asks the model
	// (CLI 2.1.357, 2026-12-23), so a process that ended by itself short of it
	// (stream.begun) never asked. Any other may have, and asking again could
	// bill the question twice.
	p.c.log.Error(opProcess, "a prepared vendor process ended as it was asked, before it took the question", p.account(errors.Join(writeErr, err)))
	return Response{}, ErrEndedUnasked
}

// Discard implements Prepared: the CLI exits at its stdin's end, and is
// killed if it has not within exitBound.
func (p *prepared) Discard() {
	if p.claim(func() { p.discarded = true }) {
		p.within(p.c.exitBound, errLingering)
	}
	if err := p.stdin.Close(); err != nil {
		p.end(err)
	}
}

// Ended implements Prepared.
func (p *prepared) Ended() <-chan struct{} { return p.ended }

// questionLine is prompt as the one message a stream-json process reads: the
// same user message the text form makes of the same words. The requests the
// CLI sent for the two forms were identical, checked against a local stand-in
// for the API (CLI 2.1.357, 2026-12-23).
func questionLine(prompt string) []byte {
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	line, err := json.Marshal(struct {
		Type    string  `json:"type"`
		Message message `json:"message"`
	}{Type: "user", Message: message{Role: "user", Content: prompt}})
	if err != nil {
		panic(fmt.Sprintf("headless: a message of plain strings did not marshal: %v", err))
	}
	return append(line, '\n')
}
