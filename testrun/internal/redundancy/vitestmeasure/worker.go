package vitestmeasure

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"zettel/logging/clock"
	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/measure"
	"zettel/testrun/internal/redundancy/proc"
)

// Bounds of one worker (js/worker.mjs), none measured yet: the first whole
// measurement sizes them.
const (
	// crewAge is how long a crew serves before it is hired anew, so what its
	// visits leave behind has an end, and the ports others open meanwhile are
	// closed to it. A worker of a run that outlasts it serves for as long again.
	crewAge = 10 * time.Minute
	// endBound is how long one told to end may take.
	endBound = 10 * time.Second
)

// crewWide is what the workers of a crew share.
type crewWide struct {
	// open is what the visits of every worker not yet ended have cost.
	open atomic.Int64
	// longest is the longest visit asked for so far, where that is longer than
	// tests asked together have.
	longest atomic.Int64
}

// lasts notes a visit that may take so long.
func (c *crewWide) lasts(visit time.Duration) {
	for was := c.longest.Load(); int64(visit) > was; was = c.longest.Load() {
		if c.longest.CompareAndSwap(was, int64(visit)) {
			return
		}
	}
}

// tail is how long a worker must have left to be asked for a visit: what the
// longest may take, its file still to load.
func (c *crewWide) tail() time.Duration {
	return firstContact + max(measure.TogetherBound, time.Duration(c.longest.Load())) + time.Minute
}

// plan is what a worker is started with (js/worker.mjs).
type plan struct {
	Package string `json:"package"`
	Config  string `json:"config"`
	// Environment is what its test files run in, "" for the config's own.
	Environment string   `json:"environment"`
	Files       []string `json:"files"`
	Layout      string   `json:"layout"`
	Request     string   `json:"request"`
	Requests    string   `json:"requests"`
	Answers     string   `json:"answers"`
}

// layout is what the workers write of the faults they lay out (js/plugin.mjs).
type layout struct {
	Hash   string `json:"hash"`
	Faults []struct {
		ID    int    `json:"id"`
		File  string `json:"file"`
		Line  int    `json:"line"`
		Col   int    `json:"col"`
		Start int    `json:"start"`
		End   int    `json:"end"`
		Func  string `json:"fn"`
		Op    string `json:"op"`
		Kind  string `json:"kind"`
	} `json:"faults"`
}

// request asks for one visit to one test file (js/runner.mjs).
type request struct {
	Visit int    `json:"visit"`
	File  string `json:"file"`
	// Tests are the ones to run, nil for all of them.
	Tests  []string `json:"tests"`
	Faults []int    `json:"faults"`
	Trace  bool     `json:"trace"`
	// Bound is how long one test or hook may take, in milliseconds.
	Bound int64 `json:"bound"`
	End   bool  `json:"end,omitempty"`
}

// answer is what a worker says: that a test began, or how a visit ended.
type answer struct {
	Visit int    `json:"visit"`
	Began string `json:"began"`
	// Environment is what the worker's test files run in.
	Environment string `json:"environment"`
	Tests       []struct {
		Name  string  `json:"name"`
		Line  int     `json:"line"`
		State string  `json:"state"`
		MS    float64 `json:"ms"`
		Hung  bool    `json:"hung"`
		Error string  `json:"error"`
	} `json:"tests"`
	Errors []struct {
		Message string `json:"message"`
		Hung    bool   `json:"hung"`
	} `json:"errors"`
	// Refused says the fence refused it something, and Node that it started a
	// node, whose modules hold no fault.
	Refused bool `json:"refused"`
	Node    bool `json:"node"`
	// Held is what the worker could not clear after it (js/room.mjs).
	Held []string `json:"held"`
	// Full says it has grown past what one may.
	Full bool `json:"full"`
	// CPU and Wall are the visit's, and Used all the worker spent since the
	// last answer.
	CPU     float64 `json:"cpuMs"`
	Wall    float64 `json:"wallMs"`
	Used    float64 `json:"usedMs"`
	Reached *bits   `json:"reached"`
	Changed *bits   `json:"changed"`
	Loaded  *bits   `json:"loaded"`
	// Gone is this package's own: the worker has ended.
	Gone bool `json:"gone,omitempty"`
}

