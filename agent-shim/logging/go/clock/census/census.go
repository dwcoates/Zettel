// Package census writes down the timers a test run sits through: each timer
// that FIRED, each ticker's ticks and each timeout that EXPIRED on its own
// deadline, by kind and by the function that armed it, with how long it was. A
// wait that ended on its event before its deadline writes nothing.
//
// clock.System is the one writer (it records when Env names a file) and the
// test runner the one reader (Read, after the unit ends).
//
// ONE FILE HOLDS A WHOLE PROCESS TREE. The runner names one file per unit, and
// the test binary and every daemon, store and sidecar it starts inherit the
// name. Each process appends one line for each site the first time that site
// fires, and from then on rewrites that line's numbers in place, so the file
// grows with the sites and never with the fires.
//
// A COUNT IS IN THE KERNEL BEFORE Add RETURNS, by one write call, so a process
// that is SIGKILLed or leaves through os.Exit loses none of the counts it
// made. There is no flush to miss.
package census

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Env names the file a process writes its census into. The test runner sets
// it for every Go unit; unset, nothing is recorded.
const Env = "ZETTEL_TEST_TIMER_CENSUS_OUT"

// Kind is how a wait was armed. It is a closed vocabulary, the `kind` label of
// the metrics the census becomes.
type Kind string

const (
	// Timer is a channel timer (NewTimer).
	Timer Kind = "timer"
	// After is a channel nobody can stop (After), so it is counted as fired
	// whether or not anyone was still waiting on it.
	After Kind = "after"
	// AfterFunc is a callback that ran.
	AfterFunc Kind = "after_func"
	// Ticker is one tick of a ticker.
	Ticker Kind = "ticker"
	// Timeout is a context that ended at its timeout (WithTimeout).
	Timeout Kind = "timeout"
	// Deadline is a context that ended at its deadline (WithDeadline).
	Deadline Kind = "deadline"
)

var kinds = map[Kind]bool{Timer: true, After: true, AfterFunc: true, Ticker: true, Timeout: true, Deadline: true}

// Count is what fired at one site: how many times, how long the waits were
// together, and how long the longest of them was.
type Count struct {
	Kind    Kind
	Site    string
	Fires   int64
	Waited  time.Duration
	Longest time.Duration
}

// site keys one line.
type site struct {
	kind Kind
	name string
}

// entry is a site's line in the file: where it starts, and what it says.
type entry struct {
	offset int64
	fires  int64
	waited time.Duration
	// lengths is how many waits of each length are counted, so that the longest
	// is known again once a longer one is withdrawn. A site asks for few
	// lengths, however often it fires.
	lengths map[time.Duration]int64
	// longest is the longest of them, 0 with none.
	longest time.Duration
}

// add counts fires more waits of length d, or takes back as many when fires is
// negative.
func (e *entry) add(fires int64, d time.Duration) {
	e.fires += fires
	e.waited += time.Duration(fires) * d
	e.lengths[d] += fires
	if e.lengths[d] != 0 {
		e.longest = max(e.longest, d)
		return
	}
	delete(e.lengths, d)
	if d == e.longest {
		e.longest = 0
		for left := range e.lengths {
			e.longest = max(e.longest, left)
		}
	}
}

// Recorder writes one process's census.
type Recorder struct {
	mu sync.Mutex
	// appends adds a site's line at the end of the file, wherever the other
	// processes writing it have moved that to; updates rewrites a line in
	// place, which a descriptor opened for appending cannot do.
	appends, updates *os.File
	entries          map[site]*entry
}

// FromEnv is the recorder the environment asks for, or nil when it names no
// file. A named file that cannot be opened is a broken run, so it panics at
// the process's start rather than leave the run a census that is missing a
// process.
func FromEnv(getenv func(string) string) *Recorder {
	path := getenv(Env)
	if path == "" {
		return nil
	}
	r, err := Open(path)
	if err != nil {
		panic(err)
	}
	return r
}

// Open starts this process's census in the file at path.
func Open(path string) (*Recorder, error) {
	appends, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, fmt.Errorf("census: open the timer census to append: %w", err)
	}
	updates, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		return nil, errors.Join(fmt.Errorf("census: open the timer census to update: %w", err), appends.Close())
	}
	return &Recorder{appends: appends, updates: updates, entries: map[site]*entry{}}, nil
}

// Close lets go of the file. A process that records until it ends never needs
// to call it.
func (r *Recorder) Close() error { return errors.Join(r.appends.Close(), r.updates.Close()) }

