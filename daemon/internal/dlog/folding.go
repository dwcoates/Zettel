package dlog

// folding.go -- A RECORD THAT REPEATS ONE WRITTEN LESS THAN A MINUTE AGO IS
// COUNTED, not written (zettel/logging/repeats, docs/developer/logging-contract.md "Repeated
// records"). Every file the daemon alone writes counts its own: the run log and
// each workspace's daemon, webapp and sidecar logs. A warnings file's records
// are each written, and so are the shim's, which it writes itself.
//
// A client's record is counted as the daemon's own are. What tells two pages or
// two sidecars apart (connection_id, pid) is in their records' context, which
// must match whole, so two clients' records are never counted together.
//
// A RECORD WHOSE FILE CLOSES UNDER IT GOES TO THE ONE OPENED IN ITS PLACE
// (reopening). An eviction or a discard may close a workspace's sink between
// the moment a record's file is resolved and the moment it is counted or
// written, and the record is then not lost, refused or said on stderr: its
// file is resolved again. A sink's folder closes with its file (sink.close),
// so no record is ever counted for a file that is gone.
//
// A COUNT ITS FILE REFUSES IS SAID ON STDERR (emergency), as any other record
// is, so none is lost while the process lives to say so.

import (
	"errors"
	"fmt"
	"io"
	"time"

	"zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/repeats"
)

// lineFile is the one durable file a record lands in.
type lineFile interface {
	// folder counts the file's repeated records. It is nil for a file whose
	// every record is written.
	folder() *repeats.Folder
	// write writes one record. Its caller calls surfaces.recordRolls after it.
	write(line []byte) error
	// takeRolls answers what the file keeps of its rolls
	// (logging.TakeRollReports).
	takeRolls() []logging.RollReport
}

// land puts the record of ID and CTX, said at AT as MESSAGE, in FILE. It
// answers the record's line, which is nil when the record was counted instead.
// A FILE closed under the record answers ErrSinkClosed.
func land(file lineFile, id repeats.Identity, at time.Time, message string, ctx Context, measuring []string) ([]byte, error) {
	folder := file.folder()
	var ticket repeats.Ticket
	verdict := repeats.Full
	if folder != nil {
		ticket, verdict = folder.Admit(id, at, ctx, measuring)
	}
	if verdict == repeats.Counted {
		return nil, nil
	}
	line := newRecord(id, at, message, ctx).marshal()
	if verdict == repeats.Closed {
		return line, fmt.Errorf("%w: it counts no more repeated records", ErrSinkClosed)
	}
	err := file.write(line)
	if err != nil && folder != nil {
		// No repeat is counted against a record the file did not take.
		folder.Refused(ticket)
	}
	return line, err
}

// reopening runs ATTEMPT, which resolves a record's file and writes the record
// to it, again for as long as the file it chose was closed under it. A closed
// sink is out of the surfaces' map before it closes, so each resolve answers
// another file, a workspace's logger reaching the dropping sink once the
// surfaces themselves are closed. One file answered twice is no such race: its
// refusal is the attempt's own.
//
// What the file then keeps of its rolls is recorded (recordRolls), so ATTEMPT
// returns with none of the package's locks held.
func (s *surfaces) reopening(attempt func() (lineFile, error)) error {
	var last lineFile
	for {
		file, err := attempt()
		if !errors.Is(err, ErrSinkClosed) || file == last {
			if file != nil {
				s.recordRolls(file)
			}
			return err
		}
		last = file
	}
}

// newFolder answers the folder of FILE, whose counts WRITE writes. WRITE answers
// what it wrote and what refused it, and nil when there was nothing left to
// take.
func (s *surfaces) newFolder(file lineFile, write func(take func() (repeats.Count, bool)) (*repeats.Count, []byte, error)) *repeats.Folder {
	return repeats.New(repeats.Options{
		Now:       func() time.Time { return s.now() },
		Scheduler: func() clock.Scheduler { return s.scheduler },
		Write: func(take func() (repeats.Count, bool)) {
			if c, line, err := write(take); c != nil {
				s.countWritten(c, line, err)
			}
			s.recordRolls(file)
		},
	})
}

// flushOnRelease has FILE write FOLDER's open counts before it is rolled or
// closed. REFUSAL, called under FILE's lock, answers why it may take none.
func (s *surfaces) flushOnRelease(file *logging.RotatingFile, folder *repeats.Folder, refusal func() error) {
	file.BeforeRelease(func(current io.Writer) error {
		folder.Flush(func(c repeats.Count) {
			line := s.countLine(c)
			err := refusal()
			if err == nil {
				_, err = current.Write(line)
			}
			// Said on stderr when it was refused, so the file is let go of
			// owing nothing.
			s.countWritten(&c, line, err)
		})
		return nil
	})
}

func (s *surfaces) countLine(c repeats.Count) []byte {
	return newRecord(c.Identity, s.now(), c.Message, c.Context).marshal()
}

// countWritten accounts for one count's LINE, which its file took or refused
// with ERR. It may run under the file's lock, so what the terminal mirror owes
// is left for the next record to report.
func (s *surfaces) countWritten(c *repeats.Count, line []byte, err error) {
	if err != nil {
		s.emergency(c.Identity.Runtime, err, line)
	}
	s.mirror.offer(c.Identity.Level, line)
}
