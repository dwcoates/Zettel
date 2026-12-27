package reuse

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"zettel/testrun/internal/command/commandtest"
)

func TestExecGoListTellsTheTreesFaultFromTheHosts(t *testing.T) {
	tests := []struct {
		name   string
		report string
		tree   bool
	}{
		{name: "a go.mod its imports outgrew", report: "go: updates to go.mod needed; to update it:\n\tgo mod tidy", tree: true},
		{name: "a go.sum that needs updates", report: "go: updates to go.sum needed, disabled by -mod=readonly", tree: true},
		{name: "a missing go.sum entry", report: "a.go:2:8: missing go.sum entry for module providing package golang.org/x/text/language", tree: true},
		{name: "a go.mod that does not parse", report: "go: errors parsing go.mod:\ngo.mod:4: syntax error", tree: true},
		{name: "a nested go.mod that does not parse", report: "go: errors parsing ../proto/go.mod:\n../proto/go.mod:4: syntax error", tree: true},
		{name: "an import no module provides", report: "a.go:2:8: no required module provides package github.com/no/such; to add it:", tree: true},
		{name: "a replacement that is gone", report: "a.go:2:8: golang.org/x/text@v0.3.0: replacement directory ./gone does not exist", tree: true},
		{name: "an import of a package of ours that is not there", report: "a.go:2:8: package zettel/daemon/nosuch is not in std (/go/src/zettel/daemon/nosuch)", tree: true},
		{name: "an import cycle", report: "package x/a\n\timports x/b from a.go\n\timports x/a from b.go: import cycle not allowed", tree: true},
		{name: "two packages in one directory", report: "found packages a (a.go) and b (b.go) in /w/a", tree: true},
		{name: "a module that could not be downloaded", report: "a.go:2:8: golang.org/x/text@v0.3.0: Get \"https://proxy.golang.org/x\": dial tcp: lookup proxy.golang.org: no such host"},
		{name: "a toolchain that is not there", report: "go: download go1.99.0 for darwin/arm64: toolchain not available"},
		{name: "a broken standard library", report: "a.go:2:8: package fmt is not in std (/go/src/fmt)"},
		{name: "a report naming nothing", report: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			commandtest.OnPath(t, "go", "#!/bin/sh\ncat >&2 <<'REPORT'\n"+tt.report+"\nREPORT\nexit 1\n")

			// Act
			pkgs, err := ExecGoList(t.TempDir(), "", true, "./...")

			// Assert
			if err == nil || pkgs != nil {
				t.Fatalf("ExecGoList = %v, %v; want a failure alone", pkgs, err)
			}
			if got := OnlyTreeFaults(err); got != tt.tree {
				t.Fatalf("OnlyTreeFaults(%v) = %v, want %v", err, got, tt.tree)
			}
			if !strings.Contains(err.Error(), "list the dependencies of ./...") || !strings.Contains(err.Error(), tt.report) {
				t.Fatalf("err = %v, want the operation and the go command's report kept", err)
			}
		})
	}
}

func TestAListingCutOffOrNeverStartedIsNotTheTreesFault(t *testing.T) {
	const said = "echo 'go: updates to go.mod needed' >&2\n"
	tests := []struct {
		name    string
		arrange func(t *testing.T) (dir string)
	}{
		{name: "cut off at its bound", arrange: func(t *testing.T) string {
			commandtest.OnPath(t, "go", "#!/bin/sh\n"+said+"exec /bin/sleep 300\n")
			commandtest.Expire(t, &goListLimit)
			return t.TempDir()
		}},
		{name: "killed", arrange: func(t *testing.T) string {
			commandtest.OnPath(t, "go", "#!/bin/sh\n"+said+"kill -KILL $$\n")
			return t.TempDir()
		}},
		{name: "never started", arrange: func(t *testing.T) string { return t.TempDir() + "/updates to go.mod needed" }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := tt.arrange(t)

			// Act
			_, err := ExecGoList(dir, "", true, "./...")

			// Assert
			if err == nil || OnlyTreeFaults(err) {
				t.Fatalf("err = %v, want a failure that is not the tree's", err)
			}
		})
	}
}

func TestOnlyTreeFaults(t *testing.T) {
	tree := &TreeFaultError{Err: errors.New("updates to go.mod needed")}
	host := errors.New("git did not answer within 10s")
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{name: "no error"},
		{name: "the tree's fault", err: tree, want: true},
		{name: "the tree's fault, wrapped", err: fmt.Errorf("derive: %w", tree), want: true},
		{name: "another failure", err: host},
		{name: "two suites at the tree's fault", err: errors.Join(tree, fmt.Errorf("derive: %w", tree)), want: true},
		{name: "a host's failure beside the tree's", err: fmt.Errorf("derive: %w", errors.Join(tree, host))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := OnlyTreeFaults(tt.err)

			// Assert
			if got != tt.want {
				t.Fatalf("OnlyTreeFaults(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
