package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"zettel/testrun/internal/cli"
	"zettel/testrun/internal/run"
)

func TestARunCutWhileItMakesTheCheckoutReadyGoesNoFurther(t *testing.T) {
	// Arrange: an npm install that says it runs, then never ends, in a directory
	// that is no git checkout, so reading its state would fail with another error.
	repo, fifo := t.TempDir(), filepath.Join(t.TempDir(), "began")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"bin", "webapp"} {
		if err := os.Mkdir(filepath.Join(repo, dir), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\necho began > \"" + fifo + "\"\nexec /bin/sleep 300\n"
	if err := os.WriteFile(filepath.Join(repo, "bin", "ensure-deps.sh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	stopped := errors.New("a signal")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	ended := make(chan error, 1)
	go func() {
		_, err := readyPhases(ctx, cli.Args{Module: repo, Selected: []string{"webapp"}}, &run.Log{Out: &out, Err: &out})
		ended <- err
	}()
	if _, err := os.ReadFile(fifo); err != nil {
		t.Fatal(err)
	}

	// Act
	cancel(stopped)
	err := <-ended

	// Assert
	if !errors.Is(err, stopped) || !strings.Contains(err.Error(), "the run was cut while it made the checkout ready") {
		t.Fatalf("readyPhases() = %v, want the cut and its cause", err)
	}
	if out.Len() > 0 {
		t.Fatalf("the cut install was also said as one planning would meet again: %s", out.String())
	}
	if _, err := os.Stat(filepath.Join(repo, "webapp", ".vite-cache")); !os.IsNotExist(err) {
		t.Fatalf("a cut run went on to make the package's caches: %v", err)
	}
}

func TestAPlanOfTwoPhasesIsRefused(t *testing.T) {
	// Arrange
	var errOut bytes.Buffer
	log := &run.Log{Out: io.Discard, Err: &errOut}

	// Act
	code := planCmd(log, []string{"--module", t.TempDir(), "--first", "store"})

	// Assert
	if code != 2 || !strings.Contains(errOut.String(), "testrun plan prints one plan") {
		t.Fatalf("planCmd() = %d, saying %q; want a refusal", code, errOut.String())
	}
}
