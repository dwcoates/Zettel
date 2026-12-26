package unitout

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// The lines a shell harness reports its cases on (bin/lib-harness-report.sh):
// a failed case's evidence follows it, indented eight spaces.
var caseLine = regexp.MustCompile(`^  (PASS|FAIL): (.*)$`)

const evidenceIndent = "        "

// failBlock is the open failed case's line and evidence.
type failBlock []string

// take reads LINE into the block when it is part of one, and answers whether it
// is.
func (b *failBlock) take(line string) bool {
	m := caseLine.FindStringSubmatch(line)
	if m != nil && m[1] == "FAIL" {
		*b = append(*b, line)
		return true
	}
	if len(*b) > 0 && strings.HasPrefix(line, evidenceIndent) {
		*b = append(*b, line)
		return true
	}
	return false
}

// casesReader reads an unsplit harness: each case is a test.
type casesReader struct {
	suite string
	tests []Test
	open  failBlock
	name  string
	spent budget
}

// NewCasesReader reads SUITE's harness.
func NewCasesReader(suite string) Reader { return &casesReader{suite: suite} }

// ParseHarnessCases reads a shell harness's cases. A case says its verdict only
// once it has one, so a harness that died names no case it was running. A
// harness that PASSED while it says a case failed is an error: its exit is
// that of its cases (bin/lib-harness-report.sh).
func ParseHarnessCases(suite string, out []byte, passed bool) ([]Test, error) {
	return read(NewCasesReader(suite), out, passed)
}

// close ends the open failed case.
func (r *casesReader) close() []Test {
	if r.name == "" {
		return nil
	}
	t := Test{Suite: r.suite, Name: r.name, Outcome: Fail, Untimed: true, Failure: r.spent.failure(r.open, false)}
	r.tests = append(r.tests, t)
	r.name, r.open = "", nil
	return []Test{t}
}

func (r *casesReader) Line(line string) []Test {
	if r.name != "" && strings.HasPrefix(line, evidenceIndent) {
		r.open = append(r.open, line)
		return nil
	}
	ended := r.close()
	m := caseLine.FindStringSubmatch(line)
	if m == nil {
		return ended
	}
	if m[1] == "FAIL" {
		r.name, r.open = m[2], failBlock{line}
		return ended
	}
	t := Test{Suite: r.suite, Name: m[2], Outcome: Pass, Untimed: true}
	r.tests = append(r.tests, t)
	return append(ended, t)
}

func (r *casesReader) Done(passed bool) ([]Test, error) {
	r.close()
	for _, t := range r.tests {
		if passed && t.Outcome == Fail {
			return nil, fmt.Errorf("unitout: the harness passed, but says its case %q failed", t.Name)
		}
	}
	return r.tests, nil
}

// groupStartMarker and groupFailMarker are the lines a split harness
// (bin/lib-test-split.sh) writes as a group starts and for a group that
// recorded a failing case.
const (
	groupStartMarker = "TESTRUN-START "
	groupFailMarker  = "TESTRUN-FAILED "
)

// groupsReader reads a split harness chunk: each group is one test.
type groupsReader struct {
	suite  string
	want   []string
	out    []string
	tests  []Test
	open   string
	fails  failBlock
	output []string
	failed map[string]bool
	spent  budget
}

// NewGroupsReader reads a chunk of SUITE's groups WANT.
func NewGroupsReader(suite string, want []string) Reader {
	return &groupsReader{suite: suite, want: want, failed: map[string]bool{}}
}

// ParseHarnessGroups reads a split harness chunk's report: each group of WANT
// is one test, failed when its marker line says so, with its failed cases'
// lines and evidence. THE CHUNK'S OWN OUTCOME IS NEVER ITS GROUPS': given to
// all of them, one group's failure made races of the groups that passed beside
// it (2026-12-26). So a chunk whose markers disagree with whether it PASSED,
// or name a group it was not given, names no test: it is an error. A group
// that started and never ended, in a chunk that did not pass, is failed and
// cut off.
func ParseHarnessGroups(suite string, out []byte, want []string, passed bool) ([]Test, error) {
	return read(NewGroupsReader(suite, want), out, passed)
}

func (r *groupsReader) Line(line string) []Test {
	r.out = append(r.out, line)
	if name, ok := strings.CutPrefix(line, groupStartMarker); ok {
		r.open, r.fails, r.output = name, nil, nil
		return nil
	}
	if name, ok := strings.CutPrefix(line, groupFailMarker); ok {
		r.failed[name] = true
		return nil
	}
	if strings.HasPrefix(line, ItemMarker+" ") {
		// A malformed line is Done's to refuse (ParseItemLines).
		name, secs, err := itemTiming(line)
		if err != nil {
			return nil
		}
		t := Test{Suite: r.suite, Name: name, Outcome: Pass, Seconds: secs}
		if r.failed[name] {
			t.Outcome, t.Failure = Fail, r.spent.failure(r.fails, false)
		}
		r.tests = append(r.tests, t)
		r.open, r.fails, r.output = "", nil, nil
		return []Test{t}
	}
	if r.open == "" {
		return nil
	}
	r.fails.take(line)
	r.output = append(r.output, line)
	if len(r.output) > 2*TextBytes {
		r.output = append(r.output[:0], r.output[len(r.output)-TextBytes:]...)
	}
	return nil
}

