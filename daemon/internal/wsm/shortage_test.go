package wsm

import (
	"errors"
	"fmt"
	"syscall"
	"testing"
)

// codedError is an error carrying a SQLite result code, as the driver's does.
type codedError int

func (e codedError) Error() string { return fmt.Sprintf("sqlite code %d", int(e)) }
func (e codedError) Code() int     { return int(e) }

func TestRefusedByShortage(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "the kernel's errno", err: fmt.Errorf("read: %w", syscall.ENFILE), want: true},
		{name: "SQLite could not open a file", err: fmt.Errorf("read: %w", codedError(14)), want: true},
		{name: "an extended code of the same", err: codedError(14 | 2<<8), want: true},
		{name: "a corrupt database", err: codedError(11)},
		{name: "a failure of another kind", err: errors.New("no such table")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := RefusedByShortage(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("RefusedByShortage(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
