package cores

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// WHAT A UNIT USED THAT NO READ SAW. The governor reads the tests' CPU once a
// second from the processes alive then (TestsCPU). A process that starts and
// ends between two reads is in neither, and what a unit used after the last
// read that found it is in none, since its leader is reaped by its runner,
// which carries no mark. A run's last seconds are mostly such units: in a gate
// of 2026-12-26 its last ten read 0.8 falling to 0 cores, while the units that
// ended in them had used 5 falling to 3.
//
// So each run states what every unit of it used as the unit ends: the kernel's
// own accounting of its reaped process tree. The governor takes off what its
// reads counted of that unit (TestsCPU.Unseen), and journals the rest beside the
// reads' figure (JournalEntry.UnseenCores).
//
// IT IS FOR REPORTING ALONE. No decision holds it (Decision.UnseenCores, never
// Load): the governor decides on what its reads measured, and the core budget
// on what each unit is expected to use.
//
// THE REST BELONGS TO THE SECOND THE UNIT ENDED IN. Every read counts all a live
// unit has used so far, so what none saw was used since the last one. Its runner
// states it the moment it reaps the unit (run.OSExec.Ended), and the journal
// averages it over the reads that average the rest.
//
// EVERY RUN'S UNITS ARE CORRECTED, not only those of the run that governs: the
// ends lie beside the ledger, which every run on the host shares. Not corrected:
//   - a unit of an earlier testrun, which states no end;
//   - what is no unit of a run, a listing of its planning and a redundancy
//     measurement's processes;
//   - the last second of a run that exited before the next read, whose ends are
//     swept with its records. A run's own "core use" line (Host.Uses) misses its
//     last units the same way when it is made before the next read.

// endsSuffix names a run's stated ends, beside its lock.
const endsSuffix = ".ends"

// EndedUnit is one unit that ended, passed or failed.
type EndedUnit struct {
	// Tag is the unit's (UnitTag).
	Tag string `json:"tag"`
	// CPU is the CPU seconds of its process and every descendant reaped, by the
	// kernel's wait accounting.
	CPU float64 `json:"cpu"`
}

// end states a unit that ended, as one whole line of the run's ends.
func (l *ledger) end(u EndedUnit) error {
	if err := l.open(); err != nil {
		return err
	}
	l.endsOnce.Do(func() {
		l.ends, l.endsErr = os.OpenFile(filepath.Join(l.dir, ledgerRunPrefix+l.token+endsSuffix), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	})
	if l.endsErr != nil {
		return fmt.Errorf("open the run's ended units: %w", l.endsErr)
	}
	data, err := json.Marshal(u)
	if err != nil {
		return fmt.Errorf("encode the end of unit %s: %w", u.Tag, err)
	}
	if _, err := l.ends.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("write the run's ended units: %w", err)
	}
	return nil
}

// Ended states that unit id of this run ended, having used cpu CPU seconds with
// every descendant it reaped, for the governor's journal alone.
func (h Host) Ended(id string, cpu float64) error {
	return h.ledger.end(EndedUnit{Tag: UnitTag(h.Pid, id), CPU: cpu})
}

// endsReader reads the units every run under dir states ended, each once, from
// its first good look on.
//
// NO UNIT IS ANSWERED TWICE, WHATEVER FAILS. What the governor counted of a unit
// is forgotten as its end is answered (TestsCPU.Unseen), so an end answered again
// would count all of the unit. A listing that fails, and ends that do not read,
// keep every place. Ends the first look lists and cannot read are later read from
// where they stand; those of a run started since are all new, and lose none.
type endsReader struct {
	dir string
	// listed is whether dir was ever listed: what it held then ended before the
	// governor's first read, and is no part of any it makes.
	listed bool
	// read is how far each run's ends were read, by file name, or toItsEnd.
	read map[string]int64
}

// toItsEnd is the place in the ends the first look lists: their units so far
// ended before the governor's first read, so the next read of them answers none.
const toItsEnd = -1

// next answers every unit stated since the last call; the first call that lists
// dir answers none. A line not yet ended by its newline is a write under way,
// and is left for the next call. A line that does not read is an error once: the
// units beside it are answered with it.
func (r *endsReader) next() ([]EndedUnit, error) {
	// Never filepath.Glob, which answers no files for a directory it cannot read.
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, fmt.Errorf("list the runs' ended units: %w", err)
	}
	read := map[string]int64{}
	var out []EndedUnit
	var errs []error
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(name, ledgerRunPrefix) || !strings.HasSuffix(name, endsSuffix) {
			continue
		}
		from, known := r.read[name]
		if !known && !r.listed {
			from = toItsEnd
		}
		path := filepath.Join(r.dir, name)
		data, err := readFrom(path, max(from, 0))
		if errors.Is(err, os.ErrNotExist) {
			// Its run died, and was swept, since it was listed.
			continue
		}
		if err != nil {
			read[name] = from
			errs = append(errs, fmt.Errorf("read a run's ended units %s: %w", path, err))
			continue
		}
		whole := data[:bytes.LastIndexByte(data, '\n')+1]
		read[name] = max(from, 0) + int64(len(whole))
		if from == toItsEnd {
			continue
		}
		for line := range strings.Lines(string(whole)) {
			var u EndedUnit
			if err := json.Unmarshal([]byte(line), &u); err != nil {
				errs = append(errs, fmt.Errorf("a run's ended units %s hold an unreadable line %q: %w", path, line, err))
				continue
			}
			out = append(out, u)
		}
	}
	r.read, r.listed = read, true
	return out, errors.Join(errs...)
}

// readFrom is what the file path holds from offset on.
func readFrom(path string, offset int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	return io.ReadAll(f)
}
