package dlog

// folding.go -- A RECORD THAT REPEATS ONE WRITTEN LESS THAN A MINUTE AGO IS
// COUNTED, not written (zettel/logging/repeats, logging-contract.md "Repeated
// records"). Every file the daemon alone writes counts its own: the run log and
// each workspace's daemon, webapp and sidecar logs. A warnings file's records
// are each written, and so are the shim's, which it writes itself.
//
// A client's record is counted as the daemon's own are. What tells two pages or
// two sidecars apart (connection_id, pid) is in their records' context, which
// must match whole, so two clients' records are never counted together.
//
// A COUNT ITS FILE REFUSES IS SAID ON STDERR (emergency), as any other record
// is, so none is lost while the process lives to say so.

import (
	"io"
	"time"

	"zettel/logging"
	"zettel/logging/repeats"
)

// lineFile is the one durable file a record lands in.
type lineFile interface {
	// folder counts the file's repeated records. It is nil for a file whose
	// every record is written.
	folder() *repeats.Folder
	write(line []byte) error
}

// admit answers whether the record of ID and CTX, said at AT, is to be written
// to FILE; one that is not was counted.
func admit(file lineFile, id repeats.Identity, at time.Time, ctx Context, measuring []string) (repeats.Ticket, bool) {
	folder := file.folder()
	if folder == nil {
		return repeats.Ticket{}, true
	}
	return folder.Admit(id, at, ctx, measuring)
}

// refused tells FILE's folder that the file did not take the record TICKET
// names, so no repeat is counted against it.
func refused(file lineFile, ticket repeats.Ticket) {
	if folder := file.folder(); folder != nil {
		folder.Refused(ticket)
	}
}

// newFolder answers the folder of a file whose counts WRITE writes. WRITE
// answers what it wrote and what refused it, and nil when there was nothing
// left to take.
func (s *surfaces) newFolder(write func(take func() (repeats.Count, bool)) (*repeats.Count, []byte, error)) *repeats.Folder {
	return repeats.New(repeats.Options{
		AfterFunc: func(d time.Duration, f func()) func() bool { return s.afterFunc(d, f) },
		Write: func(take func() (repeats.Count, bool)) {
			if c, line, err := write(take); c != nil {
				s.countWritten(c, line, err)
			}
		},
	})
}

// flushOnRelease has FILE write FOLDER's open counts before it is rolled or
// closed. REFUSAL, called under FILE's lock, answers why it may take none.
func (s *surfaces) flushOnRelease(file *logging.RotatingFile, folder *repeats.Folder, refusal func() error) {
	file.BeforeRelease(func(current io.Writer) error {
		return folder.Flush(func(c repeats.Count) error {
			line := s.countLine(c)
			err := refusal()
			if err == nil {
				_, err = current.Write(line)
			}
			// Said on stderr when it was refused, so the file is let go of
			// owing nothing.
			s.countWritten(&c, line, err)
			return nil
		})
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
