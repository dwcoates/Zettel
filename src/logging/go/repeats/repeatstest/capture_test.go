package repeatstest

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	"zettel/logging"
	"zettel/logging/clock/clocktest"
	"zettel/logging/recordlog"
)

var start = time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)

// capturedLogger answers a real folding writer whose file is a Capture. It
// says "said" when SAY is called.
func capturedLogger(t *testing.T) (c *Capture, say func()) {
	t.Helper()
	c = &Capture{}
	log := recordlog.New("tests", c, io.Discard, logging.FixedWindow(logging.LevelDebug), clocktest.NewFake(t, start).Now)
	return c, func() { log.Info("tests.op", "said", nil) }
}

// shapes answers, for each of LINES, whether it is a "count" of repeats or a
// record in "full".
func shapes(lines []string) []string {
	got := []string{}
	for _, line := range lines {
		if strings.Contains(line, `"repeats":`) {
			got = append(got, "count")
		} else {
			got = append(got, "full")
		}
	}
	return got
}

func TestReadingACaptureReleasesWhatItsWriterHeldBack(t *testing.T) {
	tests := []struct {
		name string
		act  func(c *Capture, say func())
		want []string
	}{
		{name: "nothing said", act: func(*Capture, func()) {}, want: []string{}},
		{name: "said once", act: func(_ *Capture, say func()) { say() }, want: []string{"full"}},
		{name: "a repeat is a line of its own", act: func(_ *Capture, say func()) { say(); say() }, want: []string{"full", "count"}},
		{name: "reading twice answers the same", act: func(c *Capture, say func()) {
			say()
			say()
			c.Lines()
		}, want: []string{"full", "count"}},
		{name: "a release between two repeats keeps them apart", act: func(c *Capture, say func()) {
			say()
			say()
			c.Release()
			say()
		}, want: []string{"full", "count", "full"}},
		{name: "the writer goes on folding after a read", act: func(c *Capture, say func()) {
			say()
			c.Lines()
			say()
			say()
			say()
		}, want: []string{"full", "full", "count"}},
		{name: "a reset forgets what was held back too", act: func(c *Capture, say func()) {
			say()
			say()
			c.Reset()
			say()
		}, want: []string{"full"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c, say := capturedLogger(t)

			// Act
			tt.act(c, say)

			// Assert
			if got := shapes(c.Lines()); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("lines = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestACaptureNoWriterHoldsBackFromKeepsWhatItIsGiven(t *testing.T) {
	// Arrange
	c := &Capture{}

	// Act
	n, err := c.Write([]byte("one\n"))

	// Assert
	if n != 4 || err != nil {
		t.Errorf("Write = %d, %v, want 4 and no error", n, err)
	}
	if got := c.Lines(); !reflect.DeepEqual(got, []string{"one\n"}) {
		t.Errorf("lines = %q, want the one line", got)
	}
}

func TestWhatACaptureAnswersIsNotItsOwn(t *testing.T) {
	// Arrange
	c := &Capture{}
	if _, err := c.Write([]byte("one")); err != nil {
		t.Fatalf("Write: %v", err)
	}

	// Act
	c.Lines()[0] = "changed"

	// Assert
	if got := c.Lines(); got[0] != "one" {
		t.Errorf("lines = %q, want the capture's own line unchanged", got)
	}
}

func TestACaptureTakesAHeldRecordAndNothingForNone(t *testing.T) {
	tests := []struct {
		name   string
		record []byte
		wantN  int
		want   []string
	}{
		{name: "a record", record: []byte("held"), wantN: 4, want: []string{"held"}},
		{name: "none", record: nil, wantN: 0, want: nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c := &Capture{}

			// Act
			n, err := c.WriteHeld(func() []byte { return tt.record })

			// Assert
			if n != tt.wantN || err != nil {
				t.Errorf("WriteHeld = %d, %v, want %d and no error", n, err, tt.wantN)
			}
			if got := c.Lines(); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("lines = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestACaptureFailsHard(t *testing.T) {
	refuse := func(io.Writer) error { return errors.New("no room") }
	tests := []struct {
		name string
		act  func(c *Capture)
		want string
	}{
		{name: "on a second writer", act: func(c *Capture) { c.BeforeRelease(refuse) }, want: "two writers"},
		{name: "on a refused release", act: func(c *Capture) { c.Lines() }, want: "no room"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			c := &Capture{}
			c.BeforeRelease(refuse)
			defer func() {
				// Assert
				if said := fmt.Sprint(recover()); !strings.Contains(said, tt.want) {
					t.Errorf("panicked with %q, want it to name %q", said, tt.want)
				}
			}()

			// Act
			tt.act(c)
		})
	}
}