// bits is a set of faults as a worker spells it: the lowest bit of the first
// byte is fault 1.
type bits []byte

func (b *bits) UnmarshalText(text []byte) error {
	raw, err := base64.StdEncoding.DecodeString(string(text))
	*b = raw
	return err
}

// set is b as wide as n faults.
func (b *bits) set(n int) (redundancy.IndexSet, error) {
	if b == nil || len(*b) != (n+7)/8 {
		return nil, fmt.Errorf("vitestmeasure: a trace is not of the %d faults laid out", n)
	}
	s := redundancy.NewIndexSet(n)
	for i := range n {
		if (*b)[i/8]&(1<<(i%8)) != 0 {
			s.Add(i)
		}
	}
	return s, nil
}

// visited is how a visit ended: with the worker's answer, or without one,
// the worker ended or stopped at the visit's bound.
type visited struct {
	answer
	// Lost says there is no answer, Stalled that the bound ran out, Last is the
	// last test that began, and Output the end of what a lost worker printed.
	Lost, Stalled bool
	Last, Output  string
}

// worker is one long-lived vitest process of a measurement.
type worker struct {
	dir string
	// at is the place it is in. One started for a config's own environment
	// learns which that is from its first answer.
	at       place
	requests *os.File
	answers  *os.File
	said     chan answer
	stop     context.CancelFunc
	// ended is closed once the process and what is left of it are gone; res
	// and err are then how.
	ended chan struct{}
	res   proc.Result
	err   error
	// told says a visit already answered err.
	told bool

	visits int
	// cpu is what its visits have cost so far.
	cpu  time.Duration
	crew *crewWide
	// since is when it was hired, and life how long its process may take: twice a
	// crew's age, and the longest visit known of then (serves).
	since time.Time
	life  time.Duration
	// loaded are the test files whose modules it has transformed.
	loaded map[string]bool
	// seats are its core seats, which it needs to serve and not between, and
	// back gives them back (hold, release).
	seats *proc.Holder
	back  func(cpu, wall time.Duration) error
	// serving is when it was given them, and charged what of its CPU its holds
	// so far were counted.
	serving time.Time
	charged time.Duration
	// marked says a test has run in it, so it may hold what that left, and
	// held is what one is known to have, "" for nothing.
	marked bool
	held   string
	// full says it has grown past what one may.
	full bool
}

// nodeProgram is what a worker runs.
const nodeProgram = "node"

// hire starts a worker in dir, which it makes, once it holds the core seats
// it is to serve with, for which it waits no longer than job lasts, and has it live
// no longer than ctx. env is the process's own. The pipes stay open at this end for reading and writing both, so opening one
// never waits for the worker, and its death never fails a write.
func hire(job, ctx context.Context, run func(context.Context, proc.Cmd) (proc.Result, error), crew *crewWide, seats *proc.Holder, script, dir string, p plan, env []string) (_ *worker, err error) {
	w := &worker{dir: dir, at: place{p.Config, p.Environment}, crew: crew, life: 2*crewAge + crew.tail(), said: make(chan answer), ended: make(chan struct{}), loaded: map[string]bool{}, seats: seats}
	if err := w.hold(job); err != nil {
		return nil, err
	}
	ctx, stop := context.WithCancel(ctx)
	w.since, w.stop = time.Now(), stop
	defer func() {
		if err != nil {
			err = errors.Join(err, w.back(0, 0))
			stop()
			for _, f := range []*os.File{w.requests, w.answers} {
				if f != nil {
					f.Close()
				}
			}
		}
	}()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("vitestmeasure: %w", err)
	}
	p.Request, p.Requests, p.Answers = filepath.Join(dir, "request.json"), filepath.Join(dir, "requests"), filepath.Join(dir, "answers")
	for _, pipe := range []struct {
		path string
		file **os.File
	}{{p.Requests, &w.requests}, {p.Answers, &w.answers}} {
		if err := syscall.Mkfifo(pipe.path, 0o600); err != nil {
			return nil, fmt.Errorf("vitestmeasure: make the pipe %s: %w", pipe.path, err)
		}
		if *pipe.file, err = os.OpenFile(pipe.path, os.O_RDWR, 0); err != nil {
			return nil, fmt.Errorf("vitestmeasure: %w", err)
		}
	}
	b, err := json.Marshal(p)
	if err != nil {
		return nil, fmt.Errorf("vitestmeasure: encode a worker's plan: %w", err)
	}
	planned := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(planned, b, 0o644); err != nil {
		return nil, fmt.Errorf("vitestmeasure: %w", err)
	}
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		w.res, w.err = run(ctx, proc.Cmd{Dir: p.Package, Path: nodeProgram, Args: []string{script, planned}, Env: append(seats.Env(), env...), Timeout: w.life})
		// The last line of the pipe, and what ends the reading of it.
		_, werr := w.answers.Write([]byte("\n{\"gone\":true}\n"))
		w.err = errors.Join(w.err, werr)
	}()
	go w.listen(ran)
	return w, nil
}

