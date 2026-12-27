package testgovernor

import (
	"os"
	"path/filepath"
	"testing"

	"zettel/logging/zettelhome"
)

func TestTheSwitchReadsBackWhatWasSet(t *testing.T) {
	tests := []struct {
		name string
		sets []bool
		want bool
	}{
		{name: "a home nobody switched has the governor on"},
		{name: "off", sets: []bool{true}, want: true},
		{name: "off twice", sets: []bool{true, true}, want: true},
		{name: "off, then on", sets: []bool{true, false}},
		{name: "on while it is on", sets: []bool{false}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			s := For(zettelhome.At(t.TempDir()))

			// Act
			for _, off := range tt.sets {
				if err := s.Set(off); err != nil {
					t.Fatal(err)
				}
			}
			off, err := s.Off()

			// Assert
			if err != nil || off != tt.want {
				t.Fatalf("Off() = %v, %v; want %v", off, err, tt.want)
			}
		})
	}
}

func TestASwitchThatCannotBeReachedIsAnError(t *testing.T) {
	// Arrange: the home is a file, so nothing can stand under it.
	home := filepath.Join(t.TempDir(), "home")
	if err := os.WriteFile(home, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s := For(zettelhome.At(home))

	// Act
	_, readErr := s.Off()
	offErr, onErr := s.Set(true), s.Set(false)

	// Assert
	if readErr == nil || offErr == nil || onErr == nil {
		t.Fatalf("Off: %v, Set(true): %v, Set(false): %v; want each an error", readErr, offErr, onErr)
	}
}
