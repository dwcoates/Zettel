package confine

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"zettel/testrun/internal/cores"
)

func TestConfinedEnvKeepsOnlyWhatTheKeyCoversOrTheRunOwns(t *testing.T) {
	// Arrange
	environ := []string{
		"HOME=/h", "PATH=/bin", "GOFLAGS=-p=1", "CGO_ENABLED=0", // keyed
		"TMPDIR=/t", "ZETTEL_TEST_SHORT_BASE=/s", "ZETTEL_BACKGROUND_PRIORITY=nice-19", // run-scoped
		"ZETTEL_TEST_CORE_SEATS_HELD=42",                                      // run-scoped
		"ZETTEL_TEST_PROGRAMS=/p",                                             // the unit's own
		"CLAUDE_CONFIG_DIR=/c", "ZETTEL_LOG_LEVEL=debug", "TERM_SESSION_ID=x", // dropped
		"GOPRIVATE=example.com/*", "GOPROXY=off", "LANG=en_US.UTF-8", "LC_ALL=C", "TZ=UTC", // dropped
		"GOENV=/somewhere/go.env", "BASH_COMPAT=52", // canonical, overridden
	}

	// Act
	got := ConfinedEnv(environ, map[string]bool{"ZETTEL_TEST_PROGRAMS": true})

	// Assert
	want := []string{"HOME=/h", "PATH=/bin", "GOFLAGS=-p=1", "CGO_ENABLED=0", "TMPDIR=/t",
		"ZETTEL_TEST_SHORT_BASE=/s", "ZETTEL_BACKGROUND_PRIORITY=nice-19", "ZETTEL_TEST_CORE_SEATS_HELD=42", "ZETTEL_TEST_PROGRAMS=/p",
		"BASH_COMPAT=50", "GOENV=off"}
	if !slices.Equal(got, want) {
		t.Fatalf("ConfinedEnv = %v, want %v", got, want)
	}
}

// A unit's own directory may be one its profile does not let it read, so it is
// told where it is, never where the runner was, and no key holds it.
func TestAConfinedUnitIsToldItsDirectory(t *testing.T) {
	// Arrange
	c := ConfineArgs{Keep: map[string]bool{"ZETTEL_TEST_PROGRAMS": true, "PWD": true}}
	environ := []string{"HOME=/h", "PWD=/where/the/runner/was", "ZETTEL_TEST_PROGRAMS=/p"}

	// Act
	got := startEnv(c, environ, "/repo/lisp")

	// Assert
	if want := append(ConfinedEnv([]string{"HOME=/h", "ZETTEL_TEST_PROGRAMS=/p"}, c.Keep), "PWD=/repo/lisp"); !slices.Equal(got, want) {
		t.Errorf("startEnv = %v, want %v", got, want)
	}
	if _, keyed := KeyedEnv(got)["PWD"]; keyed {
		t.Error("the key holds PWD, which names the checkout")
	}
}

// The scrub drops what the runner put in a unit's environment, so the setting
// that keeps bash from blocking on its own here-document is set again after it.
func TestAConfinedUnitsBashWritesHereDocumentsToRegularFiles(t *testing.T) {
	// Arrange
	t.Setenv("BASH_COMPAT", "")
	cmd := exec.Command("bash", "-c", `says() { if [ -f /dev/stdin ]; then echo file; else echo no file; fi; }; says <<<text`)
	cmd.Env = ConfinedEnv(os.Environ(), nil)

	// Act
	out, err := cmd.CombinedOutput()

	// Assert
	if err != nil || string(out) != "file\n" {
		t.Fatalf("bash = %v and its reader found %q, want a regular file", err, out)
	}
}

func TestKeyedEnvHoldsOnlyKeyedValues(t *testing.T) {
	// Act
	got := KeyedEnv([]string{"PATH=/bin", "GOFLAGS=-p=1", "TMPDIR=/t", "ZETTEL_LOG_LEVEL=debug", "GOPRIVATE=x", "LANG=C", "GOENV=/e"})

	// Assert
	want := map[string]string{"PATH": "/bin", "GOFLAGS": "-p=1", "GOENV": "off", "BASH_COMPAT": "50"}
	if !maps.Equal(got, want) {
		t.Fatalf("KeyedEnv = %v, want %v", got, want)
	}
}