// hold waits for the worker's core seats, for no longer than ctx lasts.
func (w *worker) hold(ctx context.Context) (err error) {
	if w.back, err = w.seats.Hold(ctx); err != nil {
		return fmt.Errorf("vitestmeasure: %w", err)
	}
	w.serving = time.Now()
	return nil
}

// release gives them back, saying what the worker used for them. WHAT IT USED
// BETWEEN TWO HOLDS COUNTS TO THE LATER, being no other's to answer for.
func (w *worker) release() error {
	spent := w.cpu
	if !w.alive() {
		// All of it, what the visit that ended it never told included.
		spent = max(spent, w.res.CPU)
	}
	cpu := spent - w.charged
	w.charged = spent
	return w.back(cpu, time.Since(w.serving))
}

// listen reads what the worker says until it is gone, which ran says.
func (w *worker) listen(ran <-chan struct{}) {
	defer func() {
		<-ran
		close(w.ended)
		close(w.said)
	}()
	lines := bufio.NewReaderSize(w.answers, 1<<16)
	for {
		line, err := lines.ReadBytes('\n')
		var a answer
		if err == nil {
			err = json.Unmarshal(line, &a)
		}
		switch {
		case a.Gone:
			return
		case errors.Is(err, io.EOF) || errors.Is(err, os.ErrClosed):
			return
		case err != nil:
			// A line the worker's end cut short, or the empty one after it.
			continue
		}
		w.said <- a
	}
}

// visit asks for one visit and waits for its answer, for no longer than
// limit. A worker that does not answer is stopped.
func (w *worker) visit(ctx context.Context, r request, limit time.Duration) (visited, error) {
	w.visits++
	r.Visit, w.marked = w.visits, w.marked || r.Tests == nil || len(r.Tests) > 0
	if err := w.ask(r); err != nil {
		return visited{}, err
	}
	timer := clock.System{}.NewTimer(limit)
	defer timer.Stop()
	v := visited{Lost: true}
	for {
		select {
		case a, ok := <-w.said:
			switch {
			case !ok:
				v.Refused, v.Output = notPermitted(w.res), tail(w.res)
				return v, w.failed(ctx)
			case a.Visit != r.Visit:
				continue
			case a.Began != "":
				v.Last = a.Began
				continue
			}
			cost := millis(a.Used)
			w.held, w.full = strings.Join(a.Held, ", "), a.Full
			w.at.environment = cmp.Or(w.at.environment, a.Environment)
			w.cpu += cost
			w.crew.open.Add(int64(cost))
			return visited{answer: a, Last: v.Last}, nil
		case <-timer.C:
			v.Stalled = true
			w.kill()
			v.Refused, v.Output = notPermitted(w.res), tail(w.res)
			return v, nil
		case <-ctx.Done():
			w.kill()
			return v, fmt.Errorf("vitestmeasure: interrupted: %w", context.Cause(ctx))
		}
	}
}

// ask writes the request, then says it is there.
func (w *worker) ask(r request) error {
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("vitestmeasure: encode a request: %w", err)
	}
	if err := os.WriteFile(filepath.Join(w.dir, "request.json"), b, 0o644); err != nil {
		return fmt.Errorf("vitestmeasure: %w", err)
	}
	if _, err := w.requests.Write([]byte("\n")); err != nil {
		return fmt.Errorf("vitestmeasure: tell a worker of its request: %w", err)
	}
	return nil
}

