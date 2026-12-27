package scans

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The grep gate (SPEC.md section B, "Grep gate"), over every test file of the
// e2e package and every file of its harness under kit/.
//
// Two forbidden shapes:
//
//  1. A direct call to the store's one write verb, WriteBatch. Of
//     storev1connect.ShimStoreClient's methods, WriteBatch is the ONLY one
//     that writes, so a source scan for a method call naming it is exact, not
//     a heuristic. (This comment spells the verb without its call syntax on
//     purpose: written out as a call it would trip the gate's own scan of
//     this file.)
//  2. A literal path write (os.MkdirAll/os.WriteFile/os.Create) whose own
//     source line mentions a vendor-transcript location this suite must never
//     hand-author: "CLAUDE_CONFIG_DIR", "/projects/", or the harness's own
//     config-root and spool-root field names.
var (
	writeBatchCall  = regexp.MustCompile(`\.WriteBatch\s*\(`)
	pathWriteCall   = regexp.MustCompile(`os\.(MkdirAll|WriteFile|Create)\s*\(`)
	forbiddenPathIn = []string{
		"CLAUDE_CONFIG_DIR",
		"/projects/",
		"DefaultConfigDir",
		"MultiRepoConfigDir",
		"SpoolRoot",
	}
)

// grepGateViolations names every forbidden shape in SRC, the source of the
// file at PATH, by its line.
func grepGateViolations(path, src string) []string {
	var violations []string
	for i, line := range strings.Split(src, "\n") {
		if writeBatchCall.MatchString(line) {
			violations = append(violations, fmt.Sprintf("%s:%d: calls a store write verb (WriteBatch) directly; drive the shim or the sidecar instead", path, i+1))
		}
		if !pathWriteCall.MatchString(line) {
			continue
		}
		for _, forbidden := range forbiddenPathIn {
			if strings.Contains(line, forbidden) {
				violations = append(violations, fmt.Sprintf("%s:%d: hand-authors a path under %q; vendor files must come from the real shim's --fake writer, never a test", path, i+1, forbidden))
				break
			}
		}
	}
	return violations
}

func TestNoE2ESourceHandAuthorsAVendorFileOrAStoreWrite(t *testing.T) {
	// Arrange
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatalf("glob the e2e package: %v", err)
	}
	inPackage := len(files)
	err = filepath.WalkDir("kit", func(path string, d fs.DirEntry, err error) error {
		// This file's own test spells the forbidden shapes it is given.
		if err == nil && !d.IsDir() && filepath.Ext(path) == ".go" && filepath.Base(path) != "grepgate_test.go" {
			files = append(files, path)
		}
		return err
	})
	if err != nil {
		t.Fatalf("walk the harness: %v", err)
	}
	if inPackage == 0 || len(files) == inPackage {
		t.Fatalf("found %d files in the e2e package and %d in its harness, so this scan would pass reading nothing", inPackage, len(files)-inPackage)
	}

	// Act
	var violations []string
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		violations = append(violations, grepGateViolations(path, string(src))...)
	}

	// Assert
	if len(violations) > 0 {
		t.Fatalf("the grep gate found forbidden shapes:\n  %s", strings.Join(violations, "\n  "))
	}
}

func TestGrepGateViolationsNamesEachForbiddenShape(t *testing.T) {
	const store = "calls a store write verb (WriteBatch) directly; drive the shim or the sidecar instead"
	vendor := func(under string) string {
		return fmt.Sprintf("hand-authors a path under %q; vendor files must come from the real shim's --fake writer, never a test", under)
	}
	tests := []struct {
		name string
		src  string
		want []string
	}{
		{name: "a direct store write", src: "a\nw.Store.Client.WriteBatch(ctx, req)", want: []string{"f.go:2: " + store}},
		{name: "a write into the account root", src: "os.WriteFile(filepath.Join(w.DefaultConfigDir, name), b, 0o644)", want: []string{"f.go:1: " + vendor("DefaultConfigDir")}},
		{name: "a directory made under the second account root", src: "os.MkdirAll(w.MultiRepoConfigDir, 0o755)", want: []string{"f.go:1: " + vendor("MultiRepoConfigDir")}},
		{name: "a transcript made by its path", src: `os.Create(root + "/projects/x.jsonl")`, want: []string{"f.go:1: " + vendor("/projects/")}},
		{name: "a spool file written by hand", src: "os.WriteFile(filepath.Join(s.SpoolRoot, id), b, 0o644)", want: []string{"f.go:1: " + vendor("SpoolRoot")}},
		{name: "a write under the vendor's variable", src: `os.WriteFile(os.Getenv("CLAUDE_CONFIG_DIR"), b, 0o644)`, want: []string{"f.go:1: " + vendor("CLAUDE_CONFIG_DIR")}},
		{name: "a line naming two forbidden places is one violation", src: "os.WriteFile(w.DefaultConfigDir + w.SpoolRoot, b, 0o644)", want: []string{"f.go:1: " + vendor("DefaultConfigDir")}},
		{name: "a write elsewhere", src: "os.WriteFile(gate, nil, 0o644)"},
		{name: "a read of the account root", src: "os.ReadFile(w.DefaultConfigDir)"},
		{name: "the write verb named without a call", src: "// WriteBatch is the store's one write"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := grepGateViolations("f.go", tt.src)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("violations = %q, want %q", got, tt.want)
			}
		})
	}
}
