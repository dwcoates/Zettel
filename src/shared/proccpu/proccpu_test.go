package proccpu

import (
	"errors"
	"os"
	"os/exec"
	"testing"
)

func TestSpentReadsThisProcess(t *testing.T) {
	// Act
	spent, err := Spent(os.Getpid())

	// Assert
	if err != nil || spent <= 0 {
		t.Fatalf("Spent = %v, %v; want CPU spent", spent, err)
	}
}

func TestSpentOfAReapedProcessIsGone(t *testing.T) {
	// Arrange
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// Act
	_, err := Spent(cmd.Process.Pid)

	// Assert
	if !errors.Is(err, ErrGone) {
		t.Fatalf("Spent = %v, want ErrGone", err)
	}
}