// failed is why a worker that ended on its own is no verdict on a fault: it
// could not be run, or never served. nil where a visit may have ended it.
func (w *worker) failed(ctx context.Context) error {
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("vitestmeasure: interrupted: %w", context.Cause(ctx))
	case w.err != nil:
		w.told = true
		return w.err
	case w.res.TimedOut:
		// Its life ran out, which is no test's doing.
		return fmt.Errorf("vitestmeasure: a worker outlived the %s one may, %d visits in", w.life, w.visits)
	case w.visits == 1:
		return fmt.Errorf("vitestmeasure: a worker ended before it served anything (exit %d):\n%s", w.res.Exit, tail(w.res))
	}
	return nil
}

// alive says it can be asked for another visit.
func (w *worker) alive() bool {
	select {
	case <-w.ended:
		return false
	default:
		return true
	}
}

// kill ends the process at once.
func (w *worker) kill() {
	w.stop()
	for range w.said {
	}
	<-w.ended
}

// retire ends the worker, by itself where it still can. One that holds
// something would only wait for it.
func (w *worker) retire() error {
	if w.serves() {
		if err := w.ask(request{End: true}); err != nil {
			return errors.Join(err, w.close())
		}
		timer := clock.System{}.AfterFunc(endBound, w.stop)
		defer timer.Stop()
		for range w.said {
		}
	}
	return w.close()
}

// close ends the worker at once, and says what went wrong as it ended, but for
// what a visit answered already.
func (w *worker) close() error {
	w.kill()
	w.crew.open.Add(-int64(w.cpu))
	err := w.err
	if w.told || errors.Is(err, context.Canceled) { // stopped, by kill
		err = nil
	}
	return errors.Join(err, w.requests.Close(), w.answers.Close(), os.RemoveAll(w.dir))
}

// notPermitted says a process that is gone was refused something, as far as it
// said so.
func notPermitted(res proc.Result) bool {
	return strings.Contains(strings.ToLower(res.Text()), "operation not permitted")
}

// tail is the end of a process's output.
func tail(res proc.Result) string {
	lines := res.Lines
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	return proc.Result{Lines: lines}.Text()
}

// crew is the workers of a measurement: one for each job, of each place the
// test files run in, since a worker is in one for good.
type crew struct {
	// hire starts the nth worker once it holds its core seats, for which it
	// waits as long as ctx lasts.
	hire func(ctx context.Context, n int, at place) (*worker, error)
	// refresh is run between two crews, while no worker lives.
	refresh func() error
	// gate is held while a job waits for a seat, so one of them can empty them
	// all to hire the crew anew.
	gate  sync.Mutex
	seats chan struct{}

	mu    sync.Mutex // guards what follows
	idle  map[place][]*worker
	hired int
	since time.Time
	// broke is why core seats could not be given back, told to who asks next.
	broke error
}

func newCrew(jobs int, hire func(ctx context.Context, n int, at place) (*worker, error), refresh func() error) *crew {
	c := &crew{hire: hire, refresh: refresh, seats: make(chan struct{}, jobs), idle: map[place][]*worker{}, since: time.Now()}
	for range jobs {
		c.seats <- struct{}{}
	}
	return c
}

// seat is what a job holds of the crew, with the worker it has there.
type seat struct {
	crew *crew
	w    *worker
	// asked says only a fresh worker will do, and mixed that one the seat had
	// was not.
	asked, mixed bool
}

// seat takes a seat with a worker of that place. The caller leaves it, and
// takes no other until then.
func (c *crew) seat(ctx context.Context, at place, fresh bool) (*seat, error) {
	w, err := c.take(ctx, at, fresh)
	if err != nil {
		return nil, err
	}
	return &seat{crew: c, w: w, asked: fresh, mixed: w.marked}, nil
}

// fresh says every worker the seat had ran no test before it.
func (s *seat) fresh() bool { return !s.mixed }

// change gives the seat another worker of its place.
func (s *seat) change(ctx context.Context, fresh bool) error {
	at := s.w.at
	s.leave()
	w, err := s.crew.take(ctx, at, fresh)
	if err != nil {
		return err
	}
	s.w, s.mixed = w, s.mixed || w.marked
	return nil
}

// leave gives the seat up, where a change did not already.
func (s *seat) leave() {
	if s.w != nil {
		s.crew.free(s.w)
	}
	s.w = nil
}

