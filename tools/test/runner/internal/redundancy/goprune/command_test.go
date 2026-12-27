package goprune

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type logged struct{ lines []string }

func (l *logged) Errorf(format string, args ...any) {
	l.lines = append(l.lines, fmt.Sprintf(format, args...))
}

func TestCommand(t *testing.T) {
	cases := []struct {
		name string
		// argv is the command line for a package's directory and a list
		// naming TestGone.
		argv func(dir, list string) []string
		code int
		// out and log are what each says, src whether the test is gone.
		out, log string
		gone     bool
	}{
		{"takes the listed tests and rows out", func(dir, list string) []string { return []string{"-dir", dir, "-delete", list} }, 0,
			"helper gone: a_test.go: one\n1 rows gone from tests that stay\n1 tests and 1 helpers gone, 5 lines, 1 files changed or removed\n", "", true},
		{"a flag it does not have", func(string, string) []string { return []string{"-nope"} }, 2, "", "nope", false},
		{"no list", func(dir, _ string) []string { return []string{"-dir", dir} }, 2, "", "-delete are required", false},
		{"no package", func(_, list string) []string { return []string{"-delete", list} }, 2, "", "-dir and", false},
		{"a list that is not there", func(dir, list string) []string { return []string{"-dir", dir, "-delete", list + "x"} }, 1, "", "read -delete", false},
		{"a directory without the test", func(dir, list string) []string { return []string{"-dir", filepath.Dir(list), "-delete", list} }, 1, "", "no such test", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Arrange
			dir := pkg(t, map[string]string{"a_test.go": "package shop\n\nimport \"testing\"\n\nfunc TestGone(t *testing.T) { one() }\n\nfunc one() {}\n\nfunc TestKept(t *testing.T) {\n\tt.Run(\"a\", nil)\n\tt.Run(\"b\", nil)\n}\n"})
			list := filepath.Join(t.TempDir(), "list")
			if err := os.WriteFile(list, []byte("# read by hand\nTestGone\nTestKept/b\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var out strings.Builder
			var log logged

			// Act
			code := Command(&log, tc.argv(dir, list), &out)

			// Assert
			said := strings.Join(log.lines, "\n")
			if code != tc.code || out.String() != tc.out || !strings.Contains(said, tc.log) || (tc.log == "") != (said == "") {
				t.Fatalf("exit %d, out %q, log %q; want %d, %q, one saying %q", code, out.String(), said, tc.code, tc.out, tc.log)
			}
			src, err := os.ReadFile(filepath.Join(dir, "a_test.go"))
			if err != nil {
				t.Fatal(err)
			}
			if gone := !strings.Contains(string(src), "TestGone"); gone != tc.gone {
				t.Errorf("the test gone: %t, want %t", gone, tc.gone)
			}
		})
	}
}