// TestTheConfinedEnvironmentIsTheSameUnderEveryStartingProcess pins the
// canonical environment: a run started by the daemon (Doom's env file) and
// one started by the tests service (launchd) give a unit the same variables
// and the same key, however their module-fetch, locale and go env file
// settings differ.
func TestTheConfinedEnvironmentIsTheSameUnderEveryStartingProcess(t *testing.T) {
	// Arrange
	shared := []string{"HOME=/h", "PATH=/bin", "USER=u", "LOGNAME=u", "SHELL=/bin/zsh"}
	daemon := append(slices.Clone(shared), "GOPRIVATE=example.com/*", "LANG=en_US.UTF-8", "LC_TERMINAL=iTerm2")
	service := append(slices.Clone(shared), "XPC_SERVICE_NAME=zettel-tests", "GOENV=/elsewhere")

	// Act
	keyDaemon, keyService := KeyedEnv(daemon), KeyedEnv(service)
	envDaemon, envService := ConfinedEnv(daemon, nil), ConfinedEnv(service, nil)

	// Assert
	if !maps.Equal(keyDaemon, keyService) {
		t.Errorf("KeyedEnv differs: daemon %v, service %v", keyDaemon, keyService)
	}
	if !slices.Equal(envDaemon, envService) {
		t.Errorf("ConfinedEnv differs: daemon %v, service %v", envDaemon, envService)
	}
}

func TestKeyedEnvKeysEveryGoSettingThatChangesABuild(t *testing.T) {
	tests := []string{"GOFLAGS", "GOEXPERIMENT", "GODEBUG", "GOARCH", "GOTOOLCHAIN", "CGO_ENABLED", "CGO_CFLAGS"}
	for _, name := range tests {
		t.Run(name, func(t *testing.T) {
			// Act
			a := KeyedEnv([]string{name + "=a"})
			b := KeyedEnv([]string{name + "=b"})

			// Assert
			if maps.Equal(a, b) {
				t.Fatalf("KeyedEnv keys %s alike for two values: %v", name, a)
			}
		})
	}
}