// Add records that a wait of length d, armed at name, reached its end.
func (r *Recorder) Add(kind Kind, name string, d time.Duration) error {
	return r.count(kind, name, 1, d)
}

// Withdraw takes back one Add of the same wait: it had been counted as it came
// due, and then was stopped before anyone was told.
func (r *Recorder) Withdraw(kind Kind, name string, d time.Duration) error {
	return r.count(kind, name, -1, d)
}

// count adds fires waits of length d; a length below none is none.
func (r *Recorder) count(kind Kind, name string, fires int64, d time.Duration) error {
	d = max(d, 0)
	if !kinds[kind] {
		return fmt.Errorf("census: %q is no kind of wait", kind)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	key := site{kind: kind, name: name}
	e, known := r.entries[key]
	if !known {
		e = &entry{lengths: map[time.Duration]int64{}}
	}
	e.add(fires, d)
	line, err := encode(key, e)
	if err != nil {
		return err
	}
	if known {
		if _, err := r.updates.WriteAt(line, e.offset); err != nil {
			return fmt.Errorf("census: update the timer census for %s: %w", name, err)
		}
		return nil
	}
	if _, err := r.appends.Write(line); err != nil {
		return fmt.Errorf("census: append %s to the timer census: %w", name, err)
	}
	// The kernel moved this descriptor to the end of ITS OWN append, so what
	// another process appended since does not shift the answer.
	end, err := r.appends.Seek(0, io.SeekCurrent)
	if err != nil {
		return fmt.Errorf("census: find %s's line in the timer census: %w", name, err)
	}
	e.offset = end - int64(len(line))
	r.entries[key] = e
	return nil
}

// line is a site's line as the file holds it.
type line struct {
	Kind         Kind   `json:"kind"`
	Site         string `json:"site"`
	Fires        int64  `json:"fires"`
	WaitedNanos  int64  `json:"waited_ns"`
	LongestNanos int64  `json:"longest_ns"`
}

// encode is a site's line. Its numbers are padded to the width of the widest
// int64, so a line keeps its length as they grow and is rewritten in place.
func encode(key site, e *entry) ([]byte, error) {
	name, err := json.Marshal(key.name)
	if err != nil {
		return nil, fmt.Errorf("census: encode the site %q: %w", key.name, err)
	}
	return fmt.Appendf(nil, "{\"kind\":%q,\"site\":%s,\"fires\":%20d,\"waited_ns\":%20d,\"longest_ns\":%20d}\n",
		string(key.kind), name, e.fires, int64(e.waited), int64(e.longest)), nil
}

// Read answers what every process that wrote the file at path counted, summed
// by site with the longest wait of any of them, in the order of kind and site. A file nobody made, or one no timer
// fired into, answers nothing.
func Read(path string) ([]Count, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("census: open the timer census: %w", err)
	}
	defer f.Close()
	sums := map[site]*Count{}
	scan := bufio.NewScanner(f)
	for n := 1; scan.Scan(); n++ {
		var l line
		if err := json.Unmarshal(scan.Bytes(), &l); err != nil || !kinds[l.Kind] || l.Site == "" {
			return nil, fmt.Errorf("census: line %d of %s counts no timer: %q", n, path, scan.Bytes())
		}
		key := site{kind: l.Kind, name: l.Site}
		if sums[key] == nil {
			sums[key] = &Count{Kind: l.Kind, Site: l.Site}
		}
		sums[key].Fires += l.Fires
		sums[key].Waited += time.Duration(l.WaitedNanos)
		sums[key].Longest = max(sums[key].Longest, time.Duration(l.LongestNanos))
	}
	if err := scan.Err(); err != nil {
		return nil, fmt.Errorf("census: read the timer census: %w", err)
	}
	var out []Count
	for _, c := range sums {
		// A site whose every fire was withdrawn fired nothing.
		if c.Fires != 0 {
			out = append(out, *c)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Site < out[j].Site
	})
	return out, nil
}

// clockPackages prefix the functions of the clock's own packages, which are
// never where a wait was armed.
var clockPackages = []string{"zettel/logging/clock.", "zettel/logging/clock/census.", "zettel/logging/clock/clocktest."}

// Caller names the function that armed a wait: the nearest one on the calling
// goroutine's stack that is not the clock's own.
func Caller() string {
	pcs := make([]uintptr, 16)
	// Skip runtime.Callers and Caller itself.
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !ownFrame(frame.Function) {
			return frame.Function
		}
		if !more {
			return "unknown"
		}
	}
}

func ownFrame(function string) bool {
	for _, p := range clockPackages {
		if strings.HasPrefix(function, p) {
			return true
		}
	}
	return false
}
