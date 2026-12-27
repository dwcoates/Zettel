package logging_test

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/clock"
	"zettel/logging/clock/clocktest"
	"zettel/logging/repeats"
)

// folded is a log whose repeated records a real repeats.Folder counts, wired as
// every Go writer wires one.
type folded struct {
	t      *testing.T
	file   *logging.RotatingFile
	folder *repeats.Folder
	clock  *clocktest.Fake
}

func newFolded(t *testing.T, path string, capBytes int64) *folded {
	t.Helper()
	file, err := logging.OpenRotating(path, capBytes, 3)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	l := &folded{t: t, file: file, clock: clocktest.NewFake(t, time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC))}
	line := func(c repeats.Count) []byte {
		return fmt.Appendf(nil, "%s repeated %v\n", c.Identity.Operation, c.Context[repeats.FieldRepeats])
	}
	l.folder = repeats.New(repeats.Options{
		Now: l.clock.Now, Scheduler: func() clock.Scheduler { return l.clock },
		Write: func(take func() (repeats.Count, bool)) {
			if err := logging.WriteHeld(file, func() []byte {
				if c, ok := take(); ok {
					return line(c)
				}
				return nil
			}); err != nil {
				t.Errorf("a count was refused: %v", err)
			}
		},
	})
	file.BeforeRelease(func(current io.Writer) error {
		return l.folder.FlushInto(func(p []byte) error { _, err := current.Write(p); return err }, line,
			func(p []byte) { t.Errorf("a count was refused at a roll: %s", p) })
	})
	return l
}

// say says OPERATION's one record, PADDED to a line of that many bytes, and
// answers whether it was written.
func (l *folded) say(operation string, padded int) {
	l.t.Helper()
	if _, verdict := l.folder.Admit(repeats.Identity{Level: "info", Operation: operation, Template: "said"}, l.clock.Now(), nil, nil); verdict == repeats.Counted {
		return
	}
	text := operation + " said "
	if _, err := l.file.Write([]byte(text + strings.Repeat("x", max(padded-len(text)-1, 0)) + "\n")); err != nil {
		l.t.Fatal(err)
	}
}

// TestACountIsWrittenOnceWhereverItsRollFails has two records repeated and a
// roll fail and then succeed, the roll being needed by a record or by the write
// of a count itself.
func TestACountIsWrittenOnceWhereverItsRollFails(t *testing.T) {
	errNoRoom := errors.New("no room")
	triggers := []struct {
		name string
		// fill is what a third record brings the file to before the roll fails,
		// the cap being 320 and the retry distance 20.
		fill int
		act  func(l *folded)
	}{
		{"a record needs the roll", 200, func(l *folded) { l.say("long", 200) }},
		{"a count needs the roll", 316, func(l *folded) { l.clock.Advance(repeats.Window) }},
	}
	for _, step := range []string{logging.StepOpen, logging.StepRetire, logging.StepInstall} {
		for _, tt := range triggers {
			t.Run(tt.name+", which fails at "+step, func(t *testing.T) {
				// Arrange
				path := filepath.Join(t.TempDir(), "svc.log")
				l := newFolded(t, path, 320)
				for _, operation := range []string{"a", "b", "a", "b", "b"} {
					l.say(operation, 0)
				}
				l.say("fill", tt.fill-int(l.file.Size()))
				heal := l.file.FailRollsAt(step, errNoRoom)

				// Act
				tt.act(l)
				reports := l.file.TakeRollReports()
				l.clock.Advance(repeats.Window)
				heal()
				rolled := l.file.Roll()

				// Assert
				if len(reports) == 0 || reports[0].Step != step || !errors.Is(reports[0].Cause, errNoRoom) {
					t.Errorf("reports = %v, want the roll stopped at %s", reports, step)
				}
				if rolled != nil {
					t.Errorf("Roll = %v on a disk that works again", rolled)
				}
				var all strings.Builder
				for _, name := range []string{path, path + ".1", path + ".2"} {
					body, err := os.ReadFile(name)
					if err != nil && !errors.Is(err, os.ErrNotExist) {
						t.Fatal(err)
					}
					all.Write(body)
				}
				for _, line := range []string{"a repeated 1\n", "b repeated 2\n"} {
					if got := strings.Count(all.String(), line); got != 1 {
						t.Errorf("%q is in the family %d times, want once:\n%s", line, got, all.String())
					}
				}
			})
		}
	}
}
