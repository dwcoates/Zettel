package gobuild

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// commandLog is a Logger whose error lines a test reads back.
type commandLog struct{ errs bytes.Buffer }

func (l *commandLog) Infof(string, ...any) {}

func (l *commandLog) Errorf(format string, args ...any) { fmt.Fprintf(&l.errs, format+"\n", args...) }

func TestTheModuleBuildCommandsLogTheirFailures(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "_.test")
	if err := os.WriteFile(FailurePath(bin), []byte("a.go:1: bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		cmd      func(Logger, []string) int
		argv     []string
		wantCode int
		wantLog  string
	}{
		{"build-tests without its directories", BuildCommand, []string{"--", "a"}, 2, "build-tests: gobuild: build-tests needs -module and -bindir"},
		{"stash-test without its binary", StashCommand, []string{"-module", "/m", "-bindir", "/b"}, 2, "stash-test: usage: stash-test -module DIR -bindir DIR BINARY"},
		{"stash-test outside the module", StashCommand, []string{"-module", t.TempDir(), "-bindir", t.TempDir(), bin}, 1, "is not in the module"},
		{"exec-test without a binary", ExecCommand, nil, 2, "exec-test: usage"},
		{"exec-test of a package that did not compile", ExecCommand, []string{bin, "-test.v"}, 1, "exec-test " + bin + ": the package's tests did not compile: " + FailurePath(bin)},
		{"check-test of a package that did not compile", CheckCommand, []string{bin}, 1, "check-test " + bin + ": the package's tests did not compile"},
		{"check-test without its binary", CheckCommand, nil, 2, "check-test: usage: check-test BINARY"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			log := &commandLog{}

			// Act
			code := tt.cmd(log, tt.argv)

			// Assert
			if code != tt.wantCode || !strings.Contains(log.errs.String(), tt.wantLog) {
				t.Fatalf("exit %d logging %q, want exit %d logging %q", code, log.errs.String(), tt.wantCode, tt.wantLog)
			}
		})
	}
}

func TestCheckCommandPassesABuiltBinary(t *testing.T) {
	// Arrange
	bin := filepath.Join(t.TempDir(), "_.test")
	if err := os.WriteFile(bin, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	log := &commandLog{}

	// Act
	code := CheckCommand(log, []string{bin})

	// Assert
	if code != 0 || log.errs.Len() != 0 {
		t.Fatalf("exit %d logging %q, want a quiet pass", code, log.errs.String())
	}
}