// take is a free worker of that place, one that ran no test before where
// only a fresh one will do. The caller frees it, and takes no other until then.
func (c *crew) take(ctx context.Context, at place, fresh bool) (*worker, error) {
	if err := c.sit(ctx); err != nil {
		return nil, err
	}
	w, err := c.pick(ctx, at, fresh)
	if err != nil {
		c.seats <- struct{}{}
	}
	return w, err
}

// sit waits for a seat, hiring the crew anew first where it has served its
// time.
func (c *crew) sit(ctx context.Context) error {
	c.gate.Lock()
	defer c.gate.Unlock()
	if err := c.empty(ctx, 1); err != nil {
		return err
	}
	if time.Since(c.since) <= crewAge {
		return nil
	}
	if err := c.empty(ctx, cap(c.seats)-1); err != nil {
		c.seats <- struct{}{}
		return err
	}
	err := errors.Join(c.dismiss(), c.refresh())
	c.since = time.Now()
	for range cap(c.seats) - 1 {
		c.seats <- struct{}{}
	}
	if err != nil {
		c.seats <- struct{}{}
	}
	return err
}

// empty takes n seats, or none of them where ctx ends first: another job failed,
// or the measurement was interrupted.
func (c *crew) empty(ctx context.Context, n int) error {
	for i := range n {
		select {
		case <-c.seats:
		case <-ctx.Done():
			for range i {
				c.seats <- struct{}{}
			}
			return fmt.Errorf("vitestmeasure: waited for a worker: %w", context.Cause(ctx))
		}
	}
	return nil
}

// pick is an idle worker that can serve, the last that did, or one hired. It
// holds its core seats until it is freed.
func (c *crew) pick(ctx context.Context, at place, fresh bool) (*worker, error) {
	for {
		w, err := c.waiting(at, fresh)
		if err != nil {
			return nil, err
		}
		if w == nil {
			return c.another(ctx, at)
		}
		if err := w.hold(ctx); err != nil {
			return nil, errors.Join(err, w.close())
		}
		if w.serves() {
			return w, nil
		}
		// Its time ran out as it waited for its seats.
		if err := errors.Join(w.release(), w.retire()); err != nil {
			return nil, err
		}
	}
}

// waiting takes the idle worker that served last off the idle ones, nil where
// none can serve.
func (c *crew) waiting(at place, fresh bool) (*worker, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.broke; err != nil {
		c.broke = nil
		return nil, err
	}
	idle := c.idle[at]
	for i := len(idle) - 1; i >= 0; i-- {
		if w := idle[i]; w.serves() && !(fresh && w.marked) {
			c.idle[at] = slices.Delete(idle, i, i+1)
			return w, nil
		}
	}
	return nil, nil
}

// another hires a worker. For each hired one an idle one goes, so no place has
// more than there are jobs: one that can serve nobody, where there is one.
func (c *crew) another(ctx context.Context, at place) (*worker, error) {
	c.mu.Lock()
	var gone *worker
	if idle := c.idle[at]; len(idle) > 0 {
		n := max(0, slices.IndexFunc(idle, func(w *worker) bool { return !w.serves() }))
		// Read first: Delete clears the slot it frees.
		gone = idle[n]
		c.idle[at] = slices.Delete(idle, n, n+1)
	}
	c.hired++
	n := c.hired
	c.mu.Unlock()
	if gone != nil {
		if err := gone.retire(); err != nil {
			return nil, err
		}
	}
	return c.hire(ctx, n, at)
}

func (c *crew) free(w *worker) {
	err := w.release()
	c.mu.Lock()
	c.broke = errors.Join(c.broke, err)
	c.idle[w.at] = append(c.idle[w.at], w)
	c.mu.Unlock()
	c.seats <- struct{}{}
}

// dismiss ends every worker. No job may hold one.
func (c *crew) dismiss() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	errs := []error{c.broke}
	c.broke = nil
	for _, idle := range c.idle {
		for _, w := range idle {
			errs = append(errs, w.retire())
		}
	}
	clear(c.idle)
	return errors.Join(errs...)
}

func workerDir(scratch string, n int) string {
	return filepath.Join(WorkersDir(scratch), strconv.Itoa(n))
}
