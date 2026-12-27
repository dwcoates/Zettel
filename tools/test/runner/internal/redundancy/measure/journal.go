package measure

import (
	"bytes"
	"compress/flate"
	"crypto/sha256"
	"encoding/base64"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"zettel/testrun/internal/redundancy"
)

// journalName is the journal's file, beside the matrix it becomes.
const journalName = "journal"

// journalFormat is raised when what a record holds changes.
const journalFormat = 2

// Journal is what a package's measurement has learned so far, on disk as it
// is learned, so one cut short goes on where it stopped. It holds the traces
// and how every process a fault ran in ended, never a verdict: those are
// reached anew, by asking for the same processes.
//
// EACH RECORDED PROCESS ANSWERS ONCE, and only a later measurement, so a
// verdict that takes two runs still rests on two.
//
// ONE MEASUREMENT WRITES IT AT A TIME: the file is locked while it is open, by
// the kernel, so a lock never outlives its holder.
//
// A record is one line, its name and its content, appended by one write. One
// the host cut off lacks its newline and is dropped.
type Journal struct {
	path string
	// Resumed says it holds what an earlier measurement learned.
	Resumed bool
	// CPU is what the processes that answered had cost.
	CPU time.Duration
	// traces is the recorded trace, "" for none.
	traces string
	// ran are the recorded processes no one has asked for yet, by name, in
	// the order they ended.
	ran map[string][]string
	mu  sync.Mutex
	// file is nil for a measurement whose inputs cannot be listed: nothing
	// says a later one would be of the same.
	file *os.File
	// size is how much of the file is whole records.
	size int64
	// doubtful are records of processes a signal ended. What ends the whole
	// measurement may have sent it, so they are written with the next process
	// that ends otherwise, and before it.
	doubtful []byte
	// more are the faults, by id, that did more to a process of their own than
	// slow it, and groups the tests each felled or left at work together. Neither
	// is written: a measurement that goes on asks for the same again.
	more   map[int]bool
	groups map[int][]group
}

// group is tests that did not all end well together under a fault. fell says
// they did more than take long.
type group struct {
	tests []int
	fell  bool
}

// tracedTest is one candidate as its traces left it.
type tracedTest struct {
	Name, Pinned     string
	Cost             time.Duration
	Reached, Changed redundancy.IndexSet
}

// JournalHead is a journal's first line: the inputs it is of, "" where they
// cannot be listed, and what else its processes ran under.
func JournalHead(inputs string, procs int) string {
	if inputs == "" {
		return ""
	}
	return fmt.Sprintf("format %d procs %d inputs %s", journalFormat, procs, inputs)
}

// OpenJournal takes up the journal in dir if it has that head, and starts one
// otherwise. With no head it keeps none.
func OpenJournal(dir, head string) (_ *Journal, err error) {
	j := &Journal{path: filepath.Join(dir, journalName), ran: map[string][]string{}}
	if head == "" {
		return j, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("measure: %w", err)
	}
	if j.file, err = os.OpenFile(j.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644); err != nil {
		return nil, fmt.Errorf("measure: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, j.file.Close())
		}
	}()
	if err := syscall.Flock(int(j.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("measure: another measurement is writing the journal %s: %w", j.path, err)
	}
	// Its last writer may have removed it since it was opened here.
	if err := stillNamed(j.file, j.path); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(j.file)
	if err != nil {
		return nil, fmt.Errorf("measure: read the journal: %w", err)
	}
	whole := bytes.LastIndexByte(b, '\n') + 1
	was, records, _ := strings.Cut(string(b[:whole]), "\n")
	if was != head {
		whole, records = 0, ""
	}
	for line := range strings.Lines(records) {
		name, content, ok := strings.Cut(strings.TrimSuffix(line, "\n"), " ")
		switch {
		case !ok:
			return nil, fmt.Errorf("measure: the journal %s holds the line %q, which is no record; remove it to measure from the start", j.path, name)
		case name == tracesRecord:
			j.traces = content
		default:
			j.ran[name] = append(j.ran[name], content)
		}
	}
	j.Resumed, j.size = records != "", int64(whole)
	if err := j.file.Truncate(j.size); err != nil {
		return nil, fmt.Errorf("measure: start the journal: %w", err)
	}
	if j.size == 0 {
		return j, j.write([]byte(head + "\n"))
	}
	return j, nil
}

// stillNamed fails unless path names the open file.
func stillNamed(f *os.File, path string) error {
	open, err := f.Stat()
	if err != nil {
		return fmt.Errorf("measure: %w", err)
	}
	named, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("measure: %w", err)
	}
	if err != nil || !os.SameFile(open, named) {
		return fmt.Errorf("measure: another measurement is writing the journal %s: it was removed as this one opened it", path)
	}
	return nil
}

// tracesRecord names the traces' record. A process is named by a hash.
const tracesRecord = "traces"

// ProcessName is what a process is recorded under: what is asked of it.
func ProcessName(args []string, env string) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%q %q", args, env))
	return hex.EncodeToString(h[:16])
}

