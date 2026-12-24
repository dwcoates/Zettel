package gomeasure

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"zettel/testrun/internal/redundancy"
	"zettel/testrun/internal/redundancy/proc"
)

// journalName is the journal's file, beside the matrix it becomes.
const journalName = "journal"

// journal is what a package's measurement has learned so far, on disk as it
// is learned, so one cut short goes on where it stopped. It holds the traces
// and every ended process a fault ran in, never a verdict: those are reached
// anew, by asking for the same processes.
//
// EACH RECORDED PROCESS ANSWERS ONCE, and only a later measurement, so a
// verdict that takes two runs still rests on two.
//
// A record is one line, its name and its content, appended by one write. One
// the host cut off lacks its newline and is dropped.
type journal struct {
	path string
	// cpu is what the processes that answered had cost.
	cpu time.Duration
	// traces is the recorded trace, "" for none.
	traces string
	// ran are the recorded processes no one has asked for yet, by name, in
	// the order they ended.
	ran map[string][]string
	mu  sync.Mutex
	// file is nil for a measurement whose inputs cannot be listed: nothing
	// says a later one would be of the same.
	file *os.File
}

// tracedTest is one candidate as its traces left it.
type tracedTest struct {
	Name, Pinned     string
	Cost             time.Duration
	Reached, Changed redundancy.IndexSet
}

// openJournal takes up the journal in dir if it is of the same inputs, and
// starts one otherwise.
func openJournal(dir, inputs string) (*journal, error) {
	j := &journal{path: filepath.Join(dir, journalName), ran: map[string][]string{}}
	if inputs == "" {
		return j, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	b, err := os.ReadFile(j.path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	whole := bytes.LastIndexByte(b, '\n') + 1
	head, records, _ := strings.Cut(string(b[:whole]), "\n")
	if head != inputs {
		whole, records = 0, ""
	}
	for line := range strings.Lines(records) {
		name, content, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch {
		case !ok:
			return nil, fmt.Errorf("gomeasure: the journal %s holds the line %q, which is no record; remove it to measure from the start", j.path, name)
		case name == tracesRecord:
			j.traces = content
		default:
			j.ran[name] = append(j.ran[name], content)
		}
	}
	if j.file, err = os.OpenFile(j.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); err != nil {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	if err = j.file.Truncate(int64(whole)); err == nil && whole == 0 {
		_, err = j.file.WriteString(inputs + "\n")
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("gomeasure: start the journal: %w", err), j.file.Close())
	}
	return j, nil
}

// tracesRecord names the traces' record. A process is named by a hash.
const tracesRecord = "traces"

// processName is what a process is recorded under: everything asked of it.
func processName(args, env []string) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%q %q", args, env))
	return hex.EncodeToString(h[:16])
}

// held is how many recorded processes nobody has asked for yet.
func (j *journal) held() int {
	n := 0
	for _, r := range j.ran {
		n += len(r)
	}
	return n
}

// answer is the next recorded process of that name, if one is left.
func (j *journal) answer(name string) (res proc.Result, ok bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	left := j.ran[name]
	if len(left) == 0 {
		return res, false, nil
	}
	if err := j.decode(left[0], &res); err != nil {
		return res, false, err
	}
	j.ran[name] = left[1:]
	j.cpu += res.CPU
	return res, true, nil
}

// record keeps an ended process. One a signal ended is asked for again by the
// next measurement, since what stopped this one may have sent it.
func (j *journal) record(name string, res proc.Result) error {
	if res.Exit < 0 && !res.TimedOut {
		return nil
	}
	return j.append(name, res)
}

// recordTraces keeps p's traces.
func (j *journal) recordTraces(p *pack) error {
	all := make([]tracedTest, 0, len(p.tests)+1)
	for _, c := range append([]*candidate{&p.started}, p.tests...) {
		all = append(all, tracedTest{Name: c.name, Pinned: c.pinned, Cost: c.cost, Reached: c.reached, Changed: c.changed})
	}
	return j.append(tracesRecord, all)
}

// answerTraces gives p the recorded traces, saying whether there are any.
func (j *journal) answerTraces(p *pack) (bool, error) {
	if j.traces == "" {
		return false, nil
	}
	var all []tracedTest
	if err := j.decode(j.traces, &all); err != nil {
		return false, err
	}
	into := append([]*candidate{&p.started}, p.tests...)
	if len(all) != len(into) {
		return false, fmt.Errorf("gomeasure: the journal %s holds the traces of %d tests, not %d", j.path, len(all)-1, len(p.tests))
	}
	for i, t := range all {
		if t.Name != into[i].name {
			return false, fmt.Errorf("gomeasure: the journal %s holds the traces of %s where %s stands", j.path, t.Name, into[i].name)
		}
		into[i].pinned, into[i].cost, into[i].reached, into[i].changed = t.Pinned, t.Cost, t.Reached, t.Changed
	}
	return true, nil
}

func (j *journal) append(name string, content any) error {
	if j.file == nil {
		return nil
	}
	var b bytes.Buffer
	b.WriteString(name + " ")
	text := base64.NewEncoder(base64.StdEncoding, &b)
	// A level flate knows, so no error comes of it.
	packed, _ := flate.NewWriter(text, flate.BestSpeed)
	if err := errors.Join(gob.NewEncoder(packed).Encode(content), packed.Close(), text.Close()); err != nil {
		return fmt.Errorf("gomeasure: encode a record of the journal: %w", err)
	}
	b.WriteByte('\n')
	j.mu.Lock()
	defer j.mu.Unlock()
	if _, err := j.file.Write(b.Bytes()); err != nil {
		return fmt.Errorf("gomeasure: write the journal: %w", err)
	}
	return nil
}

func (j *journal) decode(content string, into any) error {
	packed := flate.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(content)))
	if err := gob.NewDecoder(packed).Decode(into); err != nil {
		return fmt.Errorf("gomeasure: the journal %s holds a record that cannot be read; remove it to measure from the start: %w", j.path, err)
	}
	return nil
}

// close ends the writing.
func (j *journal) close() error {
	if j.file == nil {
		return nil
	}
	return j.file.Close()
}

// drop removes the journal of a package whose matrix is written.
func (j *journal) drop() error {
	if j.file == nil {
		return nil
	}
	return os.Remove(j.path)
}
