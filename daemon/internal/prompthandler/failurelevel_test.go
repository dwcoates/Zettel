package prompthandler

import (
	"errors"
	"fmt"
	"testing"

	"zettel/daemon/internal/dlog"
	"zettel/daemon/internal/promptqueue"
)

func TestFailureLevel(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want string
	}{
		{name: "a disabled workspace's refusal", err: fmt.Errorf("submit: %w", promptqueue.ErrWorkspaceDisabled), want: dlog.LevelInfo},
		{name: "any other failure", err: errors.New("disk I/O error"), want: dlog.LevelError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := FailureLevel(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("FailureLevel = %q, want %q", got, tt.want)
			}
		})
	}
}