func (r *groupsReader) Done(passed bool) ([]Test, error) {
	cutOff := !passed && r.open != ""
	want := r.want
	if cutOff {
		// The groups it never reached report nothing.
		want = nil
		for _, t := range r.tests {
			want = append(want, t.Name)
		}
	}
	if _, err := ParseItemLines([]byte(strings.Join(r.out, "\n")), want); err != nil {
		return nil, err
	}
	for name := range r.failed {
		if !slices.Contains(r.want, name) {
			return nil, fmt.Errorf("unitout: the harness failed group %q, which the chunk was not given", name)
		}
	}
	switch {
	case passed && len(r.failed) > 0:
		return nil, fmt.Errorf("unitout: the harness passed, but says %d of its groups failed", len(r.failed))
	case !passed && len(r.failed) == 0 && !cutOff:
		return nil, fmt.Errorf("unitout: the harness failed, but says none of its groups %v did", r.want)
	}
	if cutOff {
		f := r.spent.failure(append(slices.Clone(r.output), "the unit's process ended before this group did"), true)
		r.tests = append(r.tests, Test{Suite: r.suite, Name: r.open, Outcome: Fail, Failure: f})
		r.open = ""
	}
	return sortedByName(r.tests), nil
}

// sourceFailMarker opens the line a source check (bin/byte-compile.sh,
// bin/shellcheck.sh) writes for a source that fails it: "FAIL: <file>".
// sourceHeader opens what byte-compile says of one source.
const (
	sourceFailMarker = "FAIL: "
	sourceHeader     = "=== "
)

// sourcesReader reads a source check chunk: each source is one test.
type sourcesReader struct {
	suite  string
	want   []string
	out    []string
	tests  []Test
	header string
	// said is what each header's source was told, since what a source was told
	// before its FAIL line.
	said   map[string][]string
	since  []string
	failed map[string]bool
	spent  budget
}

// NewSourcesReader reads a chunk of SUITE's sources WANT.
func NewSourcesReader(suite string, want []string) Reader {
	return &sourcesReader{suite: suite, want: want, said: map[string][]string{}, failed: map[string]bool{}}
}

// ParseSourceCheck reads a source check chunk's report: each source of WANT is
// one test, its own file, failed when its marker line says so, with what the
// check said of it.
func ParseSourceCheck(suite string, out []byte, want []string, passed bool) ([]Test, error) {
	return read(NewSourcesReader(suite, want), out, passed)
}

func (r *sourcesReader) Line(line string) []Test {
	r.out = append(r.out, line)
	if name, ok := strings.CutPrefix(line, sourceHeader); ok {
		r.header, r.said[name] = name, []string{line}
		return nil
	}
	if name, ok := strings.CutPrefix(line, sourceFailMarker); ok {
		r.failed[name] = true
		if r.said[name] == nil {
			r.said[name] = append(slices.Clone(r.since), line)
		}
		r.header, r.since = "", nil
		return nil
	}
	if strings.HasPrefix(line, ItemMarker+" ") {
		name, secs, err := itemTiming(line)
		r.header, r.since = "", nil
		if err != nil {
			return nil
		}
		t := Test{Suite: r.suite, Name: name, File: name, Outcome: Pass, Seconds: secs}
		if r.failed[name] {
			t.Outcome, t.Failure = Fail, r.spent.failure(r.said[name], false)
		}
		r.tests = append(r.tests, t)
		return []Test{t}
	}
	if r.header != "" {
		r.said[r.header] = append(r.said[r.header], line)
	}
	r.since = append(r.since, line)
	if len(r.since) > 2*TextBytes {
		r.since = append(r.since[:0], r.since[len(r.since)-TextBytes:]...)
	}
	return nil
}

func (r *sourcesReader) Done(bool) ([]Test, error) {
	if _, err := ParseItemLines([]byte(strings.Join(r.out, "\n")), r.want); err != nil {
		return nil, err
	}
	return sortedByName(r.tests), nil
}

// sortedByName is TESTS in name order.
func sortedByName(tests []Test) []Test {
	slices.SortStableFunc(tests, func(a, b Test) int { return strings.Compare(a.Name, b.Name) })
	return tests
}
