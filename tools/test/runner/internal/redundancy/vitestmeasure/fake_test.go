package vitestmeasure

import (
	"bufio"
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"zettel/testrun/internal/redundancy/proc"
)

// vitest is a package under a fake vitest: its test files, and what each test does.
type vitest struct {
	t *testing.T
	// layout is the layout file the first worker writes.
	layout string
	n      int
	// tests are each file's, in order.
	tests map[string][]string
	// changes are the faults each test's run changes something under, and
	// loads those each file's loading does.
	changes map[string][]int
	loads   map[string][]int
	// does says how a test ends where the visit's faults are active: a state,
	// "hung", "dies", "refused" (it dies, saying so), "expires" (its life runs
	// out) or "stalls". served is how many visits running a test the worker had
	// answered before.
	does func(test string, faults []int, served int) string
	// ends says loading a file ends the worker, nil for never.
	ends func(file string, served int) bool
	// holds are the tests that leave something no visit can clear, and nodes
	// those that start one.
	holds, nodes map[string]bool

	mu sync.Mutex
	// visits are the ones asked for, "<worker>: <file> <tests> under <faults>".
	visits []string
	// started is how many workers there were, and envs what each was given.
	started int
	envs    [][]string
	// own is the environment of each config, which a worker started for none
	// runs in, and places are what each was started for.
	own    map[string]string
	places []place
}

func (f *vitest) set(ids []int) string {
	b := make([]byte, (f.n+7)/8)
	for _, id := range ids {
		b[(id-1)/8] |= 1 << ((id - 1) % 8)
	}
	return base64.StdEncoding.EncodeToString(b)
}

// Exec is a worker, for as long as it lives. It answers the load as none.
func (f *vitest) Exec(ctx context.Context, c proc.Cmd) (proc.Result, error) {
	if c.Path == "sysctl" {
		return proc.Result{Lines: []proc.Line{{Text: "{ 1.00 1.00 1.00 }"}}}, nil
	}
	var p plan
	b, err := os.ReadFile(c.Args[1])
	if err == nil {
		err = json.Unmarshal(b, &p)
	}
	if err != nil {
		return proc.Result{}, err
	}
	f.mu.Lock()
	f.started++
	me := f.started
	f.envs, f.places = append(f.envs, c.Env), append(f.places, place{p.Config, p.Environment})
	f.mu.Unlock()
	if _, err := os.Stat(p.Layout); err != nil {
		if err := os.WriteFile(p.Layout, []byte(f.layout), 0o644); err != nil {
			return proc.Result{}, err
		}
	}
	asked, err := os.OpenFile(p.Requests, os.O_RDWR, 0)
	if err != nil {
		return proc.Result{}, err
	}
	answers, err := os.OpenFile(p.Answers, os.O_RDWR, 0)
	if err != nil {
		return proc.Result{}, err
	}
	defer answers.Close()
	requests := make(chan request)
	go func() {
		defer asked.Close()
		defer close(requests)
		lines := bufio.NewReader(asked)
		for {
			// A line of ours, once the worker is over, ends the reading.
			if line, err := lines.ReadString('\n'); err != nil || line != "\n" {
				return
			}
			var r request
			b, err := os.ReadFile(p.Request)
			if err == nil {
				err = json.Unmarshal(b, &r)
			}
			if err != nil {
				f.t.Errorf("read a request: %v", err)
				return
			}
			requests <- r
		}
	}()
	defer func() {
		fmt.Fprintln(asked, "over")
		for range requests {
		}
	}()
	served := 0
	for {
		var r request
		select {
		case <-ctx.Done():
			return proc.Result{TimedOut: true, Exit: -1}, nil
		case r = <-requests:
		}
		if r.End {
			return proc.Result{}, nil
		}
		file, err := filepath.Rel(p.Package, r.File)
		if err != nil {
			return proc.Result{}, err
		}
		names := r.Tests
		if names == nil {
			names = f.tests[file]
		}
		f.mu.Lock()
		f.visits = append(f.visits, fmt.Sprintf("%d: %s %s under %v", me, file, strings.Join(names, "+"), r.Faults))
		f.mu.Unlock()
		if len(names) == 0 && f.ends != nil && f.ends(file, served) {
			return proc.Result{Exit: 1}, nil
		}
		type told struct {
			Name  string  `json:"name"`
			Line  int     `json:"line"`
			State string  `json:"state"`
			MS    float64 `json:"ms"`
			Hung  bool    `json:"hung"`
		}
		tests, held, node := []told{}, []string{}, false
		changed := slices.Clone(f.loads[file])
		for i, name := range f.tests[file] {
			if !slices.Contains(names, name) {
				continue
			}
			fmt.Fprintf(answers, "{\"visit\": %d, \"began\": %q}\n", r.Visit, name)
			changed = append(changed, f.changes[name]...)
			if f.holds[name] {
				held = append(held, "Timeout")
			}
			node = node || f.nodes[name]
			state := f.does(name, r.Faults, served)
			switch state {
			case "dies":
				fmt.Fprintf(answers, `{"visit": %d, "tes`, r.Visit) // cut short
				return proc.Result{Exit: 1}, nil
			case "refused":
				return proc.Result{Exit: 1, Lines: []proc.Line{{Text: "Error: EPERM: Operation not permitted, open '/x'"}}}, nil
			case "expires":
				return proc.Result{TimedOut: true, Exit: -1}, nil
			case "stalls":
				<-ctx.Done()
				return proc.Result{TimedOut: true, Exit: -1}, nil
			}
			tests = append(tests, told{Name: name, Line: i*4 + 1, State: map[bool]string{true: "fail", false: state}[state == "hung"], MS: 1, Hung: state == "hung"})
		}
		if len(names) > 0 {
			served++
		}
		out := map[string]any{"visit": r.Visit, "environment": cmp.Or(p.Environment, f.own[p.Config]), "tests": tests, "errors": []string{}, "node": node, "held": held, "cpuMs": 2, "wallMs": 1, "usedMs": 3}
		if r.Trace {
			out["reached"], out["changed"], out["loaded"] = f.set(changed), f.set(changed), f.set(f.loads[file])
		}
		b, err := json.Marshal(out)
		if err != nil {
			return proc.Result{}, err
		}
		fmt.Fprintf(answers, "%s\n", b)
	}
}

// ran are the visits that ran tests under faults.
func (f *vitest) ran() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, v := range f.visits {
		if !strings.HasSuffix(v, "under []") {
			out = append(out, v)
		}
	}
	return out
}
