package suites

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunEnsure(t *testing.T) {
	tests := []struct {
		name    string
		script  string
		wantErr []string
	}{
		{name: "a script that succeeds is run with its arguments and the caller's env", script: "#!/bin/sh\necho \"$1 $RUN_ENSURE_PROBE\" > \"$(dirname \"$0\")/called\"\n"},
		{name: "a failure names what failed and carries the whole output", script: "#!/bin/sh\necho on stdout\necho on stderr >&2\nexit 3\n", wantErr: []string{"suites: make it ready: ", "exit status 3\non stdout\non stderr\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			dir := t.TempDir()
			path := filepath.Join(dir, "ensure.sh")
			write(t, path, tt.script, 0o755)
			t.Setenv("RUN_ENSURE_PROBE", "inherited")

			// Act
			err := runEnsure("make it ready", path, "arg")

			// Assert
			if tt.wantErr != nil {
				assertMentions(t, err, tt.wantErr...)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got, readErr := os.ReadFile(filepath.Join(dir, "called"))
			if readErr != nil || string(got) != "arg inherited\n" {
				t.Fatalf("script saw %q (%v), want its argument and the inherited env", got, readErr)
			}
		})
	}
}

// THE SUITES OF ONE PACKAGE ASK ONCE BETWEEN THEM, and each hears the answer.
func TestAPackagesNpmDepsAreEnsuredOnceARun(t *testing.T) {
	for name, tc := range map[string]struct{ exit, want string }{
		"satisfied": {"0", ""},
		"not":       {"3", "exit status 3"},
	} {
		t.Run(name, func(t *testing.T) {
			// Arrange
			module := t.TempDir()
			asked := filepath.Join(module, "asked")
			write(t, filepath.Join(module, "tools", "build", "ensure-deps.sh"), "#!/bin/sh\necho \"$1\" >> '"+asked+"'\nexit "+tc.exit+"\n", 0o755)
			dirs := []string{filepath.Join(module, "webapp"), filepath.Join(module, "webapp"), filepath.Join(module, "shim")}

			// Act
			var errs []error
			for _, d := range dirs {
				errs = append(errs, ensureNpmDeps(module, d))
			}

			// Assert
			for i, err := range errs {
				if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
					t.Errorf("ensuring %s: %v, want %q", dirs[i], err, tc.want)
				}
			}
			if got, err := os.ReadFile(asked); err != nil || string(got) != dirs[0]+"\n"+dirs[2]+"\n" {
				t.Errorf("asked of %q (%v)", got, err)
			}
		})
	}
}

func TestForgottenNpmDepsAreEnsuredAgain(t *testing.T) {
	// Arrange: a package whose deps were ensured once.
	module := t.TempDir()
	asked, dir := filepath.Join(module, "asked"), filepath.Join(module, "webapp")
	write(t, filepath.Join(module, "tools", "build", "ensure-deps.sh"), "#!/bin/sh\necho \"$1\" >> '"+asked+"'\n", 0o755)
	if err := ensureNpmDeps(module, dir); err != nil {
		t.Fatal(err)
	}

	// Act
	ForgetNpmDeps()
	err := ensureNpmDeps(module, dir)

	// Assert
	if got, readErr := os.ReadFile(asked); err != nil || readErr != nil || string(got) != dir+"\n"+dir+"\n" {
		t.Fatalf("ensured %q (%v, %v), want the package twice", got, err, readErr)
	}
}

func TestEveryEnsureScriptRunsThroughRunEnsure(t *testing.T) {
	// A hand-rolled exec of an ensure script would drift from runEnsure's
	// environment and error shape; only ensure.go may collect combined output.
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "ensure.go" {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "CombinedOutput(") || strings.Contains(string(src), "command.Combined(") {
			t.Errorf("%s collects a command's combined output itself; run it through runEnsure", f)
		}
	}
}
