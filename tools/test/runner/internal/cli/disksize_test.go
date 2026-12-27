package cli

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"

	testrunv1 "zettel/proto/testrun/v1"

	"zettel/testrun/internal/ramdisk"
	"zettel/testrun/roster"
)

func TestDiskSizeMiBForARunOfSuites(t *testing.T) {
	cases := []struct {
		name string
		args Args
		want int
	}{
		{name: "every suite", want: ramdisk.DefaultSizeMiB},
		{name: "the rule suites, as the merge gate runs them first", args: Args{Selected: roster.RuleSuites()}, want: ramdisk.SmallSizeMiB},
		{name: "a rule suite beside another suite", args: Args{Selected: []string{"repo-scans", "daemon"}}, want: ramdisk.DefaultSizeMiB},
		{name: "a rule suite under coverage", args: Args{Selected: []string{"repo-scans"}, Coverage: true}, want: ramdisk.DefaultSizeMiB},
		{name: "a suite the roster does not hold", args: Args{Selected: []string{"no-such-suite"}}, want: ramdisk.DefaultSizeMiB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Act
			got, err := DiskSizeMiB(tc.args)

			// Assert
			if err != nil || got != tc.want {
				t.Fatalf("DiskSizeMiB(%+v) = %d, %v; want %d", tc.args, got, err, tc.want)
			}
		})
	}
}

func TestDiskSizeMiBForASelection(t *testing.T) {
	pkg := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_GoPackage{GoPackage: &testrunv1.TestSelectionGoPackage{PackageDir: "src/daemon/internal/merge"}}}
	vitest := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_VitestFile{VitestFile: &testrunv1.TestSelectionVitestFile{File: "src/webapp/test/a.test.ts"}}}
	ert := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_ErtFile{ErtFile: &testrunv1.TestSelectionErtFile{File: "src/emacs/lisp/test-status.el"}}}
	harness := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_Harness{Harness: &testrunv1.TestSelectionHarness{Script: "bin/test-x.sh"}}}
	suite := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_Suite{Suite: &testrunv1.TestSelectionSuite{Name: "ert"}}}
	rules := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_Suite{Suite: &testrunv1.TestSelectionSuite{Name: "repo-scans"}}}
	packages := func(n int) []*testrunv1.TestSelection {
		var out []*testrunv1.TestSelection
		for i := range n {
			out = append(out, &testrunv1.TestSelection{Target: &testrunv1.TestSelection_GoPackage{GoPackage: &testrunv1.TestSelectionGoPackage{PackageDir: fmt.Sprintf("src/daemon/internal/p%d", i)}}})
		}
		return out
	}
	every := &testrunv1.TestSelection{Target: &testrunv1.TestSelection_EverySuite{}}
	cases := []struct {
		name string
		sels []*testrunv1.TestSelection
		// debugInfo asks for binaries with their debug information.
		debugInfo bool
		want      int
	}{
		{name: "one target of each kind", sels: []*testrunv1.TestSelection{pkg, vitest, ert, harness}, want: ramdisk.SmallSizeMiB},
		{name: "the most Go packages", sels: packages(smallGoPackages), want: ramdisk.SmallSizeMiB},
		{name: "one Go package more", sels: packages(smallGoPackages + 1), want: ramdisk.DefaultSizeMiB},
		{name: "the most targets, one package named by each", sels: slices.Repeat([]*testrunv1.TestSelection{pkg}, smallTargets), want: ramdisk.SmallSizeMiB},
		{name: "one target more", sels: slices.Repeat([]*testrunv1.TestSelection{pkg}, smallTargets+1), want: ramdisk.DefaultSizeMiB},
		{name: "a package with its debug information", sels: []*testrunv1.TestSelection{pkg}, debugInfo: true, want: ramdisk.DefaultSizeMiB},
		{name: "a rule suite", sels: []*testrunv1.TestSelection{rules}, want: ramdisk.SmallSizeMiB},
		{name: "a whole suite among the targets", sels: []*testrunv1.TestSelection{pkg, suite}, want: ramdisk.DefaultSizeMiB},
		{name: "every suite", sels: []*testrunv1.TestSelection{every}, want: ramdisk.DefaultSizeMiB},
		{name: "nothing named", want: ramdisk.DefaultSizeMiB},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			path := writeSelection(t, &testrunv1.TestRunRequest{Selections: tc.sels, DebugInfo: tc.debugInfo})

			// Act
			got, err := DiskSizeMiB(Args{Selection: path})

			// Assert
			if err != nil || got != tc.want {
				t.Fatalf("DiskSizeMiB = %d, %v; want %d", got, err, tc.want)
			}
		})
	}
}

func TestDiskSizeMiBOfASelectionThatDoesNotRead(t *testing.T) {
	// Act
	got, err := DiskSizeMiB(Args{Selection: filepath.Join(t.TempDir(), "missing.pb")})

	// Assert
	if err == nil || got != ramdisk.DefaultSizeMiB {
		t.Fatalf("DiskSizeMiB = %d, %v; want the full size and the read's error", got, err)
	}
}