// Held is how many recorded processes nobody has asked for yet.
func (j *Journal) Held() int {
	n := 0
	for _, r := range j.ran {
		n += len(r)
	}
	return n
}

// answer is how the next recorded process of that name ended, if one is left.
func (j *Journal) answer(name string) (e Ending, ok bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	left := j.ran[name]
	if len(left) == 0 {
		return e, false, nil
	}
	if err := j.decode(left[0], &e); err != nil {
		return e, false, err
	}
	j.ran[name] = left[1:]
	j.CPU += e.CPU
	return e, true, nil
}

// record keeps how a process ended.
func (j *Journal) record(name string, e Ending) error {
	line, err := j.encode(name, e)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if e.Exit < 0 && !e.Stalled {
		j.doubtful = append(j.doubtful, line...)
		return nil
	}
	line, j.doubtful = append(j.doubtful, line...), nil
	return j.write(line)
}

// note keeps what a process of the tests under fault id alone says of it. ONE
// THAT DID NOT END WELL IS KEPT WHOLE, whichever test was blamed: another of them
// may be why that one failed.
func (j *Journal) note(id int, tests []int, e Ending) {
	fell := !e.busy && (e.fell() || len(e.Left) > 0)
	if !fell && !e.busy {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.more == nil {
		j.more, j.groups = map[int]bool{}, map[int][]group{}
	}
	j.more[id] = j.more[id] || fell
	if len(tests) < 2 {
		return
	}
	tests = slices.Sorted(slices.Values(tests))
	i := slices.IndexFunc(j.groups[id], func(g group) bool { return slices.Equal(g.tests, tests) })
	if i < 0 {
		i, j.groups[id] = len(j.groups[id]), append(j.groups[id], group{tests: tests})
	}
	j.groups[id][i].fell = j.groups[id][i].fell || fell
}

// noted are the groups that did not end well under fault id, and slows says no
// process under it alone ever did worse than take long.
func (j *Journal) noted(id int) (groups []group, slows bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Clone(j.groups[id]), !j.more[id]
}

// RecordTraces keeps p's traces.
func (j *Journal) RecordTraces(p *Pack) error {
	all := make([]tracedTest, 0, len(p.Tests)+1)
	for _, c := range append([]*Candidate{&p.Started}, p.Tests...) {
		all = append(all, tracedTest{Name: c.Name, Pinned: c.Pinned, Cost: c.Cost, Reached: c.Reached, Changed: c.Changed})
	}
	line, err := j.encode(tracesRecord, all)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.write(line)
}

// AnswerTraces gives p the recorded traces, saying whether there are any.
func (j *Journal) AnswerTraces(p *Pack) (bool, error) {
	if j.traces == "" {
		return false, nil
	}
	var all []tracedTest
	if err := j.decode(j.traces, &all); err != nil {
		return false, err
	}
	into := append([]*Candidate{&p.Started}, p.Tests...)
	if len(all) != len(into) {
		return false, fmt.Errorf("measure: the journal %s holds the traces of %d tests, not %d", j.path, len(all)-1, len(p.Tests))
	}
	for i, t := range all {
		if t.Name != into[i].Name {
			return false, fmt.Errorf("measure: the journal %s holds the traces of %s where %s stands", j.path, t.Name, into[i].Name)
		}
		into[i].Pinned, into[i].Cost, into[i].Reached, into[i].Changed = t.Pinned, t.Cost, t.Reached, t.Changed
	}
	return true, nil
}

// encode is the line of one record.
func (j *Journal) encode(name string, content any) ([]byte, error) {
	if j.file == nil {
		return nil, nil
	}
	var b bytes.Buffer
	b.WriteString(name + " ")
	text := base64.NewEncoder(base64.StdEncoding, &b)
	// A level flate knows, so no error comes of it.
	packed, _ := flate.NewWriter(text, flate.BestSpeed)
	if err := errors.Join(gob.NewEncoder(packed).Encode(content), packed.Close(), text.Close()); err != nil {
		return nil, fmt.Errorf("measure: encode a record of the journal: %w", err)
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// write appends whole lines, or nothing.
func (j *Journal) write(lines []byte) error {
	if j.file == nil {
		return nil
	}
	if _, err := j.file.Write(lines); err != nil {
		return errors.Join(fmt.Errorf("measure: write the journal: %w", err), j.file.Truncate(j.size))
	}
	j.size += int64(len(lines))
	return nil
}

func (j *Journal) decode(content string, into any) error {
	packed := flate.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(content)))
	if err := gob.NewDecoder(packed).Decode(into); err != nil {
		return fmt.Errorf("measure: the journal %s holds a record that cannot be read; remove it to measure from the start: %w", j.path, err)
	}
	return nil
}

// Close ends the writing, and with it the lock.
func (j *Journal) Close() error {
	if j.file == nil {
		return nil
	}
	return j.file.Close()
}

// Finish removes the journal of a package whose measurement is whole.
func (j *Journal) Finish() error {
	if j.file == nil {
		return nil
	}
	return os.Remove(j.path)
}
