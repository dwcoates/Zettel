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
	"io"
	"os"
	"path/filepath"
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

// journal is what a package's measurement has learned so far, on disk as it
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
type journal struct {
	path string
	// resumed says it holds what an earlier measurement learned.
	resumed bool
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
	// size is how much of the file is whole records.
	size int64
	// doubtful are records of processes a signal ended. What ends the whole
	// measurement may have sent it, so they are written with the next process
	// that ends otherwise, and before it.
	doubtful []byte
}

// tracedTest is one candidate as its traces left it.
type tracedTest struct {
	Name, Pinned     string
	Cost             time.Duration
	Reached, Changed redundancy.IndexSet
}

// journalHead is a journal's first line: the inputs it is of, "" where they
// cannot be listed, and what else its processes ran under.
func journalHead(inputs string, procs int) string {
	if inputs == "" {
		return ""
	}
	return fmt.Sprintf("format %d procs %d inputs %s", journalFormat, procs, inputs)
}

// openJournal takes up the journal in dir if it has that head, and starts one
// otherwise. With no head it keeps none.
func openJournal(dir, head string) (_ *journal, err error) {
	j := &journal{path: filepath.Join(dir, journalName), ran: map[string][]string{}}
	if head == "" {
		return j, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	if j.file, err = os.OpenFile(j.path, os.O_CREATE|os.O_RDWR|os.O_APPEND, 0o644); err != nil {
		return nil, fmt.Errorf("gomeasure: %w", err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, j.file.Close())
		}
	}()
	if err := syscall.Flock(int(j.file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("gomeasure: another measurement is writing the journal %s: %w", j.path, err)
	}
	// Its last writer may have removed it since it was opened here.
	if err := stillNamed(j.file, j.path); err != nil {
		return nil, err
	}
	b, err := io.ReadAll(j.file)
	if err != nil {
		return nil, fmt.Errorf("gomeasure: read the journal: %w", err)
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
			return nil, fmt.Errorf("gomeasure: the journal %s holds the line %q, which is no record; remove it to measure from the start", j.path, name)
		case name == tracesRecord:
			j.traces = content
		default:
			j.ran[name] = append(j.ran[name], content)
		}
	}
	j.resumed, j.size = records != "", int64(whole)
	if err := j.file.Truncate(j.size); err != nil {
		return nil, fmt.Errorf("gomeasure: start the journal: %w", err)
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
		return fmt.Errorf("gomeasure: %w", err)
	}
	named, err := os.Stat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("gomeasure: %w", err)
	}
	if err != nil || !os.SameFile(open, named) {
		return fmt.Errorf("gomeasure: another measurement is writing the journal %s: it was removed as this one opened it", path)
	}
	return nil
}

// tracesRecord names the traces' record. A process is named by a hash.
const tracesRecord = "traces"

// processName is what a process is recorded under: what is asked of it.
func processName(args []string, env string) string {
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

// answer is how the next recorded process of that name ended, if one is left.
func (j *journal) answer(name string) (e ending, ok bool, err error) {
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
	j.cpu += e.CPU
	return e, true, nil
}

// record keeps how a process ended.
func (j *journal) record(name string, e ending) error {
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

// recordTraces keeps p's traces.
func (j *journal) recordTraces(p *pack) error {
	all := make([]tracedTest, 0, len(p.tests)+1)
	for _, c := range append([]*candidate{&p.started}, p.tests...) {
		all = append(all, tracedTest{Name: c.name, Pinned: c.pinned, Cost: c.cost, Reached: c.reached, Changed: c.changed})
	}
	line, err := j.encode(tracesRecord, all)
	if err != nil {
		return err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.write(line)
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

// encode is the line of one record.
func (j *journal) encode(name string, content any) ([]byte, error) {
	if j.file == nil {
		return nil, nil
	}
	var b bytes.Buffer
	b.WriteString(name + " ")
	text := base64.NewEncoder(base64.StdEncoding, &b)
	// A level flate knows, so no error comes of it.
	packed, _ := flate.NewWriter(text, flate.BestSpeed)
	if err := errors.Join(gob.NewEncoder(packed).Encode(content), packed.Close(), text.Close()); err != nil {
		return nil, fmt.Errorf("gomeasure: encode a record of the journal: %w", err)
	}
	b.WriteByte('\n')
	return b.Bytes(), nil
}

// write appends whole lines, or nothing.
func (j *journal) write(lines []byte) error {
	if j.file == nil {
		return nil
	}
	if _, err := j.file.Write(lines); err != nil {
		return errors.Join(fmt.Errorf("gomeasure: write the journal: %w", err), j.file.Truncate(j.size))
	}
	j.size += int64(len(lines))
	return nil
}

func (j *journal) decode(content string, into any) error {
	packed := flate.NewReader(base64.NewDecoder(base64.StdEncoding, strings.NewReader(content)))
	if err := gob.NewDecoder(packed).Decode(into); err != nil {
		return fmt.Errorf("gomeasure: the journal %s holds a record that cannot be read; remove it to measure from the start: %w", j.path, err)
	}
	return nil
}

// close ends the writing, and with it the lock.
func (j *journal) close() error {
	if j.file == nil {
		return nil
	}
	return j.file.Close()
}

// finish removes the journal of a package whose measurement is whole.
func (j *journal) finish() error {
	if j.file == nil {
		return nil
	}
	return os.Remove(j.path)
}
