package dlog

import (
	"errors"
	"fmt"

	"zettel/logging"
	"zettel/logging/repeats"
)

// RunLogBackups is how many prior size generations are retained beside the
// current run log. Opening the daemon no longer consumes a generation; only
// reaching the size cap does.
const RunLogBackups = logging.DefaultBackups

// runLog is the daemon's global sink: the run log and its warnings file
// (zettel/logging warnings.go), a warn or error record going only to the
// second. Each appends across process restarts and rotates only at the size
// cap through the shared Go logging implementation.
type runLog struct {
	path     string
	file     *logging.RotatingFile
	warnings *logging.RotatingFile
	// fold counts the repeated records of file (foldRepeats).
	fold *repeats.Folder
}

func openRunLog(path string, backups int) (*runLog, error) {
	return openRunLogSized(path, CapBytes, backups)
}

// openRunLogSized is the test seam for the cap. Production always supplies
// the contract's 64 MiB value through openRunLog.
func openRunLogSized(path string, capBytes int64, backups int) (*runLog, error) {
	pair, err := logging.OpenRotatingPair(path, capBytes, backups)
	if err != nil {
		return nil, fmt.Errorf("open the daemon run log: %w", err)
	}
	return &runLog{path: path, file: pair.Log, warnings: pair.Warnings}, nil
}

// foldRepeats has the run log count its repeated records from here on, their
// counts written as OWNER's records are.
func (r *runLog) foldRepeats(owner *surfaces) {
	r.fold = owner.newFolder(runLogRecords{r}, func(take func() (repeats.Count, bool)) (*repeats.Count, []byte, error) {
		var taken *repeats.Count
		var line []byte
		err := logging.WriteHeld(r.file, func() []byte {
			if c, ok := take(); ok {
				taken, line = &c, owner.countLine(c)
			}
			return line
		})
		if err != nil {
			err = fmt.Errorf("%w: append to run log %q: %w", ErrPoisoned, r.file.Path(), err)
		}
		return taken, line, err
	})
	owner.flushOnRelease(r.file, r.fold, func() error { return nil })
}

// open implements destination.
func (r *runLog) open(level string) lineFile {
	if logging.IsWarningsLevel(level) {
		return runLogWarnings{r}
	}
	return runLogRecords{r}
}

// runLogRecords is the run log proper, and runLogWarnings its warnings file.
type (
	runLogRecords  struct{ r *runLog }
	runLogWarnings struct{ r *runLog }
)

func (f runLogRecords) folder() *repeats.Folder { return f.r.fold }
func (f runLogRecords) write(line []byte) error { return appendRunLog(f.r.file, line) }

func (runLogWarnings) folder() *repeats.Folder   { return nil }
func (f runLogWarnings) write(line []byte) error { return appendRunLog(f.r.warnings, line) }

func (f runLogRecords) takeRolls() []logging.RollReport  { return f.r.file.TakeRollReports() }
func (f runLogWarnings) takeRolls() []logging.RollReport { return f.r.warnings.TakeRollReports() }

func (r *runLog) write(level string, line []byte) error { return r.open(level).write(line) }

func appendRunLog(file *logging.RotatingFile, line []byte) error {
	n, err := file.Write(line)
	if err != nil {
		return fmt.Errorf("%w: append to run log %q: %w", ErrPoisoned, file.Path(), err)
	}
	if n != len(line) {
		return fmt.Errorf("%w: append to run log %q: wrote %d of %d bytes", ErrPoisoned, file.Path(), n, len(line))
	}
	return nil
}

func (r *runLog) close() error {
	var errs []error
	for _, file := range []*logging.RotatingFile{r.file, r.warnings} {
		if err := file.Close(); err != nil {
			errs = append(errs, fmt.Errorf("close run log %q: %w", file.Path(), err))
		}
	}
	return errors.Join(errs...)
}