func TestCanonicalOver(t *testing.T) {
	tests := []struct {
		name    string
		environ []string
		want    []string
	}{
		{"no canonical name inherited", []string{"A=1"}, []string{"A=1", "BASH_COMPAT=50", "GOENV=off"}},
		{"a canonical name inherited", []string{"GOENV=/e", "A=1"}, []string{"A=1", "BASH_COMPAT=50", "GOENV=off"}},
		{"nothing inherited", nil, []string{"BASH_COMPAT=50", "GOENV=off"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			got := CanonicalOver(tt.environ)

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("CanonicalOver = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestConfinedEnvSetsTheCanonicalEnvironmentThroughCanonicalOver pins that
// ConfinedEnv's canonical part is CanonicalOver's, so a hand-rolled override
// that drifts from the one the go list uses fails here.
func TestConfinedEnvSetsTheCanonicalEnvironmentThroughCanonicalOver(t *testing.T) {
	// Arrange
	environ := []string{"HOME=/h", "GOENV=/e", "GOFLAGS=-p=1"}

	// Act
	got := ConfinedEnv(environ, nil)

	// Assert
	if want := CanonicalOver([]string{"HOME=/h", "GOENV=/e", "GOFLAGS=-p=1"}); !slices.Equal(got, want) {
		t.Fatalf("ConfinedEnv = %v, want CanonicalOver's %v", got, want)
	}
}

func TestConfineCommandRoundTripsThroughParseConfine(t *testing.T) {
	// Arrange
	argv := ConfineCommand("/bin/testrun", "/w/daemon.sb", []string{"GOMAXPROCS=2", "GOFLAGS=-p=1"}, []string{"go", "test", "-c", "--"})

	// Act
	got, err := ParseConfine(argv[2:])

	// Assert
	if err != nil {
		t.Fatal(err)
	}
	if argv[0] != "/bin/testrun" || argv[1] != "confine" {
		t.Fatalf("argv = %v, want the runner's confine subcommand", argv)
	}
	if got.Profile != "/w/daemon.sb" || !got.Keep["GOMAXPROCS"] || !got.Keep["GOFLAGS"] || len(got.Keep) != 2 {
		t.Fatalf("ParseConfine = %+v", got)
	}
	if !slices.Equal(got.Argv, []string{"go", "test", "-c", "--"}) {
		t.Fatalf("Argv = %v, want the unit's own command whole", got.Argv)
	}
}

func TestKeepingAddsToAConfineLineAlone(t *testing.T) {
	line := func(env ...string) []string {
		return ConfineCommand("/bin/testrun", "/w/daemon.sb", env, []string{"x.test", "--keep", "B"})
	}
	tests := []struct {
		name       string
		argv, want []string
	}{
		{name: "beside the unit's own variables", argv: line("Z=1"), want: line("A=1", "B=1", "Z=1")},
		{name: "where the unit has none", argv: line(), want: line("A=1", "B=1")},
		{name: "a name already kept is kept once", argv: line("A=1"), want: line("A=1", "B=1")},
		{name: "a command that is not confined is left alone", argv: []string{"npx", "vitest", "run"}, want: []string{"npx", "vitest", "run"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			given := slices.Clone(tt.argv)

			// Act
			got := Keeping(tt.argv, "B", "A")

			// Assert
			if !slices.Equal(got, tt.want) {
				t.Fatalf("Keeping = %q, want %q", got, tt.want)
			}
			if !slices.Equal(tt.argv, given) {
				t.Fatalf("Keeping changed its argument to %q", tt.argv)
			}
		})
	}
}

func TestParseConfineRefusesAnIncompleteLine(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no profile", []string{"--", "true"}, "--profile is required"},
		{"no command", []string{"--profile", "p"}, "no command"},
		{"a dangling profile", []string{"--profile"}, "--profile needs a path"},
		{"a dangling keep", []string{"--profile", "p", "--keep"}, "--keep needs"},
		{"an unknown flag", []string{"--bogus"}, "unknown argument"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Act
			_, err := ParseConfine(tt.args)

			// Assert
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestProbeSandbox(t *testing.T) {
	tests := []struct {
		name    string
		run     error
		wantErr string
	}{
		{"a sandbox can be applied", nil, ""},
		{"a nested sandbox is refused", errors.New("exit status 71"), "cannot be applied here"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Arrange
			var called []string

			// Act
			err := ProbeSandbox(func(name string, args ...string) error {
				called = append([]string{name}, args...)
				return tt.run
			})

			// Assert
			if called[0] != SandboxExec {
				t.Fatalf("probed with %v", called)
			}
			if (err == nil) != (tt.wantErr == "") || (err != nil && !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

// TestConfinedEnvKeepsEveryMarkTheRunnerTagsAUnitWith pins that a keyed unit's
// processes stay findable by the readers of their CPU: the runner sets these
// marks as it starts the unit, after the confine line's keep list was
// written, so the scrub must keep them itself.
func TestConfinedEnvKeepsEveryMarkTheRunnerTagsAUnitWith(t *testing.T) {
	marks := []string{cores.NestedEnv, cores.UnitEnv}
	for _, name := range marks {
		t.Run(name, func(t *testing.T) {
			// Arrange
			environ := []string{"HOME=/h", "SECRET=x", name + "=42/unit#01"}

			// Act
			got := ConfinedEnv(environ, nil)

			// Assert
			if !slices.Contains(got, name+"=42/unit#01") {
				t.Fatalf("ConfinedEnv = %v, dropped %s", got, name)
			}
			if slices.Contains(got, "SECRET=x") {
				t.Fatalf("ConfinedEnv = %v, kept an unlisted variable", got)
			}
		})
	}
}

func TestKeyedEnvDoesNotKeyTheUnitTag(t *testing.T) {
	// Act
	got := KeyedEnv([]string{cores.UnitEnv + "=42/unit#01", cores.NestedEnv + "=42"})

	// Assert
	if want := KeyedEnv(nil); !maps.Equal(got, want) {
		t.Fatalf("KeyedEnv = %v, want %v: a run's own tag must not change a unit's key", got, want)
	}
}
