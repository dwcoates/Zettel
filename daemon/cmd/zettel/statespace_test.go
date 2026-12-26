package main

import (
	"path/filepath"
	"testing"
)

type standing bool

func (s standing) AnyDelivering() bool    { return bool(s) }
func (s standing) AnyStartUnderWay() bool { return bool(s) }
func (s standing) AnyLanding() bool       { return bool(s) }

func TestAtWork(t *testing.T) {
	tests := []struct {
		name                      string
		prompts, sessions, merges standing
		want                      string
	}{
		{name: "nothing"},
		{name: "a prompt", prompts: true, want: "a prompt is being sent"},
		{name: "a session's start", sessions: true, want: "a session is starting"},
		{name: "a merge", merges: true, want: "a merge is landing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := atWork(tt.prompts, tt.sessions, tt.merges)

			// Assert
			if got != tt.want {
				t.Fatalf("atWork = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestFreeBytes(t *testing.T) {
	// Arrange
	dir := t.TempDir()

	// Act
	free, err := freeBytes(dir)
	_, gone := freeBytes(filepath.Join(dir, "gone"))

	// Assert
	if err != nil || free == 0 || gone == nil {
		t.Fatalf("freeBytes = %d, %v, and %v for a missing directory; want some, and a failure", free, err, gone)
	}
}
